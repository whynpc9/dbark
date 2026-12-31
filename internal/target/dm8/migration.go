//go:build dm8

package dm8

import (
	"context"
	"database/sql"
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
	"github.com/whynpc9/dbark/internal/structure"
)

type migration struct {
	*sessions
	id    load.DestinationID
	owner load.Identity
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
		case structure.Index:
			privilege, refusal = "INDEX", load.ErrIndexPrivilege
		case "sequence":
			privilege, refusal = "SEQUENCE", load.ErrSequencePrivilege
		default:
			continue
		}
		var n int
		err := m.control.QueryRowContext(ctx, `SELECT COUNT(*) FROM SESSION_PRIVS WHERE PRIVILEGE IN (?,?)`, "CREATE "+privilege, "CREATE ANY "+privilege).Scan(&n)
		if err != nil || n == 0 {
			m.Close()
			return nil, errors.Join(refusal, err)
		}
	}
	return m, nil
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
	info, ok := debug.ReadBuildInfo()
	if !ok || !Driver.Linked(info) || dm.GetDriverVersion() != "8.1.4.200" ||
		env.Driver != Driver || env.OS != runtime.GOOS || env.Arch != runtime.GOARCH || env.Toolchain != runtime.Version() ||
		!report.Tested("tls_verify") || env.Settings["transport"] != "verified TLS gateway on loopback" {
		return nil, artifact.ErrInvalid
	}
	disabled := false
	for _, v := range info.Settings {
		if v.Key == "CGO_ENABLED" && v.Value == "0" {
			disabled = true
		}
	}
	if !disabled {
		return nil, artifact.ErrInvalid
	}
	db := e.pool()
	control, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	m := &migration{sessions: &sessions{db: db, endpoint: e, control: control}}
	if err := m.identify(ctx, env, guarded); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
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
	for _, id := range []int{2 * s.schema, 2*s.schema + 1} {
		if lock(ctx, m.control, id, 0) != nil {
			return load.ErrConflict
		}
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
        NAMESPACE_KEY VARCHAR(64) PRIMARY KEY, OWNER_RUN_ID VARCHAR(64) NOT NULL,
        PLAN_HASH VARCHAR(64) NOT NULL, CAPTURE_HASH VARCHAR(64) NOT NULL,
        TARGET_IDENTITY VARCHAR(64) NOT NULL, SOURCE_IDENTITY VARCHAR(64) NOT NULL,
        EPOCH_HASH VARCHAR(64) NOT NULL, PROFILE_ID VARCHAR(64) NOT NULL,
        MAPPING_VERSION VARCHAR(64) NOT NULL, ENCODING_VERSION VARCHAR(64) NOT NULL,
        WRITE_STRATEGY VARCHAR(32) NOT NULL, JOB_STATE VARCHAR(32) NOT NULL)`,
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

func (m *migration) Bootstrap(ctx context.Context, id load.Identity) error {
	if id.DestinationID != m.id || m.owner.RunID != "" {
		return artifact.ErrInvalid
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	if m.empty(ctx) != nil {
		return load.ErrConflict
	}
	m.owner = id
	for i, ddl := range controls {
		if err := m.Check(ctx); err != nil {
			return err
		}
		if _, err := m.control.ExecContext(ctx, ddl); err != nil {
			return errors.Join(load.ErrUnknown, err)
		}
		if i == 0 {
			err := exactlyOne(m.control.ExecContext(ctx, `INSERT INTO MIGRATION_JOBS
                (NAMESPACE_KEY,OWNER_RUN_ID,PLAN_HASH,CAPTURE_HASH,TARGET_IDENTITY,SOURCE_IDENTITY,EPOCH_HASH,
                 PROFILE_ID,MAPPING_VERSION,ENCODING_VERSION,WRITE_STRATEGY,JOB_STATE)
                 VALUES (?,?,?,?,?,?,?,?,?,?,?,'PREPARING')`, id.NamespaceKey, id.RunID, id.PlanHash, id.CaptureHash,
				id.TargetIdentity, id.SourceIdentity, id.EpochHash, id.ProfileID, id.Rules, id.Encoding, id.Strategy))
			if err != nil {
				return errors.Join(load.ErrUnknown, err)
			}
		}
	}
	if err := exactlyOne(m.control.ExecContext(ctx, `UPDATE MIGRATION_JOBS SET JOB_STATE='LOADING'
        WHERE NAMESPACE_KEY=? AND OWNER_RUN_ID=? AND JOB_STATE='PREPARING'`, id.NamespaceKey, id.RunID)); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}

func (m *migration) Create(ctx context.Context, entry plan.Entry, ddl string) (int64, error) {
	if err := m.Check(ctx); err != nil {
		return 0, err
	}
	run := m.owner.RunID
	if err := exactlyOne(m.control.ExecContext(ctx, `INSERT INTO DDL_STEPS
        (RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE) VALUES (?,?,?,'INTENT')`, run, entry.StableID, artifact.SHA256([]byte(ddl)))); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	if _, err := m.control.ExecContext(ctx, strings.TrimSuffix(ddl, ";\n")); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	steps, err := entry.StructureSteps()
	if err != nil {
		return 0, err
	}
	for _, s := range steps {
		if s.Deferred {
			continue
		}
		if err := m.Check(ctx); err != nil {
			return 0, err
		}
		if err := exactlyOne(m.control.ExecContext(ctx, `INSERT INTO DDL_STEPS
			(RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE) VALUES (?,?,?,'INTENT')`, run, s.ID, artifact.SHA256([]byte(s.SQL)))); err != nil {
			return 0, errors.Join(load.ErrUnknown, err)
		}
		if _, err := m.control.ExecContext(ctx, strings.TrimSuffix(s.SQL, ";\n")); err != nil {
			return 0, errors.Join(load.ErrUnknown, err)
		}
	}
	physical, err := m.confirmTable(ctx, withoutPendingKeys(entry, nil))
	if err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	tx, err := m.control.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	defer tx.Rollback()
	if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO TABLE_GENERATIONS
        (RUN_ID,TABLE_ID,GENERATION_NO,PHYSICAL_ID,SHAPE_HASH,LOAD_STATE) VALUES (?,?,1,?,?,'LOADING')`,
		run, entry.StableID, physical, entry.Fingerprint)); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	if err := exactlyOne(tx.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='EXPECTED',PHYSICAL_ID=?
        WHERE RUN_ID=? AND STEP_ID=? AND STEP_STATE='INTENT'`, physical, run, entry.StableID)); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	if entry.Counter != nil {
		if err := exactlyOne(tx.ExecContext(ctx, `INSERT INTO DDL_STEPS (RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE,PHYSICAL_ID)
			VALUES (?,?,?,'PENDING',?)`, run, entry.GeneratorStep(), m.generatorHash(entry, physical), physical)); err != nil {
			return 0, errors.Join(load.ErrUnknown, err)
		}
	}
	for _, s := range steps {
		hash := artifact.SHA256([]byte(s.SQL))
		if s.Deferred {
			err = exactlyOne(tx.ExecContext(ctx, `INSERT INTO DDL_STEPS
				(RUN_ID,STEP_ID,EXPECTED_HASH,STEP_STATE,PHYSICAL_ID) VALUES (?,?,?,'PENDING',?)`, run, s.ID, hash, physical))
		} else {
			err = exactlyOne(tx.ExecContext(ctx, `UPDATE DDL_STEPS SET STEP_STATE='EXPECTED',PHYSICAL_ID=?
				WHERE RUN_ID=? AND STEP_ID=? AND STEP_STATE='INTENT' AND EXPECTED_HASH=?`, physical, run, s.ID, hash))
		}
		if err != nil {
			return 0, errors.Join(load.ErrUnknown, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, errors.Join(load.ErrUnknown, err)
	}
	return physical, nil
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
