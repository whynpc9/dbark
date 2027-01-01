//go:build oceanbase

package oceanbase

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
)

type step struct {
	id, name, sql, token string
	// A foreign key mutates an existing table after publication.
	parent, foreign  string
	query, namespace string
	entry            plan.Entry
}

func (d step) digest() string { return artifact.SHA256([]byte(d.sql)) }

func definitions(p plan.Plan, identity string) ([]step, error) {
	var initial, deferred []step
	for _, o := range p.Tables() {
		ddl, err := p.CreateTable(o)
		if err != nil {
			return nil, err
		}
		stmt, token := plan.OceanBaseTableDDL(ddl, identity)
		initial = append(initial, step{id: o.StableID, name: o.PhysicalName(), sql: stmt, token: token, entry: o})
		members, err := o.StructureSteps()
		if err != nil {
			return nil, err
		}
		for _, d := range members {
			if !d.Foreign {
				return nil, artifact.ErrInvalid
			}
			var expected string
			for _, it := range o.Layout.Items {
				if it.ID == d.ID {
					expected = foreignLine(it)
				}
			}
			if expected == "" {
				return nil, artifact.ErrInvalid
			}
			deferred = append(deferred, step{id: d.ID, name: d.Name, parent: o.PhysicalName(), sql: d.SQL, foreign: expected})
		}
	}
	for _, o := range p.Views() {
		query, err := p.ViewSelect(o, nil)
		if err != nil {
			return nil, err
		}
		stmt, token := o.OceanBaseViewDDL(query, identity)
		initial = append(initial, step{id: o.StableID, name: o.PhysicalName(), sql: stmt, token: token, entry: o, query: query, namespace: p.Target.Namespace})
	}
	return append(initial, deferred...), nil
}

func foreignLine(it plan.Item) string {
	r := it.Rule.Reference
	if r == nil {
		return ""
	}
	cols := func(names []string) string {
		q := make([]string, len(names))
		for i, name := range names {
			q[i] = quote(name)
		}
		return strings.Join(q, ", ")
	}
	action := func(s string) string {
		if s == "NO ACTION" {
			return "RESTRICT"
		}
		return s
	}
	var child []string
	for _, k := range it.Rule.Keys {
		child = append(child, k.Name)
	}
	return "CONSTRAINT " + quote(it.Name) + " FOREIGN KEY (" + cols(child) + ") REFERENCES " + quote(r.Schema) + "." + quote(r.Table) + "(" + cols(r.Columns) + ") ON UPDATE " + action(r.Update) + " ON DELETE " + action(r.Delete)
}

type proof struct {
	state, digest, name, shape string
	physical                   int64
}

func (m *migration) proofs(ctx context.Context, q reader, run string) (map[string]proof, error) {
	out := map[string]proof{}
	err := each(ctx, q, strong+"step_id,run_id,object_name,ddl_hash,step_state,physical_id,shape_hash FROM "+m.table(steps), func(rows *sql.Rows) error {
		var id, owner string
		var p proof
		if err := rows.Scan(&id, &owner, &p.name, &p.digest, &p.state, &p.physical, &p.shape); err != nil {
			return err
		}
		if owner != run || len(id) != 64 || len(p.digest) != 64 || p.name == "" || out[id].state != "" {
			return artifact.ErrInvalid
		}
		switch p.state {
		case "INTENT":
			if p.physical != 0 || p.shape != "" {
				return artifact.ErrInvalid
			}
		case "EXPECTED":
			if p.physical <= 0 || len(p.shape) != 64 {
				return artifact.ErrInvalid
			}
		default:
			return artifact.ErrInvalid
		}
		out[id] = p
		return nil
	})
	return out, err
}

func (d step) observed(s schema) (int64, string, error) {
	if d.parent != "" {
		r := s[d.parent]
		if r.OID <= 0 {
			return 0, "", nil
		}
		line, ok := r.Foreign[d.name]
		if !ok {
			return 0, "", nil
		}
		if line != d.foreign {
			return 0, "", load.ErrConflict
		}
		return r.OID, artifact.SHA256([]byte(line)), nil
	}
	r, ok := s[d.name]
	if !ok {
		return 0, "", nil
	}
	if d.entry.Kind == "view" {
		if r.Kind != "VIEW" || !d.matchesView(r.Definition) {
			return 0, "", load.ErrConflict
		}
	} else {
		if r.Kind != "TABLE" || !strings.HasSuffix(r.Definition, " COMMENT = '"+d.token+"'") || !matchesTable(d.entry, r) {
			return 0, "", load.ErrConflict
		}
	}
	return r.OID, r.base(), nil
}

// Register the owner and every intent atomically, before user DDL. On a
// lost acknowledgement the whole set is present or none of it is.
func (m *migration) register(ctx context.Context, id load.Identity, s schema, defs []step) error {
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.owns(ctx, tx); err != nil {
		return err
	}
	hash := s.controls()
	if hash == "" {
		return artifact.ErrInvalid
	}
	var count int
	if err := tx.QueryRowContext(ctx, strong+"COUNT(*) FROM "+m.table(jobs)).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		state, err := m.job(ctx, tx, id, hash)
		if err != nil || state != "PREPARING" {
			return errors.Join(artifact.ErrInvalid, err)
		}
		return m.barrier(ctx, tx)
	}
	if len(s) != len(controls) {
		return load.ErrConflict
	}
	for _, d := range controls {
		if err := tx.QueryRowContext(ctx, strong+"COUNT(*) FROM "+m.table(d.name)).Scan(&count); err != nil || count != 0 {
			return errors.Join(load.ErrConflict, err)
		}
	}
	owner, _ := artifact.Hash(id)
	if err := one(ctx, tx, "INSERT INTO "+m.table(jobs)+" VALUES (?,?,?,?,'PREPARING')", id.NamespaceKey, id.RunID, owner, hash); err != nil {
		return err
	}
	for i := 1; i <= m.MaxWorkers(); i++ {
		if err := one(ctx, tx, "INSERT INTO "+m.table(workers)+" VALUES (?)", i); err != nil {
			return err
		}
	}
	for _, d := range defs {
		if err := one(ctx, tx, "INSERT INTO "+m.table(steps)+" VALUES (?,?,?,?,'INTENT',0,'')", d.id, id.RunID, d.name, d.digest()); err != nil {
			return err
		}
	}
	return m.commit(tx)
}

// Only a prefix of confirmed objects followed by at most one committed
// but unacknowledged DDL can result from the serial CREATE/ALTER schedule.
func checkSteps(s schema, defs []step, proofs map[string]proof, status string) (int, error) {
	if len(proofs) != len(defs) {
		return 0, artifact.ErrInvalid
	}
	next := len(defs)
	objects, foreign := len(controls), 0
	for i, d := range defs {
		p := proofs[d.id]
		if p.name != d.name || p.digest != d.digest() {
			return 0, artifact.ErrInvalid
		}
		oid, shape, err := d.observed(s)
		if err != nil {
			return 0, err
		}
		if oid > 0 {
			if d.parent != "" {
				foreign++
			} else {
				objects++
			}
		}
		if p.state == "EXPECTED" {
			if i >= next || oid != p.physical || shape != p.shape || d.parent != "" && status == "PREPARING" {
				return 0, artifact.ErrInvalid
			}
			continue
		}
		if next == len(defs) {
			next = i
		}
		if i > next && oid > 0 || d.parent == "" && status != "PREPARING" ||
			d.parent != "" && (status == "PREPARING" && oid > 0 || status != "PREPARING" && status != "LOADING") {
			return 0, artifact.ErrInvalid
		}
	}
	for _, r := range s {
		foreign -= len(r.Foreign)
	}
	if objects != len(s) || foreign != 0 {
		return 0, load.ErrConflict
	}
	return next, nil
}

func (m *migration) confirm(ctx context.Context, id load.Identity, d step, s schema, table *capture.Table) error {
	oid, shape, err := d.observed(s)
	if err != nil || oid <= 0 {
		return errors.Join(artifact.ErrInvalid, err)
	}
	tx, err := m.control.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.barrier(ctx, tx); err != nil {
		return err
	}
	if err := one(ctx, tx, "UPDATE "+m.table(steps)+" SET step_state='EXPECTED',physical_id=?,shape_hash=? WHERE step_id=? AND run_id=? AND ddl_hash=? AND step_state='INTENT'", oid, shape, d.id, id.RunID, d.digest()); err != nil {
		return err
	}
	if table != nil {
		hash, err := artifact.Hash(*table)
		if err != nil {
			return err
		}
		if err := one(ctx, tx, "INSERT INTO "+m.table(generations)+" VALUES (?,?,?,1,?)", table.ID, id.RunID, oid, hash); err != nil {
			return err
		}
	}
	return m.commit(tx)
}

// No application DML is authorized in PREPARING. In particular a
// matching marker on an unacknowledged CREATE cannot authorize taking
// over rows written by another session during the interruption.
func checkEmpty(ctx context.Context, q reader, table plan.Entry) error {
	var populated int
	err := q.QueryRowContext(ctx, strong+"EXISTS (SELECT 1 FROM "+table.TargetName+")").Scan(&populated)
	if err != nil {
		return err
	}
	if populated != 0 {
		return load.ErrConflict
	}
	return nil
}

func (m *migration) Prepare(ctx context.Context, dir string, id load.Identity, p plan.Plan, sealed capture.Manifest, freeze func() error) ([]load.Generation, string, error) {
	if !m.accepts(id) || id.PlanHash != p.PlanHash || len(sealed.Tables) != len(p.Tables()) || len(sealed.Generators) > 0 {
		return nil, "", artifact.ErrInvalid
	}
	identity, _ := artifact.Hash(id)
	defs, err := definitions(p, identity)
	if err != nil {
		return nil, "", err
	}
	s, err := m.bootstrap(ctx, dir, identity, freeze)
	if err != nil {
		return nil, "", err
	}
	hash := s.controls()
	if err := freeze(); err != nil {
		return nil, "", err
	}
	if err := m.register(ctx, id, s, defs); err != nil {
		return nil, "", err
	}
	proofs, err := m.proofs(ctx, m.control, id.RunID)
	if err != nil {
		return nil, "", err
	}
	next, err := checkSteps(s, defs, proofs, "PREPARING")
	if err != nil {
		return nil, "", err
	}
	for _, o := range p.Tables() {
		if _, exists := s[o.PhysicalName()]; exists {
			if err := checkEmpty(ctx, m.control, o); err != nil {
				return nil, "", err
			}
		}
	}
	for i := next; i < len(defs) && defs[i].parent == ""; i++ {
		d := defs[i]
		if _, ok := s[d.name]; !ok {
			if err := m.ddl(ctx, d.sql, freeze); err != nil {
				if d.entry.Kind == "view" {
					return nil, "", errors.Join(load.ErrViewPreflight, err)
				}
				return nil, "", err
			}
			preparationCheckpoint(d.entry.Kind)
			s, err = m.catalog(ctx, m.control)
			if err != nil || s.controls() != hash {
				return nil, "", errors.Join(artifact.ErrInvalid, err)
			}
		}
		var table *capture.Table
		if i < len(sealed.Tables) {
			table = &sealed.Tables[i]
		}
		if err := m.confirm(ctx, id, d, s, table); err != nil {
			return nil, "", err
		}
	}
	gens := make([]load.Generation, len(sealed.Tables))
	for i, o := range p.Tables() {
		gens[i] = load.Generation{TableID: o.StableID, Number: 1, PhysicalID: s[o.PhysicalName()].OID}
	}
	b := load.Binding{Identity: id, IdentityHash: identity, ControlHash: hash, Tables: gens}
	if _, _, err := m.bound(ctx, m.control, b, p, sealed); err != nil {
		return nil, "", err
	}
	return gens, hash, nil
}
