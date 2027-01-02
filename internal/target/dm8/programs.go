//go:build dm8

package dm8

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"gitee.com/chunanyong/dm"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/sandbox"
	"github.com/whynpc9/dbark/internal/target/programs"
)

// programEndpoint accepts the verified gateway route only. The login, its
// schema and the configured namespace must be the same plain name.
func programEndpoint(a config.ProgramAccount, caFile string) (endpoint, error) {
	dsn, err := a.Resolve()
	if err != nil {
		return endpoint{}, err
	}
	e, err := parseEndpoint(dsn, caFile)
	if err != nil || e.gateway == nil || e.user != a.Namespace || !plainName.MatchString(e.user) || plan.ReservedDM8Namespace(e.user) {
		return endpoint{}, artifact.ErrInvalid
	}
	e.compile, e.refused = new(atomic.Bool), new(atomic.Int32)
	return e, nil
}

// Names in the isolation statements are not quoted.
var plainName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// AdmitSandbox proves isolation with the owners of both protected
// namespaces. It holds the migration lock, so it never runs during a load.
func AdmitSandbox(ctx context.Context, c config.Config, report profile.Report) (sandbox.Registration, error) {
	var reg sandbox.Registration
	p := c.Programs
	if p == nil || len(report.ProgramRestrictions()) > 0 || !plainName.MatchString(c.Target.Namespace) || !plainName.MatchString(p.Witness.Table) {
		return reg, artifact.ErrInvalid
	}
	m, err := openGuarded(ctx, c.Target, report)
	if err != nil {
		return reg, err
	}
	defer m.Close()
	box, err := programEndpoint(p.Sandbox, c.Target.CAFile)
	if err != nil {
		return reg, err
	}
	owner, err := programEndpoint(p.Witness, c.Target.CAFile)
	if err != nil {
		return reg, err
	}
	if box.address != m.endpoint.address || owner.address != m.endpoint.address {
		return reg, artifact.ErrInvalid
	}
	boxConn, err := box.lease(ctx)
	if err != nil {
		return reg, err
	}
	defer boxConn.Close()
	ownerConn, err := owner.lease(ctx)
	if err != nil {
		return reg, err
	}
	defer ownerConn.Close()
	id, err := identity(ctx, boxConn, box.user)
	if err != nil {
		return reg, err
	}
	// The migration account sees more settings, including COMPATIBLE_MODE,
	// and identify compared all of them with the profile.
	if id.Database != m.base.database || id.Permanent != fmt.Sprint(m.base.permanent) || id.Incarnation != fmt.Sprint(m.base.magic) || !matches(id, report) {
		return reg, artifact.ErrInvalid
	}
	witness := programs.Object{Namespace: owner.user, Table: p.Witness.Table}
	err = programDialect().Admit(ctx, programs.Accounts{
		Control: programs.Guarded(m.checkGuard, programs.Conn(m.control)), Sandbox: box.session(boxConn), Business: owner.session(ownerConn),
		Migration: programs.Object{Namespace: m.endpoint.user}, BusinessObject: witness,
	}, "DBK_"+rand.Text()[:16])
	if err != nil {
		return reg, admission(err)
	}
	return sandbox.Registration{ProfileID: report.Profile.ID, Identity: id, Migration: m.endpoint.user, Witness: witness}, nil
}

func admission(err error) error {
	if programs.Breached(err) {
		return errors.Join(sandbox.ErrBreached, err)
	}
	if errors.Is(err, programs.ErrOccupied) {
		return errors.Join(load.ErrConflict, err)
	}
	return errors.Join(sandbox.ErrUnproven, err)
}

// identity reads what PUBLIC may see of the instance.
func identity(ctx context.Context, c *sql.Conn, user string) (sandbox.Identity, error) {
	id := sandbox.Identity{Kind: "dm8", Namespace: user}
	var status, login string
	var unicode, sensitive, page int
	err := c.QueryRowContext(ctx, `SELECT USER,BUILD_VERSION,STATUS$,MODE$,SYS_CONTEXT('USERENV','DB_NAME'),DB_MAGIC,PERMANENT_MAGIC,
		SF_GET_UNICODE_FLAG(),SF_GET_CASE_SENSITIVE_FLAG(),PAGE() FROM V$INSTANCE WHERE DSC_ROLE IS NULL`).
		Scan(&login, &id.ProductVersion, &status, &id.Mode, &id.Database, &id.Incarnation, &id.Permanent, &unicode, &sensitive, &page)
	if err != nil {
		return id, err
	}
	id.ProductVersion = strings.TrimSpace(id.ProductVersion)
	id.Settings = map[string]string{"encoding": "other", "case_sensitive": fmt.Sprint(sensitive), "page_bytes": fmt.Sprint(page)}
	if unicode == 1 {
		id.Settings["encoding"] = "UTF-8"
	}
	if login != user || status != "OPEN" || id.Mode != "NORMAL" || id.ProductVersion == "" || id.Database == "" {
		return id, errSession
	}
	return id, nil
}

func matches(id sandbox.Identity, report profile.Report) bool {
	env := report.Profile.Environment
	for k, v := range id.Settings {
		if env.Settings[k] != v {
			return false
		}
	}
	return id.ProductVersion == env.ProductVersion && strings.HasPrefix(env.Mode, id.Mode+", ")
}

type programBox struct {
	endpoint
	conn *sql.Conn
	run  programs.Session
	id   sandbox.Identity
}

// OpenSandbox uses no credential except the sandbox account's own.
func OpenSandbox(ctx context.Context, c config.Config, report profile.Report) (sandbox.Target, error) {
	if c.Programs == nil || len(report.ProgramRestrictions()) > 0 || runtimeMatches(report) != nil {
		return nil, artifact.ErrInvalid
	}
	e, err := programEndpoint(c.Programs.Sandbox, c.Target.CAFile)
	if err != nil {
		return nil, err
	}
	conn, err := e.lease(ctx)
	if err != nil {
		return nil, err
	}
	b := &programBox{endpoint: e, conn: conn, run: e.session(conn)}
	id, err := identity(ctx, conn, e.user)
	if err == nil && !matches(id, report) {
		err = artifact.ErrInvalid
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	b.id = id
	return b, nil
}

func (b *programBox) Close() error { return b.conn.Close() }

func (b *programBox) Check(ctx context.Context, r sandbox.Registration) error {
	id, err := identity(ctx, b.conn, b.user)
	if err != nil {
		return err
	}
	if !r.Identity.Equal(id) {
		return artifact.ErrInvalid
	}
	if !plainName.MatchString(r.Migration) || !plainName.MatchString(r.Witness.Namespace) || !plainName.MatchString(r.Witness.Table) {
		return artifact.ErrInvalid
	}
	if err := programDialect().Repeat(ctx, b.run, r.Migration, r.Witness, "DBK_"+rand.Text()[:16]); err != nil {
		return admission(err)
	}
	return nil
}

func (b *programBox) Objects(ctx context.Context) ([]sandbox.Physical, error) {
	rows, err := b.conn.QueryContext(ctx, "SELECT OBJECT_NAME,OBJECT_TYPE,OBJECT_ID,STATUS FROM USER_OBJECTS WHERE OBJECT_TYPE NOT IN ('INDEX','CONSTRAINT')")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []sandbox.Physical
	for rows.Next() {
		var p sandbox.Physical
		var status string
		if err := rows.Scan(&p.Name, &p.Kind, &p.ID, &status); err != nil {
			return nil, err
		}
		p.Kind, p.Valid = strings.ToLower(p.Kind), status == "VALID"
		out = append(out, p)
	}
	return out, rows.Err()
}

// exec separates a refusal by the server from a lost connection.
func (b *programBox) exec(ctx context.Context, stmt string) (bool, error) {
	_, err := b.run(ctx, stmt, false)
	var w programs.Warning
	if errors.As(err, &w) {
		return true, nil
	}
	if err != nil {
		if d := diagnostic(err); d != nil {
			return false, d
		}
	}
	return false, err
}

func (b *programBox) CreateTable(ctx context.Context, ddl string) error {
	_, err := b.exec(ctx, ddl)
	return err
}

func (b *programBox) Create(ctx context.Context, stmt string) (bool, error) { return b.exec(ctx, stmt) }

func ident(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func (b *programBox) Drop(ctx context.Context, o sandbox.Physical) error {
	verb := map[string]string{sandbox.Table: "TABLE", sandbox.Function: "FUNCTION", sandbox.Procedure: "PROCEDURE", sandbox.View: "VIEW", sandbox.Trigger: "TRIGGER"}[o.Kind]
	if verb == "" {
		return artifact.ErrInvalid
	}
	// DROP TABLE/VIEW can silently remove attached objects. Require
	// explicit removal of each registered trigger first.
	if o.Kind == sandbox.Table || o.Kind == sandbox.View {
		var n int
		if err := b.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM USER_TRIGGERS WHERE TABLE_OWNER=USER AND TABLE_NAME=?", o.Name).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return sandbox.ErrDependency
		}
	}
	_, err := b.exec(ctx, "DROP "+verb+" "+ident(b.user)+"."+ident(o.Name))
	return err
}

// Diagnose returns nil if the object compiles now.
func (b *programBox) Diagnose(ctx context.Context, o sandbox.Physical) (*sandbox.Diagnostic, error) {
	if o.Kind != sandbox.Function && o.Kind != sandbox.Procedure && o.Kind != sandbox.Trigger {
		return nil, artifact.ErrInvalid
	}
	_, err := b.exec(ctx, "ALTER "+strings.ToUpper(o.Kind)+" "+ident(b.user)+"."+ident(o.Name)+" COMPILE")
	var d *sandbox.Diagnostic
	if errors.As(err, &d) {
		return d, nil
	}
	return nil, err
}

var dmPosition = regexp.MustCompile(`第\s*(\d+)\s*行(?:\s*,\s*第\s*(\d+)\s*列)?|(?i:line)\s*:?\s*(\d+)(?:\s*,\s*(?i:column)\s*:?\s*(\d+))?`)

// Positive codes come from the driver, such as a lost connection.
func diagnostic(err error) *sandbox.Diagnostic {
	var e *dm.DmError
	if !errors.As(err, &e) || e.ErrCode >= 0 {
		return nil
	}
	d := &sandbox.Diagnostic{Code: strconv.Itoa(int(e.ErrCode)), Message: e.Error()}
	if m := dmPosition.FindStringSubmatch(d.Message); m != nil {
		d.Line, _ = strconv.Atoi(m[1] + m[3])
		d.Column, _ = strconv.Atoi(m[2] + m[4])
	}
	return d
}

func (b *programBox) Readback(ctx context.Context, o sandbox.Physical, sent string) (sandbox.Readback, error) {
	return readRoutine(ctx, b.conn, o, artifact.SHA256([]byte(afterRoutine(sent, o.Kind))))
}

func readRoutine(ctx context.Context, conn *sql.Conn, o sandbox.Physical, sourceHash string) (sandbox.Readback, error) {
	r := sandbox.Readback{Arguments: []sandbox.Argument{}, Dependencies: []sandbox.Dependency{}}
	if o.Kind != sandbox.Function && o.Kind != sandbox.Procedure && o.Kind != sandbox.Trigger {
		return r, artifact.ErrInvalid
	}
	kind := strings.ToUpper(o.Kind)
	var status string
	err := conn.QueryRowContext(ctx, "SELECT STATUS FROM USER_OBJECTS WHERE OBJECT_ID=? AND OBJECT_NAME=? AND OBJECT_TYPE=?", o.ID, o.Name, kind).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	r.Exists, r.Valid = true, status == "VALID"
	if o.Kind == sandbox.Trigger {
		r.Trigger, err = triggerDetails(ctx, conn, o.Name)
	} else {
		err = readRoutineArguments(ctx, conn, o, &r)
	}
	if err != nil {
		return r, err
	}
	deps, err := conn.QueryContext(ctx, "SELECT COALESCE(REFERENCED_OWNER,' '),REFERENCED_NAME FROM USER_DEPENDENCIES WHERE NAME=? AND TYPE=?", o.Name, kind)
	if err != nil {
		return r, err
	}
	defer deps.Close()
	for deps.Next() {
		var d sandbox.Dependency
		if err := deps.Scan(&d.Namespace, &d.Name); err != nil {
			return r, err
		}
		// DUAL is a public synonym of this system table.
		if d.Namespace == "SYS" && d.Name == "SYSDUAL2" || strings.TrimSpace(d.Namespace) == "" && d.Name == "DUAL" {
			continue
		}
		r.Dependencies = append(r.Dependencies, d)
	}
	if err := errors.Join(deps.Err(), deps.Close()); err != nil {
		return r, err
	}
	var stored string
	query := "SELECT TEXT FROM USER_SOURCE WHERE NAME=?"
	if o.Kind == sandbox.Trigger {
		query += " AND TYPE='TRIG'"
	}
	if err := conn.QueryRowContext(ctx, query, o.Name).Scan(&stored); err != nil {
		return r, err
	}
	r.SourceStored = afterRoutine(stored, kind) != "" && artifact.SHA256([]byte(afterRoutine(stored, kind))) == sourceHash
	return r, nil
}

func readRoutineArguments(ctx context.Context, conn *sql.Conn, o sandbox.Physical, r *sandbox.Readback) error {
	rows, err := conn.QueryContext(ctx, `SELECT COALESCE(ARGUMENT_NAME,' '),POSITION,DATA_TYPE,IN_OUT,COALESCE(DATA_LENGTH,0),COALESCE(DATA_SCALE,0)
		FROM USER_ARGUMENTS WHERE OBJECT_NAME=? ORDER BY POSITION`, o.Name)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a sandbox.Argument
		var kind string
		var position, length, scale int
		if err := rows.Scan(&a.Name, &position, &kind, &a.Mode, &length, &scale); err != nil {
			return err
		}
		a.Type, a.Mode = argumentType(kind, length, scale), strings.ToLower(a.Mode)
		if a.Mode == "in/out" {
			a.Mode = "inout"
		}
		// DM8 numbers procedures from zero. Functions reserve zero for
		// their return value.
		if position == 0 && o.Kind == sandbox.Function {
			if r.Returns != nil {
				return artifact.ErrInvalid
			}
			r.Returns = &sandbox.Argument{Type: a.Type, Mode: a.Mode}
			continue
		}
		if o.Kind == sandbox.Function {
			position--
		}
		if position != len(r.Arguments) {
			return artifact.ErrInvalid
		}
		r.Arguments = append(r.Arguments, a)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	return nil
}

// argumentType writes a catalog type like the plan does. The catalog gives a
// decimal's precision as its length. The length of a character type counts
// bytes here, whatever unit was declared.
func argumentType(kind string, length, scale int) string {
	switch kind {
	case "DECIMAL", "NUMERIC", "NUMBER", "DEC":
		return fmt.Sprintf("DECIMAL(%d,%d)", length, scale)
	case "CHAR", "VARCHAR", "BINARY", "VARBINARY":
		return fmt.Sprintf("%s(%d)", kind, length)
	case "TIME", "TIMESTAMP":
		return fmt.Sprintf("%s(%d)", kind, scale)
	case "DATETIME WITH TIME ZONE", "TIMESTAMP WITH TIME ZONE":
		return fmt.Sprintf("TIMESTAMP(%d) WITH TIME ZONE", scale)
	case "INTEGER":
		return "INT"
	}
	return kind
}

var routineHeader = regexp.MustCompile(`(?is)^\s*CREATE(?:\s+OR\s+REPLACE)?\s+(FUNCTION|PROCEDURE|TRIGGER)\s*(.*)$`)

// afterRoutine is the text from the name on. The server stores CREATE OR
// REPLACE whatever was sent, and trims the end.
func afterRoutine(s, kind string) string {
	m := routineHeader.FindStringSubmatch(withoutComments(s))
	if m == nil || !strings.EqualFold(m[1], kind) {
		return ""
	}
	return strings.TrimRight(m[2], " \t\r\n")
}

func withoutComments(s string) string {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(s, "--") {
			_, s, _ = strings.Cut(s, "\n")
		} else if strings.HasPrefix(s, "/*") {
			_, s, _ = strings.Cut(s, "*/")
		} else {
			break
		}
	}
	return s
}
