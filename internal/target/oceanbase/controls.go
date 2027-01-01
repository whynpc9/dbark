//go:build oceanbase

package oceanbase

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/target"
	"github.com/whynpc9/dbark/internal/target/obdriver"
)

const (
	jobs         = "migration_jobs"
	steps        = "ddl_steps"
	generations  = "table_generations"
	chunks       = "chunk_receipts"
	publications = "table_receipts"
	workers      = "dbk_worker_slots"
)

// The first column is the primary key. Tokens use VARBINARY to avoid
// MySQL's text padding and collation rules in ownership and claims.
type control struct{ name, fields string }

var controls = []control{
	{jobs, "namespace_key run_id identity_hash catalog_hash job_state"},
	{steps, "step_id run_id object_name ddl_hash step_state physical_id# shape_hash"},
	{generations, "table_id run_id physical_id# generation_no# table_hash"},
	{chunks, "chunk_id descriptor run_id table_id generation_no# physical_id# row_qty# data_digest completed# claim_pid# claim_xid# final_pid# final_xid#"},
	{publications, "table_id run_id generation_no# physical_id# table_hash chunk_qty# row_qty#"},
	{workers, "slot_id#"},
}

func (d control) body() string {
	var fields []string
	names := strings.Fields(d.fields)
	for _, name := range names {
		typ := "varbinary(64)"
		if strings.HasSuffix(name, "#") {
			name = strings.TrimSuffix(name, "#")
			typ = "bigint(20)"
		}
		fields = append(fields, quote(name)+" "+typ+" NOT NULL")
	}
	fields = append(fields, "PRIMARY KEY ("+quote(strings.TrimSuffix(names[0], "#"))+")")
	return strings.Join(fields, ",\n")
}

func (m *migration) ddl(ctx context.Context, stmt string, freeze func() error) error {
	if err := freeze(); err != nil {
		return err
	}
	if err := m.Check(ctx); err != nil {
		return err
	}
	if _, err := m.control.ExecContext(ctx, stmt); err != nil {
		return err
	}
	if err := obdriver.Warnings(ctx, m.control); err != nil {
		return err
	}
	return m.Check(ctx)
}

// Before the target can journal its own work, seal a local intent. Each
// CREATE publishes its run-specific marker in the very same DDL statement.
// Only the next unconfirmed step may already be present on restart.
type bootstrap struct {
	Identity  string   `json:"identity"`
	Intent    string   `json:"intent"`
	Confirmed []string `json:"confirmed"`
	Hash      string   `json:"hash,omitempty"`
}

func (b bootstrap) digest() string { b.Hash = ""; h, _ := artifact.Hash(b); return h }

func (m *migration) bootstrap(ctx context.Context, dir, identity string, freeze func() error) (schema, error) {
	s, err := m.catalog(ctx, m.control)
	if err != nil {
		return nil, err
	}
	var ddl []string
	for _, d := range controls {
		query := "CREATE TABLE " + m.table(d.name) + " (\n" + d.body() + "\n) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin"
		stmt, _ := plan.OceanBaseTableDDL(query, identity)
		ddl = append(ddl, stmt)
	}
	intent, _ := artifact.Hash(ddl)
	const journal = "bootstrap.json"
	b := bootstrap{}
	save := func() error {
		b.Hash = b.digest()
		return artifact.ReplaceJSON(filepath.Join(dir, journal), b)
	}
	raw, err := artifact.ReadPrivate(dir, journal, 1<<16)
	if errors.Is(err, os.ErrNotExist) && len(s) == 0 {
		b = bootstrap{Identity: identity, Intent: intent, Confirmed: []string{}}
		if err := save(); err != nil {
			return nil, err
		}
	} else if err != nil || artifact.Decode(raw, &b) != nil || b.Hash != b.digest() || b.Identity != identity || b.Intent != intent || len(b.Confirmed) > len(controls) {
		return nil, artifact.ErrInvalid
	}
	if n := len(b.Confirmed); n < len(controls) {
		for name := range s {
			found := false
			for _, d := range controls[:n+1] {
				found = found || d.name == name
			}
			if !found {
				return nil, load.ErrConflict
			}
		}
	}
	for i, d := range controls {
		actual, present := s[d.name]
		if i < len(b.Confirmed) {
			if !present || actual.base() != b.Confirmed[i] || len(actual.Foreign) != 0 {
				return nil, artifact.ErrInvalid
			}
			continue
		}
		if !present {
			if err := m.ddl(ctx, ddl[i], freeze); err != nil {
				return nil, err
			}
			afterControlDDL()
			s, err = m.catalog(ctx, m.control)
			if err != nil {
				return nil, err
			}
			actual = s[d.name]
		}
		_, suffix, _ := strings.Cut(ddl[i], " COMMENT = ")
		prefix := "CREATE TABLE " + quote(d.name) + " (\n" + strings.ReplaceAll(d.body(), ",\n", "\n") + "\n) "
		if actual.Kind != "TABLE" || len(actual.Foreign) != 0 || len(actual.Indexes) != 0 ||
			!strings.HasPrefix(actual.Definition, prefix) || !strings.HasSuffix(actual.Definition, " COMMENT = "+suffix) {
			return nil, load.ErrConflict
		}
		b.Confirmed = append(b.Confirmed, actual.base())
		if err := save(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func one(ctx context.Context, tx *sql.Tx, stmt string, args ...any) error {
	result, err := tx.ExecContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	if err := obdriver.Warnings(ctx, tx); err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return errors.Join(target.ErrIncomplete, err)
	}
	return nil
}

func (m *migration) accepts(id load.Identity) bool {
	return id.DestinationID == m.ID() && plan.IsOceanBase(id.Rules) && id.ProfileID == m.profileID && id.Strategy == "prepared_row"
}

func (m *migration) job(ctx context.Context, q reader, id load.Identity, hash string) (string, error) {
	if !m.accepts(id) || hash == "" {
		return "", artifact.ErrInvalid
	}
	want, _ := artifact.Hash(id)
	var namespace, run, owner, catalog, state string
	var count int
	err := q.QueryRowContext(ctx, strong+"namespace_key,run_id,identity_hash,catalog_hash,job_state,COUNT(*) OVER () FROM "+m.table(jobs)).
		Scan(&namespace, &run, &owner, &catalog, &state, &count)
	if err != nil || count != 1 || namespace != id.NamespaceKey || run != id.RunID || owner != want || catalog != hash {
		return "", errors.Join(artifact.ErrInvalid, err)
	}
	return state, nil
}

func (m *migration) change(ctx context.Context, tx *sql.Tx, b load.Binding, from, to string) error {
	if err := m.owns(ctx, tx); err != nil {
		return err
	}
	if from == to {
		return nil // resuming an interrupted VERIFYING state
	}
	return one(ctx, tx, "UPDATE "+m.table(jobs)+" SET job_state=? WHERE run_id=? AND identity_hash=? AND catalog_hash=? AND job_state=?", to, b.RunID, b.IdentityHash, b.ControlHash, from)
}

func (m *migration) commit(tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		return errors.Join(load.ErrUnknown, err)
	}
	return nil
}
