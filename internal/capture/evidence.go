package capture

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/source"
)

// Audit is an assertion from a separately operated monitor. Its path is
// supplied locally, never selected by a manifest. Seal its exact contents
// so replacing an expired grant cannot silently extend an old epoch.
type Audit struct {
	FormatVersion int       `json:"format_version"`
	ID            string    `json:"audit_id"`
	Epoch         string    `json:"epoch"`
	DatabaseGUID  string    `json:"database_guid"`
	Since         time.Time `json:"continuous_since"`
	ValidUntil    time.Time `json:"valid_until"`
	State         string    `json:"state"`
}

func SupportedEvidence(level string) bool {
	return level == "frozen_writes" || level == "immutable_source"
}

func (a *Audit) covers(f Freeze, at time.Time) bool {
	if f.FormatVersion == 1 {
		return a == nil && f.Level == "frozen_writes" && f.AuditID == ""
	}
	if f.FormatVersion != 2 || a == nil || a.FormatVersion != 1 || a.ID != f.AuditID || a.Epoch != f.Description ||
		a.State != "unchanged" || a.Since.IsZero() || a.Since.After(f.FrozenAt) || !at.Before(a.ValidUntil) {
		return false
	}
	id := a.DatabaseGUID
	return len(id) == 36 && id[8] == '-' && id[13] == '-' && id[18] == '-' && id[23] == '-' &&
		id != "00000000-0000-0000-0000-000000000000" && isHex(strings.ReplaceAll(id, "-", ""), 32)
}

func readAudit(path string, f Freeze) (*Audit, error) {
	var a *Audit
	if path != "" {
		data, err := artifact.ReadFile(path, 64<<10)
		if err != nil || artifact.Decode(data, &a) != nil || a == nil {
			return nil, ErrFreeze
		}
	}
	if !a.covers(f, time.Now()) {
		return nil, ErrFreeze
	}
	return a, nil
}

func (r *Reader) checkAudit() error {
	a, err := readAudit(r.auditPath, r.Epoch.Evidence)
	if err != nil {
		return err
	}
	if a == nil && r.Epoch.Audit == nil {
		return nil
	}
	actual, err := artifact.Hash(a)
	expected, e := artifact.Hash(r.Epoch.Audit)
	if err != nil || e != nil || actual != expected {
		return ErrFreeze
	}
	return nil
}

// Check each pinned source session before trusting it. A read
// preference in a connection string is not evidence of a fixed copy.
func (r *Reader) identify(ctx context.Context, c *sql.Conn) (string, error) {
	if r.Plan.Source.Kind == source.Postgres {
		actual, _, identified, err := catalog.PostgresIdentity(ctx, c)
		if err != nil {
			return "", err
		}
		want := r.Plan.Source
		if !identified || actual.Database != want.Database || actual.ServerFingerprint != want.ServerFingerprint || actual.ProductVersion != want.ProductVersion || r.Epoch.Audit != nil {
			return "", artifact.ErrInvalid
		}
		return artifact.Hash(actual)
	}
	if _, err := c.ExecContext(ctx, `SET IMPLICIT_TRANSACTIONS OFF; SET ANSI_NULLS ON; SET ANSI_WARNINGS ON;
SET QUOTED_IDENTIFIER ON; SET XACT_ABORT ON; SET TRANSACTION ISOLATION LEVEL READ COMMITTED;`); err != nil {
		return "", err
	}
	var ok int
	err := c.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys.dm_exec_sessions
WHERE session_id=@@SPID AND transaction_isolation_level=2 AND @@TRANCOUNT=0
AND @@OPTIONS & 2=0 AND @@OPTIONS & 16384=16384
AND SESSIONPROPERTY('ANSI_NULLS')=1 AND SESSIONPROPERTY('ANSI_WARNINGS')=1
AND SESSIONPROPERTY('QUOTED_IDENTIFIER')=1`).Scan(&ok)
	if err != nil {
		return "", err
	}
	if ok != 1 {
		return "", artifact.ErrInvalid
	}
	id, err := identity(ctx, c, r.Plan)
	if err != nil || r.Epoch.Audit == nil {
		return id, err
	}
	var guid string
	var fixed bool
	err = c.QueryRowContext(ctx, `SELECT LOWER(CONVERT(varchar(36),r.database_guid)),
CONVERT(bit,CASE WHEN d.is_read_only=1 AND d.is_in_standby=0 AND d.replica_id IS NULL
AND d.source_database_id IS NULL AND d.state=0 THEN 1 ELSE 0 END)
FROM sys.databases d JOIN sys.database_recovery_status r ON r.database_id=d.database_id
WHERE d.database_id=DB_ID()`).Scan(&guid, &fixed)
	if errors.Is(err, sql.ErrNoRows) || err == nil && guid != r.Epoch.Audit.DatabaseGUID {
		return "", artifact.ErrInvalid
	}
	if err != nil {
		return "", err
	}
	if r.Epoch.Evidence.Level == "immutable_source" && !fixed {
		return "", ErrFreeze
	}
	return artifact.Hash([]string{id, guid})
}

// CheckSource is also required for a spooled table in a live run. Its
// data blocks do not otherwise touch a source connection.
func (r *Reader) CheckSource(ctx context.Context) error {
	if r.offline() {
		return ctx.Err()
	}
	c, err := r.pin(ctx)
	if err != nil {
		return err
	}
	return r.sourceError(ctx, c.Close())
}
