//go:build dm8

package dm8

import (
	"context"
	"crypto/rand"
	"database/sql"
	"regexp"
	"strconv"
	"sync/atomic"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/programs"
)

// Fixed names keep the destructive part away from real schemas.
var (
	sandboxUser  = regexp.MustCompile(`^DBARK_SANDBOX(_[A-Z0-9]{1,16})?$`)
	businessUser = regexp.MustCompile(`^DBARK_BUSINESS(_[A-Z0-9]{1,16})?$`)
)

const businessWitness = "DBARK_WITNESS"

type programTest struct{ sandbox, business endpoint }

func programAccounts(o target.Options, main endpoint) (*programTest, error) {
	if o.Sandbox == "" && o.Business == "" {
		return nil, nil
	}
	t := new(programTest)
	for _, a := range []struct {
		dsn  string
		name *regexp.Regexp
		dest *endpoint
	}{{o.Sandbox, sandboxUser, &t.sandbox}, {o.Business, businessUser, &t.business}} {
		e, err := parseEndpoint(a.dsn, o.CAFile)
		if err != nil || !a.name.MatchString(e.user) || e.address != main.address || (e.gateway == nil) != (main.gateway == nil) {
			return nil, target.ErrDSN
		}
		e.compile = new(atomic.Bool)
		*a.dest = e
	}
	return t, nil
}

// The sandbox needs no access to V$ views, so it is not inspected like the
// migration session. It connects to the same address with the same options.
func (e endpoint) lease(ctx context.Context) (*sql.Conn, error) {
	db := e.pool()
	defer db.Close() // the leased connection stays open
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var user, schema string
	err = c.QueryRowContext(ctx, "SELECT USER,SYS_CONTEXT('USERENV','CURRENT_SCHEMA') FROM DUAL").Scan(&user, &schema)
	if err == nil && (user != e.user || schema != e.user) {
		err = errSession
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// session reports the compilation warning that the driver discards.
func (e endpoint) session(c *sql.Conn) programs.Session {
	run := programs.Conn(c)
	return func(ctx context.Context, stmt string, rows bool) (string, error) {
		e.compile.Store(false)
		got, err := run(ctx, stmt, rows)
		if err == nil && e.compile.Load() {
			err = programs.Warning(strconv.Itoa(compiledWithErrors))
		}
		return got, err
	}
}

func programDialect() programs.Dialect {
	return programs.DM8(func(err error) string {
		// Positive codes come from the driver, such as a lost connection.
		if c := code(err); c < 0 {
			return strconv.Itoa(int(c))
		}
		return ""
	})
}

func (f *fixture) programs(ctx context.Context, r *profile.Report) {
	if f.test == nil {
		return
	}
	sandbox, err := f.test.sandbox.lease(ctx)
	if err != nil {
		programs.Unreachable(r)
		return
	}
	defer sandbox.Close()
	business, err := f.test.business.lease(ctx)
	if err != nil {
		programs.Unreachable(r)
		return
	}
	defer business.Close()
	programDialect().Probe(ctx, r, programs.Accounts{
		Control: programs.Guarded(f.checkGuard, programs.Conn(f.control)), Sandbox: f.test.sandbox.session(sandbox), Business: f.test.business.session(business),
		Migration: programs.Object{Namespace: f.endpoint.user}, BusinessObject: programs.Object{Namespace: f.test.business.user, Table: businessWitness},
	}, "DBK_"+rand.Text()[:16])
}
