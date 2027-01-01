package capture

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/value"
)

// Row owns all of its values. A nil interface denotes SQL NULL. Bytes are
// owned, decimals are text, and time.Time carries the declared civil fields.
type Row []any

// Exceeding the approved target capacity violates the value contract as
// well as a size limit. A lower local max_value_bytes only hits ErrLimit.
var errTargetLimit = fmt.Errorf("%w (%w)", ErrValue, ErrLimit)

// PreflightError identifies a rule in the approved plan without exposing
// source names, values, keys or driver messages.
type PreflightError struct {
	table  string
	column int
	check  string
	cause  error
}

func (e *PreflightError) Error() string {
	return fmt.Sprintf("%s (table_id=%s column_ordinal=%d check=%s)", e.cause, e.table, e.column, e.check)
}

func (e *PreflightError) Unwrap() error { return e.cause }

func projection(c catalog.Column) string {
	name := catalog.QuoteSQLServer(c.Name)
	switch c.Type {
	case "numeric", "decimal":
		return "CONVERT(varchar(42)," + name + ")"
	case "money", "smallmoney":
		return "CONVERT(varchar(42)," + name + ",2)"
	case "uniqueidentifier":
		// Use SQL Server's textual field order, independent of driver GUID layout.
		return "CONVERT(char(36)," + name + ")"
	case "nchar", "nvarchar":
		// Decode UTF-16 ourselves to catch unpaired surrogate code units.
		return "CONVERT(varbinary(max)," + name + ")"
	case "char", "varchar":
		// Use the column's own code page. An odd byte makes an inexact
		// round trip fail the same strict UTF-16 check as invalid Unicode.
		wide := "CONVERT(nvarchar(max)," + name + ")"
		original := "CONVERT(varbinary(max)," + name + ")"
		back := "CONVERT(varbinary(max),CONVERT(varchar(max)," + wide + "))"
		return "CASE WHEN DATALENGTH(" + original + ")<>DATALENGTH(" + back + ") OR " + original + "<>" + back + " THEN 0x01 ELSE CONVERT(varbinary(max)," + wide + ") END"
	}
	return name
}

func primaryIndex(o plan.Entry) int {
	if len(o.PrimaryKey) != 1 || o.Direct != nil || o.Spool {
		return -1
	}
	return slices.IndexFunc(o.Columns, func(c catalog.Column) bool { return c.Name == o.PrimaryKey[0] })
}

func readSQL(o plan.Entry, bounds Chunk) (string, []any, int) {
	fields := make([]string, len(o.Columns))
	pk := primaryIndex(o)
	for i, c := range o.Columns {
		fields[i] = projection(c)
	}
	q := "SELECT " + strings.Join(fields, ",") + " FROM " + o.Qualified()
	if pk < 0 {
		return q, nil, -1
	}
	key := catalog.QuoteSQLServer(o.PrimaryKey[0])
	var conditions []string
	var args []any
	if bounds.After != nil {
		conditions = append(conditions, key+"> @lo")
		args = append(args, sql.Named("lo", *bounds.After))
	}
	if bounds.Through != nil {
		conditions = append(conditions, key+"<= @hi")
		args = append(args, sql.Named("hi", *bounds.Through))
	}
	if len(conditions) > 0 {
		q += " WHERE " + strings.Join(conditions, " AND ")
	}
	return q + " ORDER BY " + key + " ASC", args, pk
}

func textValue(b []byte) (string, error) {
	if len(b)%2 != 0 {
		return "", ErrValue
	}
	var out strings.Builder
	for len(b) > 0 {
		r := rune(binary.LittleEndian.Uint16(b))
		b = b[2:]
		if utf16.IsSurrogate(r) {
			if len(b) < 2 {
				return "", ErrValue
			}
			r = utf16.DecodeRune(r, rune(binary.LittleEndian.Uint16(b)))
			if r == utf8.RuneError {
				return "", ErrValue
			}
			b = b[2:]
		}
		out.WriteRune(r)
	}
	return out.String(), nil
}

func uuid(s string) ([]byte, error) {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return nil, ErrValue
	}
	buf, err := hex.DecodeString(s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:])
	if err != nil {
		return nil, ErrValue
	}
	return buf, nil
}

// DM8 TIME has six fractional digits. Its civil calendar skips ten dates,
// and its offset domain has a higher lower bound than SQL Server's.
// All three must be checked before creating any target object.
func fitsDM8(t time.Time, kind string) bool {
	if kind == "time" {
		return t.Nanosecond()%1000 == 0
	}
	if t.Year() == 1582 && t.Month() == time.October && t.Day() >= 5 && t.Day() <= 14 {
		return false
	}
	if kind == "datetimeoffset" {
		_, offset := t.Zone()
		if offset < -(12*60+59)*60 {
			return false
		}
	}
	return true
}

func decodeField(c catalog.Column, raw any, canonical bool, rules string) (any, int64, int64, error) {
	t, err := value.Describe(c)
	if err != nil {
		return nil, 0, 0, ErrValue
	}
	if c.Postgres != nil {
		if !canonical {
			raw, err = value.PostgresWire(c, raw)
		}
		if err != nil || t.Check(raw) != nil {
			return nil, 0, 0, ErrValue
		}
		n := int64(8)
		switch x := raw.(type) {
		case string:
			n = int64(len(x))
		case []byte:
			n = int64(len(x))
		case bool:
			n = 1
		}
		if rules == plan.PostgresOceanBaseRules {
			switch c.Type {
			case "numeric":
				if raw == "NaN" {
					return nil, 0, 0, ErrValue
				}
			case "time", "timestamp", "timestamptz":
				x, err := value.ParseCivil(c.Type, raw)
				if err != nil || c.Type != "time" && x.Year() < 1000 {
					return nil, 0, 0, ErrValue
				}
			}
		}
		if rules == plan.PostgresDM8Rules {
			return dm8Field(c, raw, n)
		}
		return raw, n, n, nil
	}
	v := raw
	var size int64
	storage := plan.FixedInline(c)
	switch x := raw.(type) {
	case int64:
		size = 8
	case bool:
		size = 1
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, 0, 0, ErrValue
		}
		size = 8
	case time.Time:
		switch rules {
		case plan.SQLServerOceanBaseRules:
			if c.Type != "datetimeoffset" && (x.Nanosecond()%1000 != 0 || c.Type != "time" && x.Year() < 1000) {
				return nil, 0, 0, ErrValue
			}
		case plan.SQLServerKingbaseRules:
			if x.Nanosecond()%1000 != 0 {
				return nil, 0, 0, ErrValue
			}
		default:
			if !fitsDM8(x, c.Type) {
				return nil, 0, 0, ErrValue
			}
		}
		size = 32
	case string:
		switch c.Type {
		case "character varying":
			size = int64(len(x))
			storage = size
		case "char", "varchar", "nchar", "nvarchar":
			if !canonical {
				return nil, 0, 0, ErrValue
			}
			size = int64(len(x))
			storage = size
		case "uniqueidentifier":
			if canonical {
				return nil, 0, 0, ErrValue
			}
			v, err = uuid(x)
			size = 16
		case "decimal", "numeric", "money", "smallmoney":
			size = int64(len(x))
		default:
			return nil, 0, 0, ErrValue
		}
	case []byte:
		switch c.Type {
		case "uniqueidentifier":
			if !canonical {
				return nil, 0, 0, ErrValue
			}
			size = 16
		case "char", "nchar", "varchar", "nvarchar":
			if canonical {
				return nil, 0, 0, ErrValue
			}
			var s string
			s, err = textValue(x)
			v = s
			size = int64(len(s))
		case "binary", "varbinary", "rowversion", "timestamp":
			if len(x) == 0 {
				v = []byte{}
			}
			size = int64(len(x))
		default:
			return nil, 0, 0, ErrValue
		}
		storage = size
	default:
		return nil, 0, 0, ErrValue
	}
	if s, ok := v.(string); rules == plan.SQLServerKingbaseRules && ok && strings.ContainsRune(s, 0) {
		return nil, 0, 0, ErrValue
	}
	if err != nil || t.Check(v) != nil {
		return nil, 0, 0, ErrValue
	}
	return v, size, storage, nil
}

func dm8Field(c catalog.Column, v any, n int64) (any, int64, int64, error) {
	used := plan.InlineSlot(c, plan.PostgresDM8Rules)
	switch c.Type {
	case "character varying", "text":
		if (c.MaxBytes == -1 || c.Type == "text") && utf8.RuneCountInString(v.(string)) > plan.DMTextCharacters {
			return nil, 0, 0, ErrValue
		}
		used = n
	case "bytea":
		if n > plan.DMBinaryBytes {
			return nil, 0, 0, ErrValue
		}
		used = n
	case "numeric":
		if v == "NaN" {
			return nil, 0, 0, ErrValue
		}
	case "time", "timestamp", "timestamptz":
		t, err := value.ParseCivil(c.Type, v)
		if err != nil || !fitsDM8(t, c.Type) {
			return nil, 0, 0, ErrValue
		}
	}
	return v, n, used, nil
}

// Only the source reader may apply a rule. Validate the original declaration
// first, then pass its projection through the unchanged exact target checks.
func transformTime(c catalog.Column, raw any, tr *plan.Transformation) (time.Time, bool, error) {
	x, ok := raw.(time.Time)
	typ, err := value.Describe(c)
	if !ok || err != nil || typ.Check(x) != nil || !tr.Approved {
		return time.Time{}, false, ErrValue
	}
	switch {
	case tr.Rule == plan.TruncateMicros && c.Type == "time" && c.Scale == 7:
		remainder := x.Nanosecond() % 1000
		return x.Add(-time.Duration(remainder)), remainder != 0, nil
	case tr.Rule == plan.OffsetToUTC && c.Type == "datetimeoffset":
		_, offset := x.Zone()
		if offset != 0 {
			return x.UTC(), true, nil
		}
		return x, false, nil
	}
	return time.Time{}, false, ErrValue
}

// The freeze digest always sees the original value, including discarded
// precision and offsets. Only the projected row may reach the target.
type decoded struct {
	original, projected Row
	size, largest       int64
}

func (r *Reader) decode(o plan.Entry, row Row, observations []Domain) (decoded, error) {
	return r.validateRow(o, row, observations, false)
}

// Archive rows already contain decoded text and GUIDs. Check the canonical
// values against the same declaration, transformations and byte limits.
func (r *Reader) validateRow(o plan.Entry, row Row, observations []Domain, canonical bool) (decoded, error) {
	if len(row) != len(o.Columns) {
		return decoded{}, ErrValue
	}
	caps := r.Profile.Profile.Capabilities
	maxValue := caps["max_verified_value_bytes"].VerifiedBytes
	out := decoded{original: row, projected: row}
	split := false
	// Include a conservative allowance for row and column headers on the
	// 16 KiB profile. Large objects are outside the basic table contract.
	storage := plan.InlineOverhead(len(row))
	for i, c := range o.Columns {
		var tr *plan.Transformation
		if i < len(o.Mappings) {
			tr = o.Mappings[i].Transform
		}
		if tr != nil && (r.Plan.Rules != plan.TransformRules || !tr.Approved || tr.ApprovalHash == "" || o.Mappings[i].LossPolicy != "approved_transform") {
			return decoded{}, ErrValue
		}
		if observations != nil {
			observations[i].Checked++
		}
		if row[i] == nil {
			if !c.Nullable {
				return decoded{}, ErrValue
			}
			if r.Plan.Rules != plan.LegacyRules {
				storage += plan.InlineSlot(c, r.Plan.Rules)
			}
			continue
		}
		raw := row[i]
		var changed bool
		if tr != nil {
			var err error
			raw, changed, err = transformTime(c, raw, tr)
			if err != nil {
				return decoded{}, &PreflightError{o.StableID, c.Ordinal, "transformation", ErrValue}
			}
		}
		v, n, used, err := decodeField(c, raw, canonical, r.Plan.Rules)
		if err != nil {
			if i < len(o.Mappings) {
				return decoded{}, &PreflightError{o.StableID, c.Ordinal, o.Mappings[i].Preflight, ErrValue}
			}
			return decoded{}, err
		}
		if observations != nil {
			observations[i].NonNull++
			if changed {
				observations[i].Affected++
			}
		}
		if changed && !split {
			out.projected = slices.Clone(row)
			split = true
		}
		if !changed {
			out.original[i] = v
		}
		out.projected[i] = v
		if r.Plan.Rules == plan.LegacyRules {
			// The original route charged eight bytes for every integer.
			if _, ok := v.(int64); ok {
				used = 8
			}
		}
		storage += used
		if n > maxValue {
			return decoded{}, &PreflightError{o.StableID, c.Ordinal, "value_bytes", errTargetLimit}
		}
		if n > r.Limits.MaxValueBytes {
			return decoded{}, &PreflightError{o.StableID, c.Ordinal, "value_bytes", ErrLimit}
		}
		out.size += n
		out.largest = max(out.largest, n)
	}
	inline := r.Plan.Target.InlineBytes
	if r.Plan.Rules == plan.LegacyRules {
		inline = 8192
	}
	if r.Plan.Rules == plan.SQLServerKingbaseRules {
		// The SQL Server projection does not have PostgreSQL's native
		// frame guard. Reserve the same framing used by PostgresSelect
		// before sealing a row that the target could not read back.
		frame := out.size + 4 + 5*int64(len(row))
		for i, c := range o.Columns {
			if row[i] == nil {
				switch c.Type {
				case "smallint", "int", "bigint", "tinyint":
					frame += 4
				case "uniqueidentifier":
					frame += 16
				}
			}
		}
		if frame > spool.MaxFrame {
			return decoded{}, errTargetLimit
		}
	}
	if storage > inline || out.size > caps["max_verified_row_bytes"].VerifiedBytes {
		return decoded{}, errTargetLimit
	}
	if r.Limits.MaxRowBytes > 0 && out.size > r.Limits.MaxRowBytes {
		return decoded{}, &PreflightError{o.StableID, 0, "row_bytes", ErrLimit}
	}
	return out, nil
}

func (r *Reader) scan(ctx context.Context, o plan.Entry, bounds Chunk, evidence scanEvidence, visit func(int64, decoded) error) error {
	if r.offline() {
		return r.archive.scan(ctx, r, o, bounds, evidence.observed, visit)
	}
	conn, err := r.pin(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var q string
	var args []any
	var pk int
	if r.Plan.PostgresSource() {
		q, args, pk = postgresRead(o, bounds)
	} else {
		q, args, pk = readSQL(o, bounds)
	}
	if pk < 0 && (o.Direct == nil && !o.Spool && (o.Kind != "view" || o.Conversion == nil || !o.Conversion.Supported) || !spoolKey(r.Plan, o) || bounds != (Chunk{})) {
		return ErrValue
	}
	var rows source.Rows
	var check func() error
	if o.Kind == "view" && !r.Plan.PostgresSource() {
		rows, err = source.ViewRows(ctx, conn, q)
	} else {
		ctx, check = source.CheckMessages(ctx)
		rows, err = conn.QueryContext(ctx, q, args...)
	}
	if err != nil {
		return r.sourceError(ctx, err)
	}
	n := len(o.Columns)
	if plan.PostgresTypes(r.Plan.Rules) {
		n++
	}
	stream := source.NewStream(scanCheckpoint(rows, evidence.purpose, bounds), n)
	defer stream.Close()
	var previous int64
	seen, drift := false, false
	var read uint64
	for stream.Next(ctx) {
		if read%128 == 0 {
			if err := r.checkMemory(); err != nil {
				return err
			}
		}
		read++
		values, err := stream.Row().Own()
		if err != nil {
			return err
		}
		if plan.PostgresTypes(r.Plan.Rules) {
			if values[n-1] != true {
				return r.rowFailure(evidence, &PreflightError{o.StableID, 0, "postgresql_frame_bytes", errTargetLimit})
			}
			values = values[:n-1]
		}
		var id int64
		if pk >= 0 {
			var ok bool
			id, ok = values[pk].(int64)
			if !ok || seen && id <= previous || bounds.After != nil && id <= *bounds.After || bounds.Through != nil && id > *bounds.Through {
				return r.rowFailure(evidence, ErrValue)
			}
			previous, seen = id, true
		}
		pair, err := r.decode(o, values, evidence.observed)
		if err != nil {
			return r.rowFailure(evidence, err)
		}
		// Record conclusive drift before a sort, block write or later
		// source read can fail. Read-only comparisons may keep scanning.
		if !drift && evidence.exceedsPreflight() {
			if err := r.contentDrift(evidence.purpose); err != nil {
				return err
			}
			drift = true
		}
		if err = visit(id, pair); err != nil {
			return err
		}
	}
	if err = stream.Err(); err != nil {
		return r.sourceError(ctx, err)
	}
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	return r.CheckFreeze()
}

func postgresRead(o plan.Entry, bounds Chunk) (string, []any, int) {
	pk := primaryIndex(o)
	q := plan.PostgresSelect(o.PostgresName(), o.Columns, false)
	if pk < 0 {
		return q, nil, -1
	}
	key := "d." + catalog.QuotePostgres(o.PrimaryKey[0])
	var conditions []string
	var args []any
	if bounds.After != nil {
		conditions = append(conditions, key+"> $1")
		args = append(args, *bounds.After)
	}
	if bounds.Through != nil {
		conditions = append(conditions, fmt.Sprintf("%s<= $%d", key, len(args)+1))
		args = append(args, *bounds.Through)
	}
	if len(conditions) > 0 {
		q += " WHERE " + strings.Join(conditions, " AND ")
	}
	return q + " ORDER BY " + key + " ASC", args, pk
}
