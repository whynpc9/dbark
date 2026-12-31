package probe

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

// The SQL literals and expected Go values are deliberately independent. Never
// generate either side by round-tripping through the decoder under test.
const pgGolden = `SELECT
	CAST('-12345678901234567890123456789.123456789' AS numeric(38,9)),
	'中文🧪é  '::text, ''::text,
	timestamp '2024-02-29 23:15:01.123456',
	timestamptz '2024-02-29 23:15:01.123456+05:45',
	decode('00ff0180', 'hex'), decode('', 'hex'),
	'00112233-4455-6677-8899-aabbccddeeff'::uuid, NULL::text`

const msGolden = `SELECT
	CAST('-12345678901234567890123456789.123456789' AS decimal(38,9)),
	N'中文🧪é  ', N'',
	CAST('2024-02-29T23:15:01.1234567' AS datetime2(7)),
	CAST('2024-02-29T23:15:01.1234567+05:45' AS datetimeoffset(7)),
	0x00ff0180, CAST(0x AS varbinary(8)),
	CAST('00112233-4455-6677-8899-aabbccddeeff' AS uniqueidentifier), CAST(NULL AS nvarchar(10))`

func exactDecimal(value any) bool {
	const want = "-12345678901234567890123456789.123456789"
	switch v := value.(type) {
	case string:
		return v == want
	case []byte:
		return string(v) == want
	default:
		// In particular, never format a float to make it look exact.
		return false
	}
}

func checkValues(r *profile.Report, values []any) {
	check := func(name string, ok bool, limit string) {
		if ok {
			r.Record(name, profile.Supported, limit, "matched independent golden value")
		} else {
			r.Record(name, profile.Unsupported, limit, "unexpected driver type or golden value mismatch")
		}
	}
	check("exact_decimal", exactDecimal(values[0]), "signed decimal(38,9) with nonzero low digits")
	check("unicode", values[1] == "中文🧪e\u0301  ", "CJK, supplementary character, combining mark and trailing spaces")
	check("empty_string", values[2] == "", "empty, non-NULL text")
	local, okLocal := values[3].(time.Time)
	offset, okOffset := values[4].(time.Time)
	if r.Profile.Environment.Adapter == source.SQLServer {
		check("local_timestamp", okLocal && local.Format("2006-01-02T15:04:05.999999999") == "2024-02-29T23:15:01.1234567", "datetime2(7)")
		check("datetime_offset", okOffset && offset.Format(time.RFC3339Nano) == "2024-02-29T23:15:01.1234567+05:45", "datetimeoffset(7), +05:45 preserved")
		id, ok := values[7].([]byte)
		check("uuid", ok && bytes.Equal(id, []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}), "GUID conversion enabled, RFC byte order")
	} else {
		check("local_timestamp", okLocal && local.Format("2006-01-02T15:04:05.999999999") == "2024-02-29T23:15:01.123456", "timestamp(6)")
		check("instant", okOffset && offset.UTC().Format(time.RFC3339Nano) == "2024-02-29T17:30:01.123456Z", "timestamptz preserves an instant, original offset not asserted")
		check("uuid", values[7] == "00112233-4455-6677-8899-aabbccddeeff", "canonical UUID text")
	}
	b, ok := values[5].([]byte)
	check("binary", ok && bytes.Equal(b, []byte{0, 255, 1, 128}), "embedded NUL and high bytes")
	empty, ok := values[6].([]byte)
	check("empty_binary", ok && empty != nil && len(empty) == 0, "empty, non-NULL binary")
	check("null", values[8] == nil, "SQL NULL")
}

func golden(ctx context.Context, r *profile.Report, conn *sql.Conn) {
	query := pgGolden
	if r.Profile.Environment.Adapter == source.SQLServer {
		query = msGolden
	}
	values := make([]any, 9)
	dst := make([]any, len(values))
	for i := range values {
		dst[i] = &values[i]
	}
	if err := conn.QueryRowContext(ctx, query).Scan(dst...); err != nil {
		r.Record("golden_read", profile.Unsupported, "synthetic scalar SELECT", "query or driver decode failed")
		return
	}
	r.Record("golden_read", profile.Supported, "synthetic scalar SELECT", "all nine values decoded")
	checkValues(r, values)
}

func largeValues(ctx context.Context, r *profile.Report, conn *sql.Conn, n int) {
	query := "SELECT repeat('x', $1), repeat('y', $1)"
	if r.Profile.Environment.Adapter == source.SQLServer {
		query = "SELECT REPLICATE(CAST('x' AS varchar(max)), @p1), REPLICATE(CAST('y' AS varchar(max)), @p1)"
	}
	var first, second any
	err := conn.QueryRowContext(ctx, query, n).Scan(&first, &second)
	a, okA := first.(string)
	b, okB := second.(string)
	const limit = "ASCII payload bytes, whole values buffered, no streaming or larger size inferred"
	if err != nil || !okA || !okB || len(a) != n || len(b) != n || strings.Count(a, "x") != n || strings.Count(b, "y") != n {
		for _, name := range []string{"max_verified_value_bytes", "max_verified_row_bytes"} {
			r.Record(name, profile.Unsupported, limit, "large row read failed, truncated or changed")
		}
		return
	}
	r.Record("max_verified_value_bytes", profile.Supported, limit, "all bytes matched in both columns")
	r.VerifiedBytes("max_verified_value_bytes", int64(n))
	r.Record("max_verified_row_bytes", profile.Supported, limit, "two full columns in one row")
	r.VerifiedBytes("max_verified_row_bytes", 2*int64(n))
}
