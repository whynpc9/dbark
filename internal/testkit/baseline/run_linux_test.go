//go:build oceanbase

package baseline

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/dbtls"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/target/obdriver"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/value"
)

const (
	fixture = `CREATE TABLE public.baseline AS
 SELECT i::bigint AS id, ((i-4096.5)*123456789.000019)::numeric(28,6) AS amount,
 CASE i%7 WHEN 0 THEN NULL WHEN 1 THEN '' ELSE '测试📦 '||repeat(md5(i::text),16) END AS label,
 sha256(i::text::bytea) AS payload
 FROM generate_series(1,8192) i;`
	readSource = "SELECT id,amount::text,label,payload FROM public.baseline ORDER BY id"
)

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Measure encrypted traffic on the target socket, including response waits.
// No payloads, addresses or connection parameters are recorded.
type meter struct{ bytes, ns atomic.Int64 }
type wire struct {
	net.Conn
	*meter
}

func (w wire) Read(p []byte) (int, error) {
	start := time.Now()
	n, err := w.Conn.Read(p)
	w.add(n, start)
	return n, err
}

func (w wire) Write(p []byte) (int, error) {
	start := time.Now()
	n, err := w.Conn.Write(p)
	w.add(n, start)
	return n, err
}

func (w *meter) add(n int, start time.Time) {
	w.ns.Add(time.Since(start).Nanoseconds())
	w.bytes.Add(int64(n))
}

func (w *meter) dial(ctx context.Context, network, address string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return wire{c, w}, nil
}

func targetSession(t *testing.T, d testkit.SQLTarget, traffic *meter) (*sql.Conn, string) {
	u, err := url.Parse(d.URL())
	require(t, err)
	tls, err := dbtls.Client(u.Hostname(), d.CAFile)
	require(t, err)
	password, _ := u.User.Password()
	cfg := obdriver.Config(d.Address, u.User.Username(), password, "dbark_probe", tls)
	cfg.DialFunc = traffic.dial
	connector, err := mysql.NewConnector(cfg)
	require(t, err)
	db := sql.OpenDB(connector)
	t.Cleanup(func() { db.Close() })
	c, err := db.Conn(t.Context())
	require(t, err)
	t.Cleanup(func() { c.Close() })
	id, err := obdriver.Initialize(t.Context(), c, "dbark_probe", "dbark_t", "dbark_probe")
	require(t, err)
	return c, id.Version
}

func encoder(t *testing.T) value.Encoder {
	pg := &catalog.PostgresType{Family: "builtin"}
	e, err := value.NewVersion(value.PostgresVersion, "baseline", "postgresql_oceanbase_mysql_v1", []catalog.Column{
		{Name: "id", Type: "bigint", Postgres: pg},
		{Name: "amount", Type: "numeric", Precision: 28, Scale: 6, Postgres: pg},
		{Name: "label", Type: "text", Nullable: true, Postgres: pg},
		{Name: "payload", Type: "bytea", Postgres: pg},
	})
	require(t, err)
	return e
}

func readAll(t *testing.T, rows *sql.Rows) [][]any {
	defer rows.Close()
	out := make([][]any, 0, rowCount)
	for rows.Next() {
		var id int64
		var amount string
		var label *string
		var payload []byte
		require(t, rows.Scan(&id, &amount, &label, &payload))
		row := []any{id, amount, nil, payload}
		if label != nil {
			row[2] = *label
		}
		out = append(out, row)
	}
	require(t, rows.Err())
	if len(out) != rowCount {
		t.Fatal("incomplete read")
	}
	return out
}

func logicalSize(t *testing.T, e value.Encoder, rows [][]any) int64 {
	var size int64
	for _, r := range rows {
		frame, err := e.Encode(r)
		require(t, err)
		size += int64(len(frame))
	}
	return size
}

// This fixture has a unique integer key, so the canonical row hashes
// have a stable total order on both sides, independent of collation.
func digest(t *testing.T, e value.Encoder, rows [][]any) string {
	h := sha256.New()
	for _, r := range rows {
		sum, err := e.RowHash(r)
		require(t, err)
		h.Write(sum[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func roundTrip(t *testing.T, e value.Encoder, rows [][]any, expected string) int64 {
	var key [32]byte
	_, err := rand.Read(key[:])
	require(t, err)
	const env = "DBARK_BASELINE_KEY"
	t.Setenv(env, base64.StdEncoding.EncodeToString(key[:]))
	dir := filepath.Join(t.TempDir(), "spool")
	s, err := spool.Open(dir, env, true, spool.Limits{MaxJSONBytes: 1 << 20, InventoryBytes: 1 << 20, TempDiskBudgetBytes: 64 << 20})
	require(t, err)
	defer s.Close()
	b := spool.Block{Format: spool.Version, Encoding: value.PostgresVersion, Table: expected, Contract: hex.EncodeToString(e.Schema[:]), Rows: rowCount, Columns: len(rows[0])}
	header, err := s.WriteJSON(spool.Start, b)
	require(t, err)
	block, err := s.Write(expected+"-00000000.data", false, func(w io.Writer) error {
		return b.Encode(w, func(emit func([]any) error) error {
			for _, r := range rows {
				if err := emit(r); err != nil {
					return err
				}
			}
			return nil
		})
	})
	require(t, err)
	refs := []spool.Ref{header, block}
	_, err = s.Seal(t.Context(), refs, refs, nil)
	require(t, err)
	var decoded [][]any
	_, err = s.Read(block.Name, func(r io.Reader) error {
		return b.Decode(r, 1<<20, 1<<20, func(row []any) error { decoded = append(decoded, row); return nil })
	})
	require(t, err)
	if got := digest(t, e, decoded); got != expected {
		t.Fatal("spool changed the dataset")
	}
	return s.Used()
}

// Both statements use exactly the same transaction boundaries and receipts.
// This is a microbenchmark, not a second migration or recovery implementation.
func transfer(t *testing.T, c *sql.Conn, m *meter, rows [][]any, size int64, a *trial) {
	ctx := t.Context()
	var commits []time.Duration
	query := "INSERT INTO sample31 VALUES " + strings.TrimSuffix(strings.Repeat("(?,?,?,?),", a.Batch), ",")
	firstBytes, firstNS := m.bytes.Load(), m.ns.Load()
	start := time.Now()
	var committing time.Duration
	var attempts int
	for off := 0; off < len(rows); off += chunkRows {
		attempts++
		tx, err := c.BeginTx(ctx, nil)
		require(t, err)
		_, err = tx.ExecContext(ctx, "INSERT INTO receipts31 VALUES (?,0)", off)
		require(t, err)
		stmt, err := tx.PrepareContext(ctx, query)
		require(t, err)
		for i := off; i < off+chunkRows; i += a.Batch {
			args := make([]any, 0, 4*a.Batch)
			for _, r := range rows[i : i+a.Batch] {
				args = append(args, r...)
			}
			res, err := stmt.ExecContext(ctx, args...)
			require(t, err)
			n, err := res.RowsAffected()
			require(t, err)
			if n != int64(a.Batch) {
				t.Fatal("incomplete statement")
			}
			require(t, obdriver.Warnings(ctx, tx))
		}
		require(t, stmt.Close())
		_, err = tx.ExecContext(ctx, "UPDATE receipts31 SET qty=? WHERE start_row=?", chunkRows, off)
		require(t, err)
		before := time.Now()
		err = tx.Commit()
		elapsed := time.Since(before)
		require(t, err)
		commits = append(commits, elapsed)
		committing += elapsed
	}
	a.Stages["target_write"] = throughput(rowCount, size, time.Since(start)-committing)
	a.Stages["network"] = throughput(rowCount, m.bytes.Load()-firstBytes, time.Duration(m.ns.Load()-firstNS))
	a.Stages["commit"] = throughput(rowCount, size, committing)
	a.Commits = latency(commits)
	a.Retries = attempts - len(commits)
}

func verify(t *testing.T, e value.Encoder, pg *sql.Tx, c *sql.Conn, expected string) string {
	ctx := t.Context()
	fresh, err := pg.QueryContext(ctx, readSource)
	require(t, err)
	original := readAll(t, fresh)
	if got := digest(t, e, original); got != expected {
		t.Fatal("source changed")
	}
	result, err := c.QueryContext(ctx, obdriver.Strong+"id,amount,label,payload FROM sample31 ORDER BY id")
	require(t, err)
	got := digest(t, e, readAll(t, result))
	if got != expected {
		t.Fatal("content differs")
	}
	var receipts, valid int
	err = c.QueryRowContext(ctx, obdriver.Strong+`COUNT(*),SUM(qty=? AND MOD(start_row,?)=0 AND start_row>=0 AND start_row<?) FROM receipts31`, chunkRows, chunkRows, rowCount).Scan(&receipts, &valid)
	require(t, err)
	if receipts != rowCount/chunkRows || valid != receipts {
		t.Fatal("incomplete ledger")
	}
	for _, tc := range []struct {
		id     int
		amount any
		code   uint16
	}{{0, "0", 3819}, {rowCount + 1, original[0][1], 1062}} {
		_, err := c.ExecContext(ctx, "INSERT INTO sample31 VALUES (?,?,NULL,?)", tc.id, tc.amount, []byte{0})
		if !obdriver.IsError(err, tc.code) {
			t.Fatal("constraint not enforced", tc.code, err)
		}
	}
	return got
}

func logPosition(t *testing.T, d testkit.SQLTarget) int64 {
	// Disposable single OBServer user tenant, no duplicate replicas.
	n, err := strconv.ParseInt(d.Admin(t, "SELECT SUM(END_LSN) FROM oceanbase.GV$OB_LOG_STAT;"), 10, 64)
	require(t, err)
	return n
}

func measure(t *testing.T, pg *sql.Tx, ob testkit.SQLTarget, e value.Encoder, r *report, strategy string, batch int) {
	ctx := t.Context()
	m := new(meter)
	c, version := targetSession(t, ob, m)
	if r.Target != "" && r.Target != version {
		t.Fatal("different targets")
	}
	r.Target = version
	a := trial{Strategy: strategy, Batch: batch, Stages: map[string]measurement{}}
	start := time.Now()
	result, err := pg.QueryContext(ctx, readSource)
	require(t, err)
	rows := readAll(t, result)
	reading := time.Since(start)
	start = time.Now()
	hash := digest(t, e, rows)
	elapsed := time.Since(start)
	size := logicalSize(t, e, rows)
	a.Stages["canonical"] = throughput(rowCount, size, elapsed)
	a.Stages["source_read"] = throughput(rowCount, size, reading)
	if r.Dataset != "" && hash != r.Dataset {
		t.Fatal("different inputs")
	}
	r.Dataset = hash
	start = time.Now()
	a.PeakDisk = roundTrip(t, e, rows, hash)
	a.Stages["spool"] = throughput(rowCount, a.PeakDisk, time.Since(start))
	ddl := func(q string) {
		t.Helper()
		_, err := c.ExecContext(ctx, q)
		require(t, err)
		require(t, obdriver.Warnings(ctx, c))
	}
	ddl("CREATE TABLE sample31(id BIGINT PRIMARY KEY,amount DECIMAL(28,6) NOT NULL,label VARCHAR(1024),payload VARBINARY(32) NOT NULL)")
	ddl("CREATE TABLE receipts31(start_row INT PRIMARY KEY,qty INT NOT NULL)")
	before := logPosition(t, ob)
	transfer(t, c, m, rows, size, &a)
	start = time.Now()
	ddl("CREATE UNIQUE INDEX unique_amount31 ON sample31(amount)")
	a.Stages["index"] = throughput(rowCount, size, time.Since(start))
	start = time.Now()
	ddl("ALTER TABLE sample31 ADD CONSTRAINT positive31 CHECK(id>0)")
	a.Stages["constraint"] = throughput(rowCount, size, time.Since(start))
	a.LogGrowth = logPosition(t, ob) - before
	if a.LogGrowth <= 0 {
		t.Fatal("missing tenant log delta")
	}
	start = time.Now()
	a.Verified = verify(t, e, pg, c, hash)
	a.Stages["full_verify"] = throughput(rowCount, size, time.Since(start))
	var usage syscall.Rusage
	require(t, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
	a.PeakRSS = int64(usage.Maxrss) * 1024
	ddl("DROP TABLE receipts31")
	ddl("DROP TABLE sample31")
	r.Trials = append(r.Trials, a)
}

func TestMeasureBaseline(t *testing.T) {
	out := os.Getenv("DBARK_BASELINE_OUT")
	if out == "" {
		t.Skip("run make baseline to start disposable databases")
	}
	d := testkit.StartDatabase(t, "postgresql")
	d.SQL(t, fixture)
	ob := testkit.StartSQLTarget(t, "oceanbase_mysql")
	ob.Admin(t, "GRANT INDEX, ALTER ON dbark_probe.* TO 'dbark_probe'@'%';")
	db, err := source.Open(source.Postgres, d.DSN("postgres", d.Password), d.CAFile)
	require(t, err)
	defer db.Close()
	pg, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	require(t, err)
	defer pg.Rollback()
	src, _ := source.Driver(source.Postgres)
	r := report{
		Version: 1, Measured: time.Now().UTC(), Platform: runtime.GOOS + "/" + runtime.GOARCH, Go: runtime.Version(),
		SourceDriver: src.SHA256, Driver: profile.OceanBaseDriver.SHA256,
		Rows: rowCount, Chunk: chunkRows, Acceptance: acceptance,
	}
	require(t, pg.QueryRowContext(t.Context(), "SHOW server_version_num").Scan(&r.Source))
	e := encoder(t)
	for _, cfg := range strategies {
		if !t.Run(cfg.name, func(t *testing.T) {
			measure(t, pg, ob, e, &r, cfg.name, cfg.batch)
		}) {
			return
		}
	}
	if len(r.Trials) != len(strategies) {
		t.Fatal("incomplete comparison")
	}
	require(t, pg.Commit())
	data, err := json.MarshalIndent(r, "", "  ")
	require(t, err)
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	require(t, err)
	_, err = fmt.Fprintln(f, string(data))
	require(t, err)
	require(t, f.Close())
}
