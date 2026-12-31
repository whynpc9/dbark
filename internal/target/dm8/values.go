//go:build dm8

package dm8

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"

	"github.com/whynpc9/dbark/internal/target"
)

var errGolden = errors.New("native SQL result differs from the golden value")

// Probe ceilings, not engine maxima. Both use exactly the recorded size.
const maxBindings = 1024
const maxStatement = 64 << 10
const maxValue = 16 << 20

// Whole LOB sizes do not establish the inline row limit. The planner
// reserves row and field overhead inside this measured payload budget.
const inlineBytes = 7900

func (f *fixture) inlineValues(ctx context.Context) error {
	c, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer c.Close()
	buf := make([]byte, inlineBytes)
	for i := range buf {
		buf[i] = byte(i*31 + 7)
	}
	for id, table := range []string{f.fixed, f.variable} {
		if err := exactlyOne(c.ExecContext(ctx, "INSERT INTO "+table+" (ID, VAL) VALUES(?,?)", id, buf)); err != nil {
			return err
		}
		var got []byte
		if err := f.control.QueryRowContext(ctx, "SELECT VAL FROM "+table+" WHERE ID=?", id).Scan(&got); err != nil {
			return err
		}
		if !bytes.Equal(got, buf) {
			return errGolden
		}
	}
	return nil
}

// CAST to TIMESTAMP(7) loses the seventh digit on this release. Exercise
// the actual prepared text conversions and a separate native SQL reader.
func (f *fixture) coreTypes(ctx context.Context) error {
	c, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer c.Close()
	const tiny = "0.00000000000000000000000000000000000001"
	const whole = "-99999999999999999999999999999999999999"
	const clock = "23:59:59.123456"
	buf := []byte{0, 1, 2, 3, 0xfe, 0xff, 0, 0}
	q := "INSERT INTO " + f.values + ` (ID,FLAG,FP,DAY_VAL,CLOCK_VAL,WALL_VAL,ZONE_VAL,FIXED_BYTES,FRACTION_VAL,WHOLE_VAL)
		VALUES (?,?,?,CAST(? AS DATE),CAST(? AS TIME(6)),TO_TIMESTAMP(?,'YYYY-MM-DD HH24:MI:SS.FF7'),
		TO_TIMESTAMP_TZ(?,'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM'),?,CAST(? AS DECIMAL(38,38)),CAST(? AS DECIMAL(38,0)))`
	for i, test := range []struct {
		number        float64
		local, offset string
	}{
		{math.SmallestNonzeroFloat64, "0001-01-01 00:00:00.0000001", "-00:30"},
		{math.MaxFloat64, "9999-12-31 23:59:59.9999999", "+14:00"},
		{math.Copysign(0, -1), "2024-02-29 01:00:00.1234567", "-12:59"},
		{-math.MaxFloat32, "2000-01-01 00:00:00.0000000", "+00:00"},
	} {
		id, flag := 101+i, int64(i%2)
		zoned := test.local + " " + test.offset
		if err := exactlyOne(c.ExecContext(ctx, q, id, flag, test.number, test.local[:10], clock, test.local, zoned, buf, tiny, whole)); err != nil {
			return err
		}
		var b int64
		var fp float64
		var d, tm, ts, tz, binary, dec, integer string
		err = f.control.QueryRowContext(ctx, `SELECT CAST(FLAG AS BIGINT),FP,TO_CHAR(DAY_VAL,'YYYY-MM-DD'),
			TO_CHAR(CLOCK_VAL,'HH24:MI:SS.FF6'),TO_CHAR(WALL_VAL,'YYYY-MM-DD HH24:MI:SS.FF7'),
			TO_CHAR(ZONE_VAL,'YYYY-MM-DD HH24:MI:SS.FF7 TZH:TZM'),RAWTOHEX(FIXED_BYTES),
			CAST(FRACTION_VAL AS VARCHAR(64)),CAST(WHOLE_VAL AS VARCHAR(64)) FROM `+f.values+" WHERE ID=?", id).
			Scan(&b, &fp, &d, &tm, &ts, &tz, &binary, &dec, &integer)
		if err != nil {
			return err
		}
		if b != flag || math.Float64bits(fp) != math.Float64bits(test.number) || d != test.local[:10] ||
			tm != clock || ts != test.local || tz != zoned || binary != "00010203FEFF0000" || dec != tiny || integer != whole {
			return errGolden
		}
	}
	return nil
}

func (f *fixture) noTruncation(ctx context.Context) error {
	rows, err := f.control.QueryContext(ctx, "SELECT LEVEL FROM DUAL CONNECT BY LEVEL<=4097 ORDER BY 1")
	if err != nil {
		return err
	}
	defer rows.Close()
	var n int
	for rows.Next() {
		n++
		var v int
		if err = rows.Scan(&v); err != nil {
			return err
		}
		if v != n {
			return errGolden
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if n != 4097 {
		return target.ErrIncomplete
	}
	return nil
}

func (f *fixture) bindings(ctx context.Context) error {
	q := "SELECT COUNT(*) FROM DUAL WHERE 42 IN (" + strings.Repeat("?,", maxBindings-1) + "?)"
	args := make([]any, maxBindings)
	for i := range args {
		args[i] = 0
	}
	for want := 0; want <= 1; want++ {
		args[maxBindings-1] = 42 * want
		var got int
		if err := f.control.QueryRowContext(ctx, q, args...).Scan(&got); err != nil {
			return err
		}
		if got != want {
			return errGolden
		}
	}
	return nil
}

func (f *fixture) statement(ctx context.Context) error {
	const left = "SELECT /*"
	const right = "*/ 40 + ? FROM DUAL"
	q := left + strings.Repeat("x", maxStatement-len(left)-len(right)) + right
	var got int
	if err := f.control.QueryRowContext(ctx, q, 2).Scan(&got); err != nil {
		return err
	}
	if got != 42 {
		return errGolden
	}
	return nil
}

// Bind decimal and temporal literals as text with explicit native casts.
// Native formatting, byte order and NULL predicates are independent of the
// driver's decimal/time/UUID decoding.
func (f *fixture) golden(ctx context.Context, batch bool) error {
	c, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer c.Close()
	tx, err := c.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const amount = "-123456789012345678901234567890.12345678"
	const text = "中文🧪e\u0301  "
	const local = "2024-02-29 23:59:59.123456"
	const offset = "2024-02-29 23:59:59.123456 +05:45"
	guid := []byte{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	base := 1
	if batch {
		base = 11
	}
	query := "INSERT INTO " + f.values + ` (ID,AMOUNT,TXT,LOCAL_TS,ORIGINAL_TS,BITS,GUID)
		VALUES (?,CAST(? AS DECIMAL(38,8)),?,TO_TIMESTAMP(?,'YYYY-MM-DD HH24:MI:SS.FF6'),
		TO_TIMESTAMP_TZ(?,'YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM'),?,?)`
	records := [][]any{
		{base, amount, text, local, offset, []byte{0, 128, 255, 1}, guid},
		{base + 1, "1.23456789", "second", local, offset, []byte{0xff, 0}, guid},
	}
	if batch {
		result, err := tx.ExecContext(ctx, query, records)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 2 {
			return target.ErrIncomplete
		}
	} else {
		for _, row := range records {
			if err = exactlyOne(tx.ExecContext(ctx, query, row...)); err != nil {
				return err
			}
		}
	}
	if err = exactlyOne(tx.ExecContext(ctx, "INSERT INTO "+f.values+" (ID,TXT,BITS,AMOUNT) VALUES (?,?,?,?)", base+2, "", []byte{}, nil)); err != nil {
		return err
	}
	if err = exactlyOne(tx.ExecContext(ctx, "INSERT INTO "+f.values+" (ID,TXT,BITS) VALUES (?,?,?)", base+3, nil, nil)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, want := range []struct{ decimal, txt, bits string }{{amount, text, "0080FF01"}, {"1.23456789", "second", "FF00"}} {
		var dec, txt, ts, tz, bits, uuid string
		err = f.control.QueryRowContext(ctx, `SELECT TO_CHAR(AMOUNT),TXT,TO_CHAR(LOCAL_TS,'YYYY-MM-DD HH24:MI:SS.FF6'),
			TO_CHAR(ORIGINAL_TS,'YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM'),RAWTOHEX(BITS),RAWTOHEX(GUID) FROM `+f.values+" WHERE ID=?", base).
			Scan(&dec, &txt, &ts, &tz, &bits, &uuid)
		if err != nil {
			return err
		}
		if dec != want.decimal || txt != want.txt || ts != local || tz != offset || bits != want.bits || uuid != "00112233445566778899AABBCCDDEEFF" {
			return errGolden
		}
		base++
	}
	var empty string
	var binary []byte
	var separate int
	err = f.control.QueryRowContext(ctx, `SELECT E.TXT,E.BITS,CASE WHEN E.TXT IS NOT NULL AND E.BITS IS NOT NULL AND E.AMOUNT IS NULL
		AND N.TXT IS NULL AND N.BITS IS NULL THEN 1 ELSE 0 END FROM `+f.values+" E,"+f.values+" N WHERE E.ID=? AND N.ID=?", base, base+1).
		Scan(&empty, &binary, &separate)
	if err != nil {
		return err
	}
	if empty != "" || len(binary) != 0 || separate != 1 {
		return errGolden
	}
	return nil
}

func (f *fixture) lob(ctx context.Context, n int) error {
	if n <= 0 || n > maxValue {
		return target.ErrIncomplete
	}
	buf := make([]byte, n)
	for i := range buf {
		buf[i] = byte(i*17 + 3)
	}
	txt := strings.Repeat("Z", n)
	c, _, err := f.pin(ctx, f.db)
	if err != nil {
		return err
	}
	defer c.Close()
	tx, err := c.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = exactlyOne(tx.ExecContext(ctx, "INSERT INTO "+f.values+" (ID,LARGE_BIN,LARGE_TEXT) VALUES (21,?,?)", buf, txt)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	var binN, textN int
	var gotBin []byte
	var gotText string
	err = f.control.QueryRowContext(ctx, "SELECT LENGTH(LARGE_BIN),LENGTH(LARGE_TEXT),LARGE_BIN,LARGE_TEXT FROM "+f.values+" WHERE ID=21").
		Scan(&binN, &textN, &gotBin, &gotText)
	if err != nil {
		return err
	}
	if binN != n || textN != n || gotText != txt || !bytes.Equal(buf, gotBin) {
		return errGolden
	}
	return nil
}
