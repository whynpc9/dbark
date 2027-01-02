//go:build dm8

package dm8

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"

	"gitee.com/chunanyong/dm"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/structure"
)

type migration struct {
	*sessions
	programProfile string

	id            load.DestinationID
	owner         load.Identity
	legacySteps   bool
	binding       load.Binding
	programs      *deploy.Proof
	prerequisites []initialStep
	installing    bool
}

// OpenDestination accepts only the verified gateway route. The destructive
// probe's direct connection and setup/cleanup paths are unavailable here.
func OpenDestination(ctx context.Context, c config.Target, report profile.Report, p plan.Plan) (load.Destination, error) {
	m, err := openGuarded(ctx, c, report)
	if err != nil {
		return nil, err
	}
	if m.empty(ctx) != nil {
		m.Close()
		return nil, load.ErrConflict
	}
	if p.Prerequisites != nil {
		if err := m.prerequisiteAccess(ctx, p); err != nil {
			m.Close()
			return nil, err
		}
		if err := m.requireCreation(ctx, "PROCEDURE", deploy.ErrPrivilege); err != nil {
			m.Close()
			return nil, err
		}
	}
	// Probe and migration users can have different privileges. Check all
	// required object classes before even creating the control tables.
	checked := map[string]bool{}
	for _, o := range p.Objects {
		if o.Decision != plan.Auto || checked[o.Kind] {
			continue
		}
		checked[o.Kind] = true
		var privilege string
		var refusal error
		switch o.Kind {
		case "view":
			privilege, refusal = "VIEW", load.ErrViewPrivilege
		case structure.Index:
			privilege, refusal = "INDEX", load.ErrIndexPrivilege
		case "sequence":
			privilege, refusal = "SEQUENCE", load.ErrSequencePrivilege
		default:
			continue
		}
		if err := m.requireCreation(ctx, privilege, refusal); err != nil {
			m.Close()
			return nil, err
		}
	}
	return m, nil
}

func (m *migration) requireCreation(ctx context.Context, kind string, refusal error) error {
	var n int
	err := m.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM SESSION_PRIVS WHERE PRIVILEGE IN (?,?)`, "CREATE "+kind, "CREATE ANY "+kind).Scan(&n)
	if err != nil || n == 0 {
		return errors.Join(refusal, err)
	}
	return nil
}

func openGuarded(ctx context.Context, c config.Target, report profile.Report) (*migration, error) {
	return openMigration(ctx, c, report, true)
}

func openMigration(ctx context.Context, c config.Target, report profile.Report, guarded bool) (*migration, error) {
	dsn, err := c.Resolve()
	if err != nil {
		return nil, err
	}
	e, err := parseEndpoint(dsn, c.CAFile)
	if err != nil || e.gateway == nil || e.user != c.Namespace || strings.ContainsAny(e.user, ":@?/\\%\x00\r\n") {
		return nil, artifact.ErrInvalid
	}
	if plan.ReservedDM8Namespace(e.user) {
		return nil, load.ErrConflict
	}
	env := report.Profile.Environment
	if err := runtimeMatches(report); err != nil {
		return nil, err
	}
	db := e.pool()
	control, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	m := &migration{sessions: &sessions{db: db, endpoint: e, control: control}}
	if len(report.ProgramRestrictions()) == 0 {
		m.programProfile = report.Profile.ID
	}
	if err := m.identify(ctx, env, guarded); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

// runtimeMatches requires the driver, toolchain and transport of the profile.
func runtimeMatches(report profile.Report) error {
	env := report.Profile.Environment
	info, ok := debug.ReadBuildInfo()
	if !ok || !Driver.Linked(info) || dm.GetDriverVersion() != "8.1.4.200" ||
		env.Driver != Driver || env.OS != runtime.GOOS || env.Arch != runtime.GOARCH || env.Toolchain != runtime.Version() ||
		!report.Tested("tls_verify") || !report.Tested("strong_read_route") ||
		!report.Tested("namespace_guard") || !report.Tested("controller_mutex") ||
		env.Settings["transport"] != "verified TLS gateway on loopback" {
		return artifact.ErrInvalid
	}
	disabled := false
	for _, v := range info.Settings {
		if v.Key == "CGO_ENABLED" && v.Value == "0" {
			disabled = true
		}
	}
	if !disabled {
		return artifact.ErrInvalid
	}
	return nil
}

func (m *migration) identify(ctx context.Context, env profile.Environment, guarded bool) error {
	s, err := inspect(ctx, m.control, m.endpoint.user)
	if err != nil {
		return err
	}
	var live profile.Report
	s.record(&live)
	if live.Profile.Environment.ProductVersion != env.ProductVersion || live.Profile.Environment.Mode != env.Mode ||
		s.database == "" {
		return artifact.ErrInvalid
	}
	for k, v := range live.Profile.Environment.Settings {
		// Basic v1 profiles predate temporal mappings.
		if (k == "ifun_datetime_mode" || k == "time_mode") && env.Settings[k] == "" {
			continue
		}
		if env.Settings[k] != v {
			return artifact.ErrInvalid
		}
	}
	m.base = s
	m.id.Namespace = m.endpoint.user
	m.id.TargetIdentity, err = artifact.Hash([]string{"dm8", s.database, fmt.Sprint(s.permanent), fmt.Sprint(s.magic)})
	if err != nil {
		return err
	}
	m.id.NamespaceKey, err = artifact.Hash([]string{m.id.TargetIdentity, m.id.Namespace, fmt.Sprint(s.schema)})
	if err != nil || !guarded {
		return err
	}
	// Session locks survive implicit commits by DDL. Never release them
	// between checking for conflicts and creating the ownership row.
	if lock(ctx, m.control, 2*s.schema, 0) != nil {
		return load.ErrConflict
	}
	if requestLock(ctx, m.control, 2*s.schema+1, 4, 0) != nil {
		return load.ErrGuard
	}
	m.guarded = true
	return m.Check(ctx)
}

func (m *migration) ID() load.DestinationID { return m.id }

// Reserve the controller connection for guard checks and state changes.
func (m *migration) MaxWorkers() int { return m.db.Stats().MaxOpenConnections - 1 }

func (m *migration) Close() error {
	// No idle connections are retained. Closing the pinned session releases
	// both locks even when an earlier DDL step failed.
	return errors.Join(m.control.Close(), m.db.Close())
}

func (m *migration) Check(ctx context.Context) error {
	if !m.guarded {
		return load.ErrGuard
	}
	return m.checkGuard(ctx)
}

// All five control tables share the session's verified, empty schema.
var controls = []string{
	`CREATE TABLE MIGRATION_JOBS (
        NAMESPACE_KEY VARCHAR(64) NOT NULL, OWNER_RUN_ID VARCHAR(64) NOT NULL,
        PLAN_HASH VARCHAR(64) NOT NULL, CAPTURE_HASH VARCHAR(64) NOT NULL,
        TARGET_IDENTITY VARCHAR(64) NOT NULL, SOURCE_IDENTITY VARCHAR(64) NOT NULL,
        EPOCH_HASH VARCHAR(64) NOT NULL, PROFILE_ID VARCHAR(64) NOT NULL,
        MAPPING_VERSION VARCHAR(64) NOT NULL, ENCODING_VERSION VARCHAR(64) NOT NULL,
        WRITE_STRATEGY VARCHAR(32) NOT NULL, JOB_STATE VARCHAR(32) NOT NULL, PRIMARY KEY (NAMESPACE_KEY))`,
	`CREATE TABLE DDL_STEPS (
        RUN_ID VARCHAR(64) NOT NULL, STEP_ID VARCHAR(64) NOT NULL,
        EXPECTED_HASH VARCHAR(64) NOT NULL, STEP_STATE VARCHAR(16) NOT NULL,
        PHYSICAL_ID BIGINT, PRIMARY KEY (RUN_ID,STEP_ID))`,
	`CREATE TABLE TABLE_GENERATIONS (
        RUN_ID VARCHAR(64) NOT NULL, TABLE_ID VARCHAR(64) NOT NULL, GENERATION_NO INT NOT NULL,
        PHYSICAL_ID BIGINT NOT NULL, SHAPE_HASH VARCHAR(64) NOT NULL, LOAD_STATE VARCHAR(16) NOT NULL,
        PRIMARY KEY (RUN_ID,TABLE_ID,GENERATION_NO))`,
	`CREATE TABLE CHUNK_RECEIPTS (
        RUN_ID VARCHAR(64) NOT NULL, TABLE_ID VARCHAR(64) NOT NULL, GENERATION_NO INT NOT NULL,
        CHUNK_ID VARCHAR(64) NOT NULL, PHYSICAL_ID BIGINT NOT NULL, PLAN_HASH VARCHAR(64) NOT NULL,
        CAPTURE_HASH VARCHAR(64) NOT NULL, DESCRIPTOR_HASH VARCHAR(64) NOT NULL,
        COMPLETED INT DEFAULT 0 NOT NULL, ROW_QTY BIGINT, DATA_DIGEST VARCHAR(64),
        CLAIM_SID BIGINT NOT NULL, CLAIM_XID BIGINT NOT NULL, FINAL_SID BIGINT, FINAL_XID BIGINT,
        PRIMARY KEY (RUN_ID,TABLE_ID,GENERATION_NO,CHUNK_ID))`,
	`CREATE TABLE TABLE_RECEIPTS (
        RUN_ID VARCHAR(64) NOT NULL, TABLE_ID VARCHAR(64) NOT NULL, GENERATION_NO INT NOT NULL,
        PHYSICAL_ID BIGINT NOT NULL, CHUNK_QTY INT NOT NULL, ROW_QTY BIGINT NOT NULL,
        MANIFEST_HASH VARCHAR(64) NOT NULL, PRIMARY KEY (RUN_ID,TABLE_ID,GENERATION_NO))`,
}

func (m *migration) confirmTable(ctx context.Context, o plan.Entry) (int64, error) {
	shape, err := m.inspectTable(ctx, o)
	if err != nil {
		return 0, err
	}
	if !shape.Matches || !shape.Constraints || shape.PhysicalID <= 0 {
		return 0, errSession
	}
	return shape.PhysicalID, nil
}
