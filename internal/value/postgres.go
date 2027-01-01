package value

import (
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
)

const PostgresVersion = "dbark-canonical-v3"

func postgresType(c catalog.Column) (Type, error) {
	t := Type{Name: c.Name, Nullable: c.Nullable}
	if c.Postgres.Family != "builtin" || c.Postgres.Extension != "" || c.Postgres.OIDCandidate {
		return Type{}, ErrValue
	}
	switch c.Type {
	case "character varying":
		if c.MaxBytes == -1 {
			t.Kind, t.Width, t.Unit = "text", 1<<30, "utf8_bytes"
			return t, nil
		}
		fallthrough
	case "smallint", "int", "bigint", "boolean":
		c.Postgres = nil
		return Describe(c)
	case "numeric":
		if c.Precision < 0 || c.Precision > 1000 || c.Scale < -1000 || c.Scale > 1000 || c.Precision == 0 && c.Scale != 0 {
			return Type{}, ErrValue
		}
		t.Kind, t.Width, t.Scale = "pg_numeric", c.Precision, c.Scale
	case "timestamp", "timestamptz", "time":
		if c.Scale < 0 || c.Scale > 6 || c.Postgres.Modifier != c.Scale && !(c.Postgres.Modifier == -1 && c.Scale == 6) {
			return Type{}, ErrValue
		}
		t.Kind, t.Scale = "pg_"+c.Type, c.Scale
	case "text", "json", "jsonb":
		t.Kind, t.Width, t.Unit = c.Type, 1<<30, "utf8_bytes"
	case "bytea":
		t.Kind, t.Width = "varbinary", 1<<30
	case "uuid":
		t.Kind, t.Width = "uuid", 16
	default:
		return Type{}, ErrValue
	}
	return t, nil
}

// The servers expose numeric_out in plain decimal notation. Compare by
// numeric value, never by the number of trailing zeroes. NaN is a distinct
// native value. KingbaseES V009R002 does not accept numeric infinities.
func (t Type) pgNumeric(s string) (string, error) {
	if s == "NaN" {
		return s, nil
	}
	body, negative := strings.CutPrefix(s, "-")
	n, f, dot := strings.Cut(body, ".")
	if n == "" || dot && f == "" || len(n) > 131072 || len(f) > 16383 {
		return "", ErrValue
	}
	for _, part := range []string{n, f} {
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return "", ErrValue
			}
		}
	}
	n = strings.TrimLeft(n, "0")
	f = strings.TrimRight(f, "0")
	if n == "" && f == "" {
		return "0", nil
	}
	if t.Width > 0 {
		left := t.Width - t.Scale
		if len(n) > max(0, left) || len(f) > max(0, t.Scale) ||
			left < 0 && len(f)-len(strings.TrimLeft(f, "0")) < -left ||
			t.Scale < 0 && len(n)-len(strings.TrimRight(n, "0")) < -t.Scale {
			return "", ErrValue
		}
	}
	if n == "" {
		n = "0"
	}
	if negative {
		n = "-" + n
	}
	if f != "" {
		n += "." + f
	}
	return n, nil
}

var pgClock = regexp.MustCompile(`^([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.([0-9]{1,6}))?$`)
var pgCalendar = regexp.MustCompile(`^([0-9]{4,6})-([0-9]{2})-([0-9]{2})$`)

// Use ISO server output in a UTC session. Keep 24:00:00 distinct from
// midnight and the local calendar distinct from a UTC instant. Do not
// route through a generic time.Time binder or a Unix nanosecond count.
func (t Type) pgTemporal(s string) (string, error) {
	var prefix, zone, era string
	if t.Kind != "pg_time" {
		var date string
		date, s, _ = strings.Cut(s, " ")
		if strings.HasSuffix(s, " BC") {
			s, era = strings.TrimSuffix(s, " BC"), " BC"
		}
		if t.Kind == "pg_timestamptz" {
			if !strings.HasSuffix(s, "+00") {
				return "", ErrValue
			}
			s, zone = strings.TrimSuffix(s, "+00"), "Z"
		}
		m := pgCalendar.FindStringSubmatch(date)
		if m == nil {
			return "", ErrValue
		}
		y, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		if y < 1 || y > 294276 || era != "" && y > 4714 {
			return "", ErrValue
		}
		if era != "" {
			y = 1 - y
		}
		d := time.Date(y, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		if d.Year() != y || int(d.Month()) != month || d.Day() != day {
			return "", ErrValue
		}
		prefix = date + " "
	}
	m := pgClock.FindStringSubmatch(s)
	if m == nil || m[1] > "24" || m[2] > "59" || m[3] > "59" || len(m[4]) > t.Scale ||
		m[1] == "24" && (t.Kind != "pg_time" || m[2] != "00" || m[3] != "00" || strings.Trim(m[4], "0") != "") {
		return "", ErrValue
	}
	return prefix + s[:8] + "." + m[4] + strings.Repeat("0", 6-len(m[4])) + zone + era, nil
}

// PostgresWire decodes the common source and readback binary projection.
// An empty hex string is a present, zero-byte bytea. SQL NULL is handled
// independently by the caller. UUID uses network order on both servers.
func PostgresWire(c catalog.Column, raw any) (any, error) {
	if c.Type != "bytea" && c.Type != "uuid" {
		return raw, nil
	}
	s, ok := raw.(string)
	if !ok {
		return nil, ErrValue
	}
	b, err := hex.DecodeString(s)
	if err != nil || c.Type == "uuid" && len(b) != 16 {
		return nil, ErrValue
	}
	return b, nil
}
