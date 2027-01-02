// Package twin runs tests on a source instance that the operator provides for
// them. It proves that this instance is not the production source, that it
// holds the same definitions, and that every case leaves it as it was.
package twin

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/source"
)

// RegistrationVersion covers twin/registration.json.
const RegistrationVersion = 1

const registrationFile = workspace.TwinDir + "/registration.json"

var (
	ErrNotRegistered = errors.New("no source twin is registered. Run prog twin init first")
	// ErrProduction stops everything before any function runs.
	ErrProduction = errors.New("the twin is the production source")
	ErrIdentity   = errors.New("the identity of the twin or the source could not be established")
	ErrReplica    = errors.New("the twin is read-only, a snapshot, mirrored or in an availability group. Restore a backup as a standalone database")
	ErrOther      = errors.New("the twin is not the registered one. Run prog twin init again")
	ErrDefinition = errors.New("the twin does not hold the inspected definition of this object, its routines, its tables or the database settings")
	ErrTooLarge   = errors.New("a fixture table of the twin holds too many rows. Use a twin with little data")
	ErrDirty      = errors.New("the twin changed during the test")
)

// Identity is what a login can read about its own database. The server name
// and the family survive a restore. The database GUID, the recovery fork and
// the creation date do not.
type Identity struct {
	ServerFingerprint string `json:"server_fingerprint"`
	Database          string `json:"database"`
	ProductVersion    string `json:"product_version"`
	DatabaseGUID      string `json:"database_guid"`
	FamilyGUID        string `json:"family_guid"`
	RecoveryFork      string `json:"recovery_fork_guid"`
	CreatedAt         string `json:"created_at"`
}

const identitySQL = `
SELECT CONVERT(nvarchar(128),SERVERPROPERTY('ServerName')),DB_NAME(),CONVERT(nvarchar(128),SERVERPROPERTY('ProductVersion')),
    LOWER(CONVERT(char(36),r.database_guid)),LOWER(CONVERT(char(36),r.family_guid)),LOWER(CONVERT(char(36),r.recovery_fork_guid)),
    CONVERT(varchar(33),d.create_date,126),
    CASE WHEN d.is_read_only=1 OR d.state<>0 OR d.source_database_id IS NOT NULL OR d.replica_id IS NOT NULL OR d.group_database_id IS NOT NULL
        OR m.mirroring_guid IS NOT NULL THEN 1 ELSE 0 END
FROM sys.databases d LEFT JOIN sys.database_recovery_status r ON r.database_id=d.database_id
LEFT JOIN sys.database_mirroring m ON m.database_id=d.database_id WHERE d.database_id=DB_ID()`

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func identify(ctx context.Context, q querier) (id Identity, replica bool, err error) {
	var server string
	var guid, family, fork, created sql.NullString
	var copied int
	err = q.QueryRowContext(ctx, identitySQL).Scan(&server, &id.Database, &id.ProductVersion, &guid, &family, &fork, &created, &copied)
	if err != nil {
		return id, false, err
	}
	id.DatabaseGUID, id.FamilyGUID, id.RecoveryFork, id.CreatedAt = guid.String, family.String, fork.String, created.String
	// A missing field could hide that both are the same database.
	if server == "" || id.Database == "" || id.DatabaseGUID == "" || id.FamilyGUID == "" || id.RecoveryFork == "" || id.CreatedAt == "" {
		return id, false, ErrIdentity
	}
	id.ServerFingerprint = artifact.SHA256([]byte(server))
	return id, copied != 0, nil
}

// production reports whether an identity could be the inspected source. The
// inventory knows the server and database name, and the registration also
// knows the GUID. A cloned disk or an attached copy matches too.
func (i Identity) production(src catalog.Source, guid string) bool {
	return i.ServerFingerprint == src.ServerFingerprint && i.Database == src.Database || guid != "" && i.DatabaseGUID == guid
}

// Registration is the outcome of `prog twin init`. Later commands hold no
// credential of the production source and compare the live twin with it.
type Registration struct {
	FormatVersion int       `json:"format_version"`
	RunID         string    `json:"run_id"`
	Source        Identity  `json:"production"`
	Twin          Identity  `json:"twin"`
	RegisteredAt  time.Time `json:"registered_at"`
	Hash          string    `json:"registration_hash"`
}

func (r Registration) sum() string { r.Hash = ""; h, _ := artifact.Hash(r); return h }

// Load checks the stored registration against the run and its inventory.
func Load(root *workspace.Root) (Registration, error) {
	var r Registration
	if st, err := root.FS().Lstat(workspace.TwinDir); errors.Is(err, os.ErrNotExist) {
		return r, ErrNotRegistered
	} else if err != nil || !st.IsDir() {
		return r, artifact.ErrInvalid
	}
	data, err := artifact.ReadPrivateAt(root.FS(), registrationFile, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return r, ErrNotRegistered
	}
	if err != nil || artifact.Decode(data, &r) != nil || r.FormatVersion != RegistrationVersion || r.Hash != r.sum() || r.RunID != root.RunID ||
		r.Twin.production(root.Inventory.Source, r.Source.DatabaseGUID) {
		return r, artifact.ErrInvalid
	}
	return r, nil
}

// Register compares both live databases and stores the twin's identity. It
// runs no function and writes nothing to either of them.
func Register(ctx context.Context, root *workspace.Root, production config.Source, twin config.Twin) (Registration, error) {
	r := Registration{FormatVersion: RegistrationVersion, RunID: root.RunID}
	src, err := open(ctx, production.Credential, production.CAFile)
	if err != nil {
		return r, err
	}
	defer src.Close()
	dst, err := open(ctx, twin.Credential, twin.CAFile)
	if err != nil {
		return r, err
	}
	defer dst.Close()
	holder, err := src.Conn(ctx)
	if err != nil {
		return r, err
	}
	defer holder.Close()
	if r.Source, _, err = identify(ctx, holder); err != nil {
		return r, err
	}
	known := root.Inventory.Source
	if r.Source.ServerFingerprint != known.ServerFingerprint || r.Source.Database != known.Database {
		return r, artifact.ErrInvalid // the configured source is not the inspected one
	}
	var replica bool
	if r.Twin, replica, err = identify(ctx, dst); err != nil {
		return r, err
	}
	if r.Twin.production(known, r.Source.DatabaseGUID) {
		return r, ErrProduction
	}
	if replica {
		return r, ErrReplica
	}
	if err := separate(ctx, holder, src, dst); err != nil {
		return r, err
	}
	r.RegisteredAt = time.Now().UTC().Truncate(time.Second)
	r.Hash = r.sum()
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return r, err
	}
	return r, workspace.ReplaceFile(root.FS(), registrationFile, append(data, '\n'))
}

// separate does not rely on names. A lock on the source is invisible from
// another database. The same question on the source itself must see it, or
// the answer of the twin would mean nothing.
func separate(ctx context.Context, holder *sql.Conn, src, dst *sql.DB) error {
	name := "dbark_twin_" + rand.Text()
	var got int
	if err := holder.QueryRowContext(ctx, `DECLARE @r int; EXEC @r=sp_getapplock @Resource=@p1,@LockMode='Exclusive',@LockOwner='Session',@LockTimeout=0; SELECT @r`, name).Scan(&got); err != nil {
		return err
	}
	if got < 0 {
		return ErrIdentity
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = holder.ExecContext(ctx, `EXEC sp_releaseapplock @Resource=@p1,@LockOwner='Session'`, name)
	}()
	free := func(db *sql.DB) (n int, err error) {
		err = db.QueryRowContext(ctx, `SELECT APPLOCK_TEST('public',@p1,'Exclusive','Session')`, name).Scan(&n)
		return n, err
	}
	seen, err := free(src)
	if err != nil {
		return err
	}
	other, err := free(dst)
	if err != nil {
		return err
	}
	if other == 0 {
		return ErrProduction
	}
	if seen != 0 || other != 1 {
		return ErrIdentity
	}
	return nil
}

func open(ctx context.Context, c config.Credential, caFile string) (*sql.DB, error) {
	dsn, err := c.Resolve()
	if err != nil {
		return nil, err
	}
	db, err := source.Open(source.SQLServer, dsn, caFile)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
