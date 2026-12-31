package probe

import (
	"bytes"
	"context"
	"database/sql"
	"errors"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

const pgRows = `SELECT decode(v, 'hex') FROM (VALUES (1, '0011'), (2, 'ff22')) AS t(i,v) ORDER BY i`
const msRows = `SELECT v FROM (VALUES (1,0x0011), (2,0xff22)) AS t(i,v) ORDER BY i`

// Force an error after more than one network packet of synthetic results.
const pgBroken = `SELECT repeat('x',4096), 1/(i-64) FROM generate_series(1,64) AS t(i)`
const msBroken = `SELECT REPLICATE('x',4096), 1/(a.i*8+b.i-63)
	FROM (VALUES (0),(1),(2),(3),(4),(5),(6),(7)) AS a(i)
	CROSS JOIN (VALUES (0),(1),(2),(3),(4),(5),(6),(7)) AS b(i)`

func streamChecks(ctx context.Context, r *profile.Report, conn *sql.Conn) {
	normal, broken := pgRows, pgBroken
	if r.Profile.Environment.Adapter == source.SQLServer {
		normal, broken = msRows, msBroken
	}
	rows, err := conn.QueryContext(ctx, normal)
	if err == nil && normalStream(ctx, rows) {
		r.Record("row_ownership", profile.Supported, "two binary rows", "view expired, queued bytes retained, clean EOF")
	} else {
		r.Record("row_ownership", profile.Unsupported, "two binary rows", "invalid row lifetime, value or EOF")
	}
	rows, err = conn.QueryContext(ctx, broken)
	if err == nil && abnormalStream(ctx, rows, divisionByZero) {
		r.Record("stream_error", profile.Supported, "division by zero in synthetic row stream", "rows received before error, abnormal termination surfaced")
	} else {
		r.Record("stream_error", profile.Unsupported, "division by zero in synthetic row stream", "did not observe rows followed by a terminal error")
	}
}

// Exercise the same contract on real rows and on a source reusing one buffer.
func normalStream(ctx context.Context, rows source.Rows) bool {
	stream := source.NewStream(rows, 1)
	defer stream.Close()
	if !stream.Next(ctx) {
		return false
	}
	view := stream.Row()
	first, err := view.Own()
	if err != nil || !stream.Next(ctx) {
		return false
	}
	if _, err := view.Own(); !errors.Is(err, source.ErrExpired) {
		return false
	}
	last := stream.Row()
	second, err := last.Own()
	if err != nil || stream.Next(ctx) || stream.Err() != nil {
		return false
	}
	if _, err := last.Own(); !errors.Is(err, source.ErrExpired) {
		return false
	}
	a, okA := first[0].([]byte)
	b, okB := second[0].([]byte)
	return okA && okB && bytes.Equal(a, []byte{0, 0x11}) && bytes.Equal(b, []byte{0xff, 0x22})
}

func divisionByZero(err error) bool {
	var pg interface{ SQLState() string }
	var ms interface{ SQLErrorNumber() int32 }
	return (errors.As(err, &pg) && pg.SQLState() == "22012") ||
		(errors.As(err, &ms) && ms.SQLErrorNumber() == 8134)
}

func abnormalStream(ctx context.Context, rows source.Rows, expected func(error) bool) bool {
	stream := source.NewStream(rows, 2)
	defer stream.Close()
	count := 0
	for stream.Next(ctx) {
		count++
	}
	return count > 0 && count < 64 && expected(stream.Err()) && ctx.Err() == nil
}
