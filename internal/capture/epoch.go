package capture

import (
	"context"
	"database/sql"
	"errors"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/failure"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

// Reader verifies the operator's freeze assertion and the database identity
// on every new read. It never changes a source setting or claims a snapshot.
type Reader struct {
	db         *sql.DB
	continuity *continuity
	archive    *archiveReader
	path       string
	auditPath  string
	SpoolDir   string
	Plan       plan.Plan
	Epoch      Epoch
	Limits     config.Limits
	Profile    profile.Report
	Resources  Resources
}

func evidenceAt(path string, p plan.Plan, at time.Time) (Freeze, string, error) {
	var f Freeze
	b, err := artifact.ReadFile(path, 64<<10)
	if err != nil || artifact.Decode(b, &f) != nil {
		return f, "", ErrFreeze
	}
	sum, err := checkEvidence(f, p, at)
	return f, sum, err
}

func checkEvidence(f Freeze, p plan.Plan, now time.Time) (string, error) {
	if p.PostgresSource() && f.FormatVersion != 1 || !SupportedEvidence(f.Level) || p.Policy.Consistency != f.Level ||
		(f.FormatVersion != 1 && f.FormatVersion != 2) ||
		f.FormatVersion == 1 && (f.Level != "frozen_writes" || f.AuditID != "") ||
		f.FormatVersion == 2 && (strings.TrimSpace(f.AuditID) == "" || f.ValidUntil == nil) ||
		!f.WritesStopped || !f.Drained || !f.SchemaFrozen || strings.TrimSpace(f.Description) == "" ||
		f.FrozenAt.IsZero() || f.FrozenAt.After(now) || f.ValidUntil != nil && !now.Before(*f.ValidUntil) {
		return "", ErrFreeze
	}
	if f.Database != p.Source.Database || f.ServerFingerprint != p.Source.ServerFingerprint {
		return "", artifact.ErrInvalid
	}
	return artifact.Hash(f)
}

func (r *Reader) CheckFreeze() error {
	if r.offline() {
		return r.checkMemory()
	}
	if r.continuity != nil && r.continuity.lost.Load() {
		return failure.ErrContinuity
	}
	_, hash, err := evidenceAt(r.path, r.Plan, time.Now())
	if err != nil {
		return r.invalidate(err)
	}
	if hash != r.Epoch.EvidenceHash {
		return r.invalidate(artifact.ErrInvalid)
	}
	if err := r.checkAudit(); err != nil {
		return r.invalidate(err)
	}
	return r.checkMemory()
}

// Include the database broker GUID to distinguish recreated databases on
// the same server. A copied identity is still subject to the DBA freeze.
func identity(ctx context.Context, conn *sql.Conn, p plan.Plan) (string, error) {
	var server, db, guid, version string
	err := conn.QueryRowContext(ctx, `SELECT CONVERT(nvarchar(128),SERVERPROPERTY('ServerName')),DB_NAME(),
        CONVERT(nvarchar(36),service_broker_guid),CONVERT(nvarchar(128),SERVERPROPERTY('ProductVersion'))
        FROM sys.databases WHERE database_id=DB_ID()`).Scan(&server, &db, &guid, &version)
	if err != nil {
		return "", err
	}
	if artifact.SHA256([]byte(server)) != p.Source.ServerFingerprint || db != p.Source.Database || guid == "" || version != p.Source.ProductVersion {
		return "", artifact.ErrInvalid
	}
	return artifact.Hash([]string{"sqlserver", server, db, guid, version})
}

// Open repeats discovery and planning against live metadata. An edited plan
// with a newly computed self hash cannot supply SQL or relax the policy.
func Open(ctx context.Context, c config.Config, p plan.Plan, path string) (*Reader, error) {
	return openLive(ctx, c, p, path, "", nil)
}

// OpenRun checks the existing run's approved evidence before contacting the
// source. A rejected startup must survive a later restoration of the files.
// Call only after checking the binding and authenticating the capture.
func OpenRun(ctx context.Context, c config.Config, p plan.Plan, path, dir string, approved Epoch) (*Reader, error) {
	return openLive(ctx, c, p, path, dir, &approved)
}

func openLive(ctx context.Context, c config.Config, p plan.Plan, path, dir string, approved *Epoch) (*Reader, error) {
	if !p.Executable || p.Unlock(c.Security.EncryptionKeyEnv) != nil || !plan.Supports(p.Source.Kind, p.Target.Kind) ||
		c.Source.Kind != p.Source.Kind || c.Target.Kind != p.Target.Kind {
		return nil, artifact.ErrInvalid
	}
	r := &Reader{path: path, auditPath: c.Source.AuditFile, Plan: p, SpoolDir: c.Security.SpoolDir, Limits: c.Limits}
	if approved != nil {
		if sum, err := artifact.Hash(approved.Evidence); err != nil || sum != approved.EvidenceHash {
			return nil, artifact.ErrInvalid
		}
		r.Epoch = *approved
		if err := r.TrackSource(dir); err != nil {
			return nil, err
		}
	} else {
		f, sum, err := evidenceAt(path, p, time.Now())
		if err != nil {
			return nil, err
		}
		audit, err := readAudit(c.Source.AuditFile, f)
		if err != nil {
			return nil, err
		}
		r.Epoch = Epoch{Evidence: f, EvidenceHash: sum, Audit: audit}
	}
	if !r.Epoch.Evidence.coversGenerators(p.Generators()) {
		return nil, ErrGenerators
	}
	report, err := profile.Read(c.Target.ProfileFile)
	if err != nil || report.Profile.ID != p.Target.ProfileID {
		return nil, artifact.ErrInvalid
	}
	if p.Chunking.MaxBytes > 0 && p.Chunking.MaxBytes != c.Limits.ChunkMaxBytes {
		return nil, ErrChunkLimit
	}
	r.Profile = report
	if err := r.admit(); err != nil {
		return nil, err
	}
	driver, _ := source.Driver(p.Source.Kind)
	if build, ok := debug.ReadBuildInfo(); !ok || !driver.Linked(build) ||
		approved != nil && approved.DriverSHA256 != driver.SHA256 {
		return nil, artifact.ErrInvalid
	}
	dsn, err := c.Source.Resolve()
	if err != nil {
		return nil, err
	}
	db, err := source.Open(p.Source.Kind, dsn, c.Source.CAFile)
	if err != nil {
		return nil, err
	}
	// A heap keeps its cursor pinned across file or transaction boundaries.
	// Reserve a second session for identity checks even with one worker.
	connections := r.Limits.Workers
	for _, entry := range p.Tables() {
		if entry.Direct != nil || entry.Spool {
			connections = max(connections, 2)
			break
		}
	}
	db.SetMaxOpenConns(connections)
	r.db, r.Epoch.DriverSHA256 = db, driver.SHA256
	err = r.initialize(ctx, c)
	if err == nil && approved != nil {
		if err = r.CheckEpoch(*approved); err != nil {
			err = r.invalidate(err)
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return r, nil
}

// Startup and subsequent reads must record the same transport failures,
// including disconnects before the driver returns a usable session.
func (r *Reader) connect(ctx context.Context) (*sql.Conn, string, error) {
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return nil, "", r.sourceError(ctx, err)
	}
	id, err := r.identify(ctx, conn)
	if err != nil {
		conn.Close()
		return nil, "", r.sourceError(ctx, err)
	}
	return conn, id, nil
}

func (r *Reader) initialize(ctx context.Context, c config.Config) error {
	if !r.Plan.MatchesSourceScope(c.Source) {
		return artifact.ErrInvalid
	}
	conn, id, err := r.connect(ctx)
	if err != nil {
		return err
	}
	conn.Close()
	if r.Epoch.SourceIdentity != "" && r.Epoch.SourceIdentity != id {
		return r.invalidate(artifact.ErrInvalid)
	}
	r.Epoch.SourceIdentity = id
	discoveryCheckpoint()
	var inv catalog.Inventory
	if r.Plan.FormatVersion < plan.ScopeVersion {
		inv, err = catalog.InspectLegacySQLServer(ctx, r.db, c.Source.Schemas)
	} else if r.Plan.FormatVersion == plan.ScopeVersion {
		inv, err = catalog.InspectScopeSQLServer(ctx, r.db, c.Source.Schemas, c.Source.ExpectedObjects)
	} else if r.Plan.FormatVersion == plan.StructureVersion {
		inv, err = catalog.InspectStructureSQLServer(ctx, r.db, c.Source.Schemas, c.Source.ExpectedObjects)
	} else if r.Plan.FormatVersion < plan.ViewVersion {
		inv, err = catalog.InspectGeneratorSQLServer(ctx, r.db, c.Source.Schemas, c.Source.ExpectedObjects)
	} else if r.Plan.FormatVersion == plan.PrereqVersion {
		inv, err = catalog.InspectPrereqSQLServer(ctx, r.db, c.Source.Schemas, c.Source.ExpectedObjects)
	} else if r.Plan.Rules == plan.KingbaseTypesRules {
		inv, err = catalog.InspectTypedPostgres(ctx, r.db, c.Source.Schemas, c.Source.ExpectedObjects)
	} else if r.Plan.Rules == plan.KingbaseRules {
		inv, err = catalog.InspectBasicPostgres(ctx, r.db, c.Source.Schemas, c.Source.ExpectedObjects)
	} else {
		inv, err = catalog.Inspect(ctx, r.db, c.Source.Kind, c.Source.Schemas, c.Source.ExpectedObjects)
	}
	if err != nil {
		return r.sourceError(ctx, err)
	}
	// With the approved discovery inputs, the live inventory is evidence
	// about the source. Rebuilding also checks local policy and settings,
	// whose rejection alone must not invalidate an interrupted export or run.
	inv, err = matchLiveInventory(r.Plan, inv)
	if err != nil {
		return r.invalidate(err)
	}
	rebuilt, err := r.Plan.Rebuild(inv, c, r.Profile)
	if err != nil || !rebuilt.Executable || rebuilt.PlanHash != r.Plan.PlanHash {
		return artifact.ErrInvalid
	}
	r.Epoch.Positions, err = r.positions(ctx)
	if err != nil {
		return err
	}
	return r.CheckFreeze()
}

// matchLiveInventory consumes a fresh inspection. Early v10 plans recorded
// ambiguous calls as anonymous expression edges. Such plans could run only
// with the affected views explicitly excluded. Reproduce that representation
// for those views and require the full original hash before rebuilding.
func matchLiveInventory(p plan.Plan, live catalog.Inventory) (catalog.Inventory, error) {
	if live.InventoryHash == p.InventoryHash {
		return live, nil
	}
	if p.PostgresSource() || p.DeferredTriggers != nil || live.FormatVersion != catalog.ViewVersion || !live.Complete ||
		p.FormatVersion != plan.ViewVersion && p.FormatVersion != plan.CrossVersion && p.FormatVersion != plan.OceanBaseVersion {
		return catalog.Inventory{}, artifact.ErrInvalid
	}
	// Only a pre-deferral, explicitly excluded SQL trigger could have
	// recorded INSERTED/DELETED as a plain anonymous expression. A new
	// deferral must never consume this weaker representation.
	legacy := make(map[string]bool)
	for _, o := range p.Objects {
		if o.Kind != "sql_trigger" || o.Decision != plan.Excluded || o.Exclusion == nil || !o.Exclusion.Approved ||
			!slices.Contains(o.Dependencies, catalog.Dependency{Kind: "expression"}) ||
			slices.Contains(o.Dependencies, catalog.Dependency{Kind: catalog.TriggerTransition}) {
			continue
		}
		if len(legacy) == 0 {
			// Verify the complete original scope, exclusion hashes and
			// blocked-parent rules before any legacy trigger projection.
			if _, err := p.Embedded(p.PlanHash); err != nil {
				return catalog.Inventory{}, artifact.ErrInvalid
			}
		}
		legacy[o.StableID] = true
	}
	// Resealing normalizes and deduplicates edges in place. Never write
	// the legacy representation back into the current catalog evidence.
	live.Objects = slices.Clone(live.Objects)
	changed := false
	for n := range live.Objects {
		o := &live.Objects[n]
		if !legacy[o.StableID] || o.Kind != "sql_trigger" {
			continue
		}
		o.Dependencies = slices.Clone(o.Dependencies)
		for i, d := range o.Dependencies {
			if d == (catalog.Dependency{Kind: catalog.TriggerTransition}) {
				o.Dependencies[i].Kind = "expression"
				changed = true
			}
		}
	}
	if changed {
		if inv, err := catalog.Seal(live.Snapshot); err == nil && inv.InventoryHash == p.InventoryHash {
			return inv, nil
		}
	}
	// SQL Server -> KingbaseES v13 and OceanBase v14 also inspected
	// SQL Server catalog v5. Only the local trigger rows were new there.
	// Never erase a view binding on those routes.
	if p.FormatVersion != plan.ViewVersion {
		return catalog.Inventory{}, artifact.ErrInvalid
	}
	clear(legacy)
	for _, o := range p.Objects {
		if o.Kind != "view" {
			continue
		}
		for _, d := range o.Dependencies {
			if d.Kind == catalog.AmbiguousFunction {
				return catalog.Inventory{}, artifact.ErrInvalid
			}
			if d.Kind == "expression" && d.ObjectID == "" && o.Decision == plan.Excluded && o.Exclusion != nil && o.Exclusion.Approved {
				legacy[o.StableID] = true
			}
		}
	}
	changed = false
	for n := range live.Objects {
		o := &live.Objects[n]
		if !legacy[o.StableID] {
			continue
		}
		o.Dependencies = slices.Clone(o.Dependencies)
		for i, d := range o.Dependencies {
			if d.Kind == catalog.AmbiguousFunction {
				d.Kind, d.ObjectID = "expression", ""
				o.Dependencies[i] = d
				changed = true
			}
		}
	}
	if changed {
		// Seal also collapses duplicates from separate calls in the same view.
		if inv, err := catalog.Seal(live.Snapshot); err == nil && inv.InventoryHash == p.InventoryHash {
			return inv, nil
		}
	}
	return catalog.Inventory{}, artifact.ErrInvalid
}

func (r *Reader) Close() error {
	var err error
	if r.db != nil {
		err = r.db.Close()
	}
	if r.archive != nil {
		err = errors.Join(err, r.archive.store.Close())
	}
	return err
}

func (r *Reader) CheckEpoch(want Epoch) error {
	a, err := artifact.Hash(want)
	if err != nil {
		return err
	}
	b, err := artifact.Hash(r.Epoch)
	if err != nil || a != b {
		return artifact.ErrInvalid
	}
	return r.CheckFreeze()
}

func (r *Reader) pin(ctx context.Context) (*sql.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := r.CheckFreeze(); err != nil {
		return nil, err
	}
	c, id, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	if id != r.Epoch.SourceIdentity {
		c.Close()
		return nil, r.invalidate(artifact.ErrInvalid)
	}
	// Connection acquisition and session initialization can outlive
	// the evidence checked at entry, especially while reconnecting.
	if err := r.CheckFreeze(); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
