package sqlprobe

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/programs"
)

// Fixed names keep the destructive part away from real schemas. Both are
// created by the administrator together with one table in the second.
const (
	programSandbox  = "dbark_sandbox"
	programBusiness = "dbark_business"
	programWitness  = "dbark_witness"
)

type programTest struct {
	dialect           programs.Dialect
	mode              string
	sandbox, business endpoint // empty if not supplied
	open              func(context.Context, endpoint) (*sql.Conn, error)
}

// KingbaseES namespaces are schemas of one database. OceanBase accounts use
// a database of their own.
func database(scheme, account string) string {
	if scheme == "kingbase" {
		return sandbox
	}
	return account
}

func accounts(o target.Options, scheme string, main endpoint) (*programTest, error) {
	t := new(programTest)
	if o.Sandbox == "" && o.Business == "" {
		return t, nil
	}
	for _, a := range []struct {
		dsn, name string
		dest      *endpoint
	}{{o.Sandbox, programSandbox, &t.sandbox}, {o.Business, programBusiness, &t.business}} {
		e, err := parseAs(a.dsn, scheme, o.CAFile, a.name)
		if err != nil || e.address != main.address || e.tenant != main.tenant {
			return nil, target.ErrDSN
		}
		*a.dest = e
	}
	return t, nil
}

func lease(ctx context.Context, d driver.Connector, init func(*sql.Conn) error) (*sql.Conn, error) {
	db := sql.OpenDB(d)
	db.SetMaxIdleConns(0)
	defer db.Close() // the leased connection stays open
	c, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if err := init(c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func expect(ctx context.Context, c *sql.Conn, query, user, namespace string) error {
	var u, n string
	if err := c.QueryRowContext(ctx, query).Scan(&u, &n); err != nil {
		return err
	}
	if u != user || n != namespace {
		return errSession
	}
	return nil
}

func (f *fixture) programs(ctx context.Context, r *profile.Report) {
	if f.test.sandbox.address == "" {
		return
	}
	restricted, err := f.test.open(ctx, f.test.sandbox)
	if err != nil {
		programs.Unreachable(r)
		return
	}
	defer restricted.Close()
	business, err := f.test.open(ctx, f.test.business)
	if err != nil {
		programs.Unreachable(r)
		return
	}
	defer business.Close()
	err = errors.Join(ctx.Err(), f.owns(ctx))
	if err != nil {
		return
	}
	f.test.dialect.Probe(ctx, r, programs.Accounts{
		Control: programs.Guarded(f.owns, programs.Conn(f.control.Conn)), Sandbox: programs.Conn(restricted), Business: programs.Conn(business),
		Migration: programs.Object{Namespace: sandbox}, BusinessObject: programs.Object{Namespace: programBusiness, Table: programWitness},
	}, "dbk_"+strings.ToLower(rand.Text()[:16]))
}
