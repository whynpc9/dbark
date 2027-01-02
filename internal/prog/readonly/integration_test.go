package readonly

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

const keyName = "DBARK_READONLY_TEST_KEY"

func setKey(t *testing.T) {
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		t.Fatal("random test key")
	}
	t.Setenv(keyName, base64.StdEncoding.EncodeToString(k[:]))
}

func fixture(t *testing.T, db testkit.Database, user string) config.Source {
	t.Helper()
	dsn := db.DSN(user, db.Password)
	schema := "math40"
	if db.Kind == source.SQLServer {
		dsn = strings.Replace(dsn, "database=master", "database=prog40", 1)
		schema = "dbo"
	}
	t.Setenv("DBARK_READONLY_TEST_SOURCE", dsn)
	return config.Source{Kind: db.Kind, Schemas: []string{schema}, Credential: config.Credential{Env: "DBARK_READONLY_TEST_SOURCE"}, CAFile: db.CAFile}
}

func TestReadonlyPostgreSQL(t *testing.T) {
	db := testkit.StartDatabase(t, source.Postgres)
	db.SQL(t, "CREATE USER reader40 WITH PASSWORD '"+db.Password+"';"+`
GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO reader40;
CREATE SCHEMA math40;
GRANT USAGE ON SCHEMA math40 TO reader40;
CREATE TABLE math40.audit40(x integer);
GRANT INSERT ON math40.audit40 TO reader40;
CREATE SEQUENCE math40.counter40;
CREATE FUNCTION math40.plusone(x integer) RETURNS integer LANGUAGE SQL IMMUTABLE AS $$SELECT x+1$$;
CREATE FUNCTION math40.pluspl(x integer) RETURNS integer LANGUAGE plpgsql STABLE AS $$BEGIN RETURN x+1; END;$$;
CREATE FUNCTION math40.boundcall(x integer) RETURNS integer LANGUAGE SQL IMMUTABLE RETURN math40.plusone(x);
CREATE FUNCTION math40.unbound(x integer) RETURNS integer LANGUAGE SQL IMMUTABLE AS $$SELECT math40.plusone(x)$$;
CREATE FUNCTION math40.nondet(x integer) RETURNS integer LANGUAGE SQL VOLATILE AS $$SELECT x+1$$;
CREATE FUNCTION math40.transitive(x integer) RETURNS integer LANGUAGE SQL STABLE RETURN math40.nondet(x);
CREATE FUNCTION math40.hidden(x integer) RETURNS integer LANGUAGE SQL STABLE AS $$SELECT nextval('math40.counter40')::integer$$;
CREATE FUNCTION math40.writes(x integer) RETURNS integer LANGUAGE plpgsql IMMUTABLE AS $$BEGIN INSERT INTO math40.audit40 VALUES (x); RETURN x; END;$$;
CREATE FUNCTION math40.dynamic40(x integer) RETURNS integer LANGUAGE plpgsql STABLE AS $$BEGIN EXECUTE 'SELECT 1'; RETURN x; END;$$;
CREATE FUNCTION math40.definer(x integer) RETURNS integer LANGUAGE SQL STABLE SECURITY DEFINER AS $$SELECT x+1$$;
CREATE FUNCTION math40.settings(x integer) RETURNS integer LANGUAGE SQL STABLE SET search_path=math40 AS $$SELECT x+1$$;
CREATE FUNCTION math40.ambiguous(x integer) RETURNS integer LANGUAGE SQL IMMUTABLE AS $$SELECT x+1$$;
CREATE FUNCTION math40.ambiguous(x bigint) RETURNS bigint LANGUAGE SQL IMMUTABLE AS $$SELECT x+1$$;
CREATE FUNCTION math40.default40(x integer DEFAULT 1) RETURNS integer LANGUAGE SQL IMMUTABLE AS $$SELECT x+1$$;
`)
	cfg := fixture(t, db, "reader40")
	ctx := t.Context()
	// Grant INSERT only to the fixture. The engine must reject even a write
	// the account could otherwise make. No such probe exists in production.
	txFor(t, cfg, nil, func(tx *sql.Tx) {
		if _, _, _, err := loadPostgres(ctx, tx, cfg.Schemas, "math40", "plusone"); err != nil {
			t.Fatal(err)
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO math40.audit40 VALUES (1)")
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "25006" {
			t.Fatal("transaction did not enforce read-only")
		}
	})
	txFor(t, cfg, nil, func(tx *sql.Tx) {
		if _, _, _, err := loadPostgres(ctx, tx, cfg.Schemas, "math40", "plusone"); err != nil {
			t.Fatal(err)
		}
		limit, stop := context.WithTimeout(ctx, 2*difftest.CallTimeout)
		defer stop()
		_, err := tx.ExecContext(limit, "SELECT pg_catalog.pg_sleep(12)")
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "57014" || limit.Err() != nil {
			t.Fatal("server did not apply statement timeout")
		}
	})
	if db.SQL(t, `SELECT count(*) FROM pg_stat_activity WHERE usename='reader40' AND (state='active' OR xact_start IS NOT NULL)`) != "0" {
		t.Fatal("PostgreSQL call survived rollback")
	}
	for _, name := range []string{"plusone", "pluspl", "boundcall"} {
		t.Run(name, func(t *testing.T) {
			inv, k, err := PostgreSQL(ctx, cfg, "math40", name)
			if err != nil {
				t.Fatal(err)
			}
			if name == "boundcall" && len(inv.Objects) != 2 {
				t.Fatal("missing callee")
			}
			r, c := requestFor(t, inv, k)
			a := approved(t, cfg, r)
			assertCalls(t, cfg, r, a, c)
			if name == "boundcall" {
				s, err := r.Open(cfg, keyName, a)
				if err != nil || s.Begin(ctx) != nil {
					t.Fatal("cannot start approved session")
				}
				defer s.Close()
				db.SQL(t, `CREATE OR REPLACE FUNCTION math40.plusone(x integer) RETURNS integer LANGUAGE SQL IMMUTABLE AS $$SELECT x+2$$;`)
				if _, err := s.Run(ctx, c); !errors.Is(err, ErrProtection) {
					t.Fatal("call accepted a callee replaced since Begin")
				}
				refuseLive(t, cfg, r, a)
			}
		})
	}
	for _, name := range []string{"unbound", "nondet", "transitive", "hidden", "writes", "dynamic40", "definer", "settings", "ambiguous", "default40", "absent"} {
		if _, _, err := PostgreSQL(ctx, cfg, "math40", name); !errors.Is(err, ErrImpure) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if db.SQL(t, `SELECT (SELECT count(*) FROM math40.audit40)=0 AND NOT is_called FROM math40.counter40`) != "t" {
		t.Fatal("unexpected source changes")
	}
}

func TestReadonlySQLServer(t *testing.T) {
	db := testkit.StartDatabase(t, source.SQLServer)
	db.SQL(t, "CREATE LOGIN reader40 WITH PASSWORD='"+db.Password+"'\nGO\nCREATE LOGIN alt40 WITH PASSWORD='"+db.Password+"'\nGO\n"+`
CREATE DATABASE prog40
GO
USE prog40
GO
SET QUOTED_IDENTIFIER ON
SET ANSI_NULLS ON
GO
CREATE USER reader40 FOR LOGIN reader40
CREATE USER alt40 FOR LOGIN alt40
GRANT VIEW DEFINITION TO alt40
GRANT SELECT ON sys.sql_expression_dependencies TO alt40
GRANT EXECUTE ON SCHEMA::dbo TO alt40
GRANT VIEW DEFINITION TO reader40
GRANT SELECT ON sys.sql_expression_dependencies TO reader40
GRANT EXECUTE ON SCHEMA::dbo TO reader40
GRANT SELECT ON SCHEMA::dbo TO reader40
CREATE TABLE dbo.canary40(v int)
INSERT dbo.canary40 VALUES (1)
GRANT INSERT ON dbo.canary40 TO reader40
GO
CREATE FUNCTION dbo.plusone(@x int) RETURNS int AS BEGIN RETURN @x+1 END
GO
CREATE FUNCTION dbo.calls(@x int) RETURNS int AS BEGIN RETURN dbo.plusone(@x) END
GO
CREATE FUNCTION dbo.assign40(@x int) RETURNS int AS BEGIN DECLARE @y int; SELECT @y = @x+1; RETURN @y END
GO
CREATE FUNCTION dbo.add40(@x int) RETURNS int AS BEGIN DECLARE @y int = @x; SELECT @y += 1; RETURN @y END
GO
CREATE FUNCTION dbo.lookup40(@x int) RETURNS int AS BEGIN DECLARE @y int; SELECT @y = v FROM dbo.canary40; RETURN @y END
GO
CREATE FUNCTION dbo.global40(@x int) RETURNS int AS BEGIN RETURN @@LOCK_TIMEOUT END
GO
CREATE FUNCTION dbo.nested40(@x int) RETURNS int AS BEGIN RETURN dbo.global40(@x) END
GO
CREATE FUNCTION dbo.version40(@x int) RETURNS int AS BEGIN DECLARE @y int; SELECT @y = LEN(@@VERSION); RETURN @y END
GO
CREATE FUNCTION dbo.dbts40(@x int) RETURNS int AS BEGIN RETURN DATALENGTH(@@DBTS) END
GO
CREATE FUNCTION dbo.server40(@x int) RETURNS int AS BEGIN RETURN LEN(@@SERVERNAME) END
GO
CREATE FUNCTION dbo.literal40(@x int) RETURNS int AS BEGIN /* @@LOCK_TIMEOUT */ DECLARE @s nvarchar(20) = N'@@VERSION'; RETURN @x+1 END
GO
CREATE FUNCTION dbo.inline40(@x int) RETURNS TABLE AS RETURN (SELECT @x+1 AS v)
GO
CREATE FUNCTION dbo.empty40(@x int) RETURNS TABLE AS RETURN (SELECT @x+1 AS v WHERE 1=0)
GO
CREATE FUNCTION dbo.multiple40(@x int) RETURNS TABLE AS RETURN (SELECT @x+1 AS v UNION ALL SELECT @x+2)
GO
CREATE FUNCTION dbo.table40(@x int) RETURNS @t TABLE(v int) AS BEGIN INSERT INTO @t VALUES (@x) RETURN END
GO
CREATE FUNCTION dbo.reads40(@x int) RETURNS int AS BEGIN RETURN (SELECT MAX(v) FROM dbo.canary40) END
GO
CREATE FUNCTION dbo.indirect(@x int) RETURNS int AS BEGIN RETURN dbo.reads40(@x) END
GO
CREATE FUNCTION dbo.owner40(@x int) RETURNS int WITH EXECUTE AS OWNER AS BEGIN RETURN @x+1 END
GO
CREATE FUNCTION dbo.clrformat(@x int) RETURNS nvarchar(40) AS BEGIN RETURN FORMAT(@x,'d') END
GO
CREATE PROCEDURE dbo.writes40 AS INSERT dbo.canary40 VALUES (2)
GO
`)
	cfg := fixture(t, db, "reader40")
	read := func() inventory.Result {
		pool, err := connect(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		res, err := inventory.Inspect(t.Context(), pool, cfg.Kind, cfg.Schemas)
		if err != nil || !res.Complete {
			t.Fatal("incomplete reader catalog")
		}
		return res
	}
	res := read()
	objects := map[string]inventory.Object{}
	for _, o := range res.Objects {
		objects[o.Name] = o
	}
	for _, name := range []string{"table40", "writes40", "reads40", "lookup40", "indirect", "owner40"} {
		o, ok := objects[name]
		if !ok {
			t.Fatalf("missing catalog object %s", name)
		}
		if _, err := closure(res.Inventory, o.StableID); !errors.Is(err, ErrImpure) {
			t.Errorf("admitted %s", name)
		}
	}
	request := func(name string) (Request, difftest.Call) {
		o := objects[name]
		text, ok := res.Text(o.StableID)
		if !ok {
			t.Fatal("no definition")
		}
		out, err := o.Outline(res.Source, text)
		if err != nil {
			t.Fatal("outline")
		}
		result := o.Signature.Returns
		if o.Kind == inventory.InlineTableFunction {
			result = &o.Signature.Columns[0]
		}
		k := &difftest.Contract{StableID: o.StableID, Schema: o.Schema, Name: o.Name, Outline: out, Returns: difftest.Field{Column: result.Column()},
			Parameters: []difftest.Field{{Source: "x", Column: o.Signature.Parameters[0].Column()}}}
		return requestFor(t, res.Inventory, k)
	}
	r, c := request("calls")
	setKey(t)
	if _, err := r.Inspect(t.Context(), cfg, keyName); !errors.Is(err, ErrProtection) {
		t.Fatal("writable database admitted", err)
	}
	db.SQL(t, "ALTER DATABASE prog40 SET READ_ONLY")
	a := approved(t, cfg, r)
	assertCalls(t, cfg, r, a, c)
	alt := fixture(t, db, "alt40")
	if _, err := r.Inspect(t.Context(), alt, keyName); err != nil {
		t.Fatal("control login cannot independently pass the catalog checks", err)
	}
	refuseLive(t, alt, r, a)
	refuseLive(t, fixture(t, db, "sa"), r, a)
	cfg = fixture(t, db, "reader40")
	for _, name := range []string{"global40", "nested40", "version40", "dbts40", "server40"} {
		t.Run(name, func(t *testing.T) {
			req, _ := request(name)
			if _, err := req.Inspect(t.Context(), cfg, keyName); !errors.Is(err, ErrImpure) {
				t.Fatalf("global state read was not rejected as impure: %v", err)
			}
		})
	}
	for _, name := range []string{"assign40", "add40", "literal40"} {
		t.Run(name, func(t *testing.T) {
			req, call := request(name)
			assertCalls(t, cfg, req, approved(t, cfg, req), call)
		})
	}
	for _, name := range []string{"inline40", "empty40", "multiple40"} {
		t.Run(name, func(t *testing.T) {
			req, call := request(name)
			data := approved(t, cfg, req)
			if name == "inline40" {
				assertCalls(t, cfg, req, data, call)
				return
			}
			s, err := req.Open(cfg, keyName, data)
			if err != nil || s.Begin(t.Context()) != nil {
				t.Fatal("could not check inline result shape")
			}
			defer s.Close()
			if _, err := s.Run(t.Context(), call); !errors.Is(err, ErrProtection) {
				t.Fatal("unexpected row count admitted", err)
			}
		})
	}
	f, _ := request("clrformat")
	if _, err := f.Inspect(t.Context(), cfg, keyName); !errors.Is(err, ErrImpure) {
		t.Fatal("CLR-backed builtin admitted", err)
	}
	txFor(t, cfg, nil, func(tx *sql.Tx) {
		if _, _, err := inspectSQLServer(t.Context(), tx, cfg.Schemas, objects["inline40"].StableID); err != nil {
			t.Fatal("iTVF purity", err)
		}
		_, err := tx.ExecContext(t.Context(), "INSERT INTO dbo.canary40 VALUES (2)")
		var e interface{ SQLErrorNumber() int32 }
		if !errors.As(err, &e) || e.SQLErrorNumber() != 3906 {
			t.Fatal("database did not enforce read-only")
		}
	})
	// v1.12.0 marks a context deadline (a net.Error) as a bad connection.
	// The runner treats an unconfirmed rollback as unsafe, even here. Check
	// the server independently after database/sql discards this connection.
	txFor(t, cfg, driver.ErrBadConn, func(tx *sql.Tx) {
		if _, _, err := inspectSQLServer(t.Context(), tx, cfg.Schemas, objects["calls"].StableID); err != nil {
			t.Fatal(err)
		}
		limit, stop := context.WithTimeout(t.Context(), difftest.CallTimeout)
		defer stop()
		start := time.Now()
		_, err := tx.ExecContext(limit, "WAITFOR DELAY '00:00:12'")
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) >= 2*difftest.CallTimeout {
			t.Fatal("driver did not cancel the statement")
		}
	})
	if db.SQL(t, `SELECT COUNT(*) FROM sys.dm_exec_sessions WHERE login_name='reader40' AND (open_transaction_count>0 OR status='running')`) != "0" {
		t.Fatal("SQL Server call survived rollback")
	}
	db.SQL(t, "ALTER DATABASE prog40 SET READ_WRITE")
	refuseLive(t, cfg, r, a)
	db.SQL(t, "USE prog40\nGO\nSET QUOTED_IDENTIFIER ON\nSET ANSI_NULLS ON\nGO\nALTER FUNCTION dbo.plusone(@x int) RETURNS int AS BEGIN RETURN @x+2 END\nGO\nUSE master\nGO\nALTER DATABASE prog40 SET READ_ONLY")
	refuseLive(t, cfg, r, a)
	if db.SQL(t, "SELECT COUNT(*) FROM prog40.dbo.canary40") != "1" {
		t.Fatal("unexpected source change")
	}
}

func txFor(t *testing.T, cfg config.Source, wantRollback error, do func(*sql.Tx)) {
	t.Helper()
	db, err := connect(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := begin(t.Context(), db, cfg.Kind)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		t.Helper()
		if !errors.Is(tx.Rollback(), wantRollback) {
			t.Error("unexpected rollback state")
		}
	}()
	do(tx)
}

func approved(t *testing.T, cfg config.Source, r Request) []byte {
	t.Helper()
	setKey(t)
	b, err := r.Inspect(t.Context(), cfg, keyName)
	if err != nil {
		t.Fatal("production inspection", err)
	}
	a, err := b.Confirm(keyName, "test operator", "synthetic fixture")
	if err != nil {
		t.Fatal("approval", err)
	}
	return a
}

func assertCalls(t *testing.T, cfg config.Source, r Request, a []byte, c difftest.Call) {
	t.Helper()
	ctx := t.Context()
	s, err := r.Open(cfg, keyName, a)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Run(ctx, c); !errors.Is(err, ErrApproval) {
		t.Fatal("ran before Begin")
	}
	expired, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
	defer cancel()
	if err := s.Begin(expired); !errors.Is(err, ErrProtection) {
		t.Fatal("expired deadline was not a safety refusal", err)
	}
	if err := s.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	wrong := c
	wrong.Arguments = []any{int64(99)}
	if _, err := s.Run(ctx, wrong); !errors.Is(err, ErrApproval) {
		t.Fatal("substituted input")
	}
	wrong.Arguments = []any{float64(7)}
	if _, err := s.Run(ctx, wrong); !errors.Is(err, ErrApproval) {
		t.Fatal("substituted input type")
	}
	wrong = c
	wrong.Rows = [][][]any{{{int64(1)}}}
	if _, err := s.Run(ctx, wrong); !errors.Is(err, ErrApproval) {
		t.Fatal("accepted fixture")
	}
	for range difftest.Repetitions {
		o, err := s.Run(ctx, c)
		if err != nil || len(o.Arguments) != 1 || o.Arguments[0] != int64(7) || len(o.Results) != 1 || o.Results[0].Value != int64(8) {
			t.Fatal("incorrect approved call", err)
		}
	}
	if _, err := s.Run(ctx, c); !errors.Is(err, ErrApproval) {
		t.Fatal("unapproved extra call")
	}
	if err := s.End(ctx); err != nil {
		t.Fatal(err)
	}
}

func refuseLive(t *testing.T, cfg config.Source, r Request, a []byte) {
	t.Helper()
	s, err := r.Open(cfg, keyName, a)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Begin(t.Context()); !errors.Is(err, ErrProtection) && !errors.Is(err, ErrImpure) {
		t.Fatal("stale source was not rejected", err)
	}
}
