package twin

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/sqlcall"
	"github.com/whynpc9/dbark/internal/prog/workspace"
)

// maxRows bounds what one case deletes inside its transaction.
const maxRows = 100_000

type table struct {
	difftest.Table
	name    string
	rows    int64
	prepare string // empties the table inside the transaction
	seed    *seed  // nil without an identity column
}

// seed describes the identity counter. An explicit value beyond the counter
// moves it, and no rollback moves it back. A reseed does roll back, though,
// and nothing is beyond the limit of the type. So a case first raises the
// counter to that limit.
type seed struct {
	column string
	limit  string
	state  string // last_value, which must not change
	down   bool
}

func (s *seed) move(table, to string) string {
	return "DBCC CHECKIDENT(N'" + strings.ReplaceAll(table, "'", "''") + "',RESEED," + to + ") WITH NO_INFOMSGS;"
}

func (s *Session) seed(ctx context.Context, name string) (*seed, error) {
	var v seed
	var typ string
	var precision int
	err := s.conn.QueryRowContext(ctx, `SELECT name,TYPE_NAME(system_type_id),precision,CASE WHEN CONVERT(numeric(38,0),increment_value)<0 THEN 1 ELSE 0 END,
		COALESCE(CONVERT(varchar(40),last_value),'') FROM sys.identity_columns WHERE object_id=OBJECT_ID(@p1)`, name).Scan(&v.column, &typ, &precision, &v.down, &v.state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	limits, ok := map[string][2]string{"tinyint": {"0", "255"}, "smallint": {"-32768", "32767"}, "int": {"-2147483648", "2147483647"},
		"bigint": {"-9223372036854775808", "9223372036854775807"}}[typ]
	if typ == "decimal" || typ == "numeric" {
		nines := strings.Repeat("9", precision)
		limits, ok = [2]string{"-" + nines, nines}, precision > 0
	}
	if !ok {
		return nil, ErrDefinition
	}
	v.limit = limits[1]
	if v.down {
		v.limit = limits[0]
	}
	return &v, nil
}

// Session is the source side of a test.
type Session struct {
	db           *sql.DB
	conn         *sql.Conn
	reg          Registration
	root         *workspace.Root
	contract     *difftest.Contract
	expected     Expected
	tables       []table
	effectsReady bool
}

// Open connects with the twin's credential only and proves which database it
// reached before anything else runs there.
func Open(ctx context.Context, root *workspace.Root, reg Registration, c config.Twin, contract *difftest.Contract, want Expected) (*Session, error) {
	db, err := open(ctx, c.Credential, c.CAFile)
	if err != nil {
		return nil, err
	}
	s := &Session{db: db, reg: reg, root: root, contract: contract, expected: want}
	if s.conn, err = db.Conn(ctx); err == nil {
		err = s.check(ctx)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) Close() error {
	if s.conn != nil {
		s.conn.Close()
	}
	return s.db.Close()
}

func (s *Session) check(ctx context.Context) error {
	id, replica, err := identify(ctx, s.conn)
	if err != nil {
		return err
	}
	if id.production(s.root.Inventory.Source, s.reg.Source.DatabaseGUID) {
		return ErrProduction
	}
	known := s.reg.Twin
	known.ProductVersion = id.ProductVersion // an update keeps the database
	if id != known {
		return ErrOther
	}
	if replica {
		return ErrReplica
	}
	return nil
}

// Begin checks the definitions and learns how to empty each fixture table.
func (s *Session) Begin(ctx context.Context) error {
	if err := matches(ctx, s.db, s.expected); err != nil {
		return err
	}
	if _, err := s.conn.ExecContext(ctx, sqlcall.Settings); err != nil {
		return err
	}
	s.tables = nil
	s.effectsReady = false
	for _, t := range s.contract.Tables {
		v := table{Table: t, name: catalog.QuoteSQLServer(t.Schema) + "." + catalog.QuoteSQLServer(t.Name)}
		var triggers int
		var checks sql.NullString
		// Foreign keys on both ends would demand rows that no case mentions.
		err := s.conn.QueryRowContext(ctx, `DECLARE @id int=OBJECT_ID(@p1);
			SELECT (SELECT COUNT(*) FROM sys.triggers WHERE parent_id=@id AND is_disabled=0),
			(SELECT STRING_AGG(CONVERT(nvarchar(max),N'ALTER TABLE '+QUOTENAME(OBJECT_SCHEMA_NAME(parent_object_id))+N'.'+QUOTENAME(OBJECT_NAME(parent_object_id))+N' NOCHECK CONSTRAINT '+QUOTENAME(name)),N';')
				FROM sys.foreign_keys WHERE (parent_object_id=@id OR referenced_object_id=@id) AND is_disabled=0)`, v.name).Scan(&triggers, &checks)
		if err != nil {
			return err
		}
		if v.seed, err = s.seed(ctx, v.name); err != nil {
			return err
		}
		if v.rows, err = s.count(ctx, v.name); err != nil {
			return err
		}
		if v.rows > maxRows {
			return ErrTooLarge
		}
		if triggers > 0 && s.contract.Trigger == nil {
			v.prepare += "DISABLE TRIGGER ALL ON " + v.name + ";"
		}
		if checks.Valid {
			v.prepare += checks.String + ";"
		}
		if v.rows > 0 {
			v.prepare += "DELETE FROM " + v.name + ";"
		}
		s.tables = append(s.tables, v)
	}
	if s.contract.Trigger != nil {
		if err := s.triggerBindings(ctx); err != nil {
			return err
		}
		if err := s.effectTables(ctx); err != nil {
			return err
		}
		s.effectsReady = true
	} else if s.contract.Procedure != nil {
		if err := s.procedureTables(ctx); err != nil {
			return err
		}
		s.effectsReady = true
	}
	return nil
}

func (s *Session) count(ctx context.Context, name string) (n int64, err error) {
	err = s.conn.QueryRowContext(ctx, "SELECT COUNT_BIG(*) FROM "+name).Scan(&n)
	return n, err
}

// End runs the checks again. A changed twin makes the results worthless.
func (s *Session) End(ctx context.Context) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	for _, t := range s.tables {
		n, err := s.count(ctx, t.name)
		if err != nil {
			return err
		}
		now, err := s.seed(ctx, t.name)
		if err != nil {
			return err
		}
		if n != t.rows || t.seed != nil && (now == nil || *now != *t.seed) {
			return ErrDirty
		}
	}
	if s.contract.Trigger != nil {
		if err := s.triggerBindings(ctx); err != nil {
			return err
		}
	}
	return matches(ctx, s.db, s.expected)
}

// Run executes one case in a transaction that always rolls back.
func (s *Session) Run(ctx context.Context, c difftest.Call) (out difftest.Outcome, err error) {
	if s.contract.HasEffects() {
		return s.procedure(ctx, c)
	}
	if _, err := s.conn.ExecContext(ctx, "BEGIN TRANSACTION"); err != nil {
		return out, err
	}
	discard := false
	defer func() {
		if discard {
			// A cancelled call or a refused fixture can leave the session with
			// IDENTITY_INSERT switched on. Closing it also rolls back.
			err = errors.Join(err, s.reconnect(ctx))
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), difftest.CallTimeout)
		defer cancel()
		var open int
		e := s.conn.QueryRowContext(clean, "IF @@TRANCOUNT>0 ROLLBACK TRANSACTION; SELECT @@TRANCOUNT").Scan(&open)
		if e == nil && open != 0 {
			e = ErrDirty
		}
		err = errors.Join(err, e)
	}()
	setup := func(err error) error {
		if out.Setup = sqlcall.Failure(err); out.Setup != nil {
			discard = true
			return nil
		}
		return err
	}
	for i, t := range s.tables {
		if err := s.fill(ctx, t, c.Rows[i]); err != nil {
			return out, setup(err)
		}
	}
	for _, t := range s.tables {
		rows, err := s.read(ctx, t)
		if err != nil {
			return out, setup(err)
		}
		out.Rows = append(out.Rows, rows)
	}
	call, cancel := context.WithTimeout(ctx, difftest.CallTimeout)
	defer cancel()
	var r difftest.Result
	out.Arguments, r, err = sqlcall.Scalar(call, s.conn, s.contract, c)
	switch {
	case err == nil:
	case ctx.Err() == nil && call.Err() != nil:
		discard, r, err = true, difftest.Result{Timeout: true}, nil
	case out.Arguments == nil:
		return out, setup(err)
	default:
		if r.Failure = sqlcall.Failure(err); r.Failure == nil {
			return out, err
		}
		err = nil
	}
	out.Results = []difftest.Result{r}
	return out, err
}

func (s *Session) reconnect(ctx context.Context) error {
	s.conn.Close()
	var err error
	if s.conn, err = s.db.Conn(ctx); err != nil {
		return err
	}
	if err := s.check(ctx); err != nil {
		return err
	}
	_, err = s.conn.ExecContext(ctx, sqlcall.Settings)
	return err
}

func (s *Session) fill(ctx context.Context, t table, rows [][]any) error {
	if t.prepare != "" {
		if _, err := s.conn.ExecContext(ctx, t.prepare); err != nil {
			return err
		}
	}
	if len(rows) == 0 {
		return nil
	}
	var names, values []string
	var at []int
	for i, f := range t.Columns {
		if f.Computed || f.RowVersion {
			continue
		}
		at = append(at, i)
		names, values = append(names, catalog.QuoteSQLServer(f.Column.Name)), append(values, sqlcall.Assign(f.Column, "@p"+strconv.Itoa(len(at))))
	}
	insert := "INSERT INTO " + t.name + "(" + strings.Join(names, ",") + ") VALUES(" + strings.Join(values, ",") + ")"
	// The option works for one table at a time.
	if t.seed != nil {
		if _, err := s.conn.ExecContext(ctx, t.seed.move(t.name, t.seed.limit)); err != nil {
			return err
		}
		insert = "SET IDENTITY_INSERT " + t.name + " ON;" + insert + ";SET IDENTITY_INSERT " + t.name + " OFF"
	}
	for _, r := range rows {
		args := make([]any, len(at))
		for i, j := range at {
			args[i] = sqlcall.Bind(t.Columns[j].Column, r[j])
		}
		if _, err := s.conn.ExecContext(ctx, insert, args...); err != nil {
			return err
		}
	}
	if t.seed == nil {
		return nil
	}
	// The function sees the counter that these rows alone would give.
	last := "MAX"
	if t.seed.down {
		last = "MIN"
	}
	_, err := s.conn.ExecContext(ctx, "DECLARE @v numeric(38,0)=(SELECT "+last+"("+catalog.QuoteSQLServer(t.seed.column)+") FROM "+t.name+");"+t.seed.move(t.name, "@v"))
	return err
}

func (s *Session) tableRows(ctx context.Context, t table) (*sql.Rows, error) {
	list := make([]string, len(t.Columns))
	for i, f := range t.Columns {
		list[i] = sqlcall.Project(f.Column, catalog.QuoteSQLServer(f.Column.Name))
	}
	return s.conn.QueryContext(ctx, "SELECT "+strings.Join(list, ",")+" FROM "+t.name)
}

func (s *Session) read(ctx context.Context, t table) ([][]any, error) {
	rows, err := s.tableRows(ctx, t)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := [][]any{}
	for rows.Next() {
		row, err := sqlcall.Scan(rows, t.Columns)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
