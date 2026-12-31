package sqlprobe

import (
	"bytes"
	"context"
	"strings"

	"github.com/whynpc9/dbark/internal/target"
)

const (
	maxBindings  = 1024
	maxStatement = 64 << 10
)

func (f *fixture) seriesCheck(ctx context.Context) error {
	rows, err := f.control.QueryContext(ctx, f.series)
	if err != nil {
		return err
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var n int
		if err = rows.Scan(&n); err != nil {
			return err
		}
		count++
		if n != count {
			return errValue
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if count != 4097 {
		return target.ErrIncomplete
	}
	return nil
}

func (f *fixture) bindings(ctx context.Context) error {
	q := f.bind("SELECT COUNT(*) FROM " + f.locks + " WHERE id=1 AND 42 IN (" + tuples("?", maxBindings) + ")")
	args := make([]any, maxBindings)
	for i := range args {
		args[i] = 0
	}
	for want := 0; want <= 1; want++ {
		args[maxBindings-1] = want * 42
		var got int
		if err := f.control.QueryRowContext(ctx, q, args...).Scan(&got); err != nil {
			return err
		}
		if got != want {
			return errValue
		}
	}
	return nil
}

func (f *fixture) statement(ctx context.Context) error {
	const left = "SELECT /*"
	right := f.bind("*/ 40 + ?")
	q := left + strings.Repeat("x", maxStatement-len(left)-len(right)) + right
	var got int
	if err := f.control.QueryRowContext(ctx, q, 2).Scan(&got); err != nil {
		return err
	}
	if got != 42 {
		return errValue
	}
	return nil
}

func (f *fixture) writeValues(ctx context.Context, cols, tuple string, args [][]any, width int) error {
	s := &store{fixture: f}
	raw, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	t := raw.(*transaction)
	defer t.Rollback()
	q := f.bind("INSERT INTO " + f.values + " (" + cols + ") VALUES " + tuples(tuple, width))
	stmt, err := t.tx.PrepareContext(ctx, q)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for len(args) > 0 {
		var batch []any
		for _, row := range args[:width] {
			batch = append(batch, row...)
		}
		r, err := stmt.ExecContext(ctx, batch...)
		if err = t.check(ctx, r, err, int64(width)); err != nil {
			return err
		}
		args = args[width:]
	}
	if err = t.stamp(ctx); err != nil {
		return err
	}
	return t.Commit()
}

// Bind decimal and calendar text directly. Store the UTC offset separately,
// since a normalized timestamp cannot recover the submitted offset.
func (f *fixture) golden(ctx context.Context, multi bool) error {
	const amount = "-123456789012345678901234567890.12345678"
	const text = "中文🧪e\u0301  "
	const local = "2024-02-29 23:59:59.123456"
	guid := []byte{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	base, width := 1, 1
	if multi {
		base, width = 11, 2
	}
	err := f.writeValues(ctx, "id,amount,txt,local_ts,offset_minutes,bits,guid", "(?,CAST(? AS DECIMAL(38,8)),?,?,?,"+f.binaryParam+",?)", [][]any{
		{base, amount, text, local, 345, f.binaryArg([]byte{0, 128, 255, 1}), guid},
		{base + 1, "1.23456789", "second", local, -210, f.binaryArg([]byte{255, 0}), guid},
		{base + 2, nil, "", nil, nil, f.binaryArg([]byte{}), nil},
		{base + 3, nil, nil, nil, nil, nil, nil},
	}, width)
	if err != nil {
		return err
	}
	for i, want := range []struct {
		amount, txt, bits string
		offset            int
	}{
		{amount, text, "0080FF01", 345}, {"1.23456789", "second", "FF00", -210},
	} {
		var dec, txt, ts, bits, uuid string
		var offset int
		q := f.bind("SELECT " + f.readValues + " FROM " + f.values + " WHERE id=?")
		err = f.control.QueryRowContext(ctx, q, base+i).Scan(&dec, &txt, &ts, &offset, &bits, &uuid)
		if err != nil {
			return err
		}
		if dec != want.amount || txt != want.txt || ts != local || offset != want.offset || bits != want.bits || uuid != "00112233445566778899AABBCCDDEEFF" {
			return errValue
		}
	}
	var txt string
	var bin []byte
	var separate int
	q := f.bind(`SELECT e.txt,e.bits,CASE WHEN e.txt IS NOT NULL AND e.bits IS NOT NULL AND e.amount IS NULL
		AND n.txt IS NULL AND n.bits IS NULL THEN 1 ELSE 0 END FROM ` + f.values + " e CROSS JOIN " + f.values + " n WHERE e.id=? AND n.id=?")
	if err = f.control.QueryRowContext(ctx, q, base+2, base+3).Scan(&txt, &bin, &separate); err != nil {
		return err
	}
	if txt != "" || len(bin) != 0 || separate != 1 {
		return errValue
	}
	return nil
}

func (f *fixture) lob(ctx context.Context, n int) error {
	buf := make([]byte, n)
	for i := range buf {
		buf[i] = byte(i*17 + 3)
	}
	txt := strings.Repeat("Z", n)
	if err := f.writeValues(ctx, "id,large_bin,large_text", "(?,?,?)", [][]any{{21, buf, txt}}, 1); err != nil {
		return err
	}
	var binN, textN int
	var bin []byte
	var got string
	err := f.control.QueryRowContext(ctx, "SELECT octet_length(large_bin),octet_length(large_text),large_bin,large_text FROM "+f.values+" WHERE id=21").
		Scan(&binN, &textN, &bin, &got)
	if err != nil {
		return err
	}
	if binN != n || textN != n || !bytes.Equal(buf, bin) || got != txt {
		return errValue
	}
	return nil
}

// Test the driver's direct []byte path separately. A valid alternative
// encoding must never conceal a driver that conflates empty and NULL.
func (f *fixture) directBinary(ctx context.Context) error {
	if err := f.writeValues(ctx, "id,bits", "(?,?)", [][]any{{34, []byte{}}, {35, nil}}, 1); err != nil {
		return err
	}
	var ok int
	q := "SELECT COUNT(*) FROM " + f.values + " WHERE (id=34 AND bits IS NOT NULL AND octet_length(bits)=0) OR (id=35 AND bits IS NULL)"
	if err := f.control.QueryRowContext(ctx, q).Scan(&ok); err != nil {
		return err
	}
	if ok != 2 {
		return errValue
	}
	return nil
}
