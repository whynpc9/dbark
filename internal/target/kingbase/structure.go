//go:build kingbasees

package kingbase

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/structure"
)

type sequencePosition struct {
	Last   int64
	Called bool
}

type viewDefinition struct {
	Digest       string
	Dependencies []string
}

// The bound hash includes all permanent declarations, object IDs, backing
// indexes and compiled view definitions. Foreign keys are installed after
// the last table is published. They and the final sequence positions have
// a second receipt committed atomically with DATA_LOADED.
func (m *migration) readStructures(ctx context.Context, q reader, s schema) (int, error) {
	members, err := catalog.ReadPostgresMembers(ctx, q, m.user)
	if err != nil {
		return 0, err
	}
	indexes := 0
	for _, it := range members {
		rel, ok := s[it.Table]
		if !ok || rel.OID != it.Parent || it.Rule.Rejected != "" || it.Rule.Disabled || it.Rule.Untrusted || it.Rule.Deferrable {
			return 0, artifact.ErrInvalid
		}
		if it.Class == "index" && it.File == 0 {
			return 0, artifact.ErrInvalid
		}
		if it.Rule.Kind == structure.Primary {
			if len(it.Rule.Keys) > 1 {
				for _, key := range it.Rule.Keys {
					rel.Primary = append(rel.Primary, key.Name)
				}
				s[it.Table] = rel
			}
			if it.ID != rel.Index || it.Backing != rel.Constraint || it.File != rel.IndexFile || it.Rule.Nulls != structure.Distinct {
				return 0, artifact.ErrInvalid
			}
			continue
		}
		if it.Class == "index" {
			indexes++
		}
		dst := &rel.Members
		if it.Rule.Kind == structure.Foreign {
			dst = &rel.Foreign
		}
		if *dst == nil {
			*dst = map[string]catalog.PostgresMember{}
		}
		key := it.Rule.Kind + ":" + it.Name
		if _, dup := (*dst)[key]; dup {
			return 0, artifact.ErrInvalid
		}
		(*dst)[key] = it
		s[it.Table] = rel
	}
	seqs, err := catalog.ReadPostgresSequences(ctx, q, m.user)
	if err != nil {
		return 0, err
	}
	for _, seq := range seqs {
		rel := relation{OID: seq.ID, Sequence: &seq, Position: &sequencePosition{}}
		if !seq.Readable {
			return 0, artifact.ErrInvalid
		}
		err := q.QueryRowContext(ctx, `SELECT c.relfilenode::bigint,d.last_value::bigint,d.is_called
  FROM pg_class c CROSS JOIN `+m.table(seq.Name)+` d WHERE c.oid=$1::oid AND c.relnamespace=$2::oid
  AND c.relowner=(SELECT oid FROM pg_roles WHERE rolname=current_user) AND c.relacl IS NULL AND c.relpersistence='p'
  AND c.relkind='S' AND c.relfilenode<>0`, seq.ID, m.control.scope).Scan(&rel.File, &rel.Position.Last, &rel.Position.Called)
		if err != nil {
			return 0, err
		}
		s[seq.Name] = rel
	}
	err = each(ctx, q, `SELECT c.relname,pg_get_viewdef(c.oid,true),array_to_json(ARRAY(
  SELECT DISTINCT t.relname::text FROM pg_depend d JOIN pg_class t ON t.oid=d.refobjid
  WHERE d.classid='pg_rewrite'::regclass AND d.objid=r.oid AND d.refclassid='pg_class'::regclass AND t.oid<>c.oid))::text,
  c.reloptions IS NULL AND NOT EXISTS(SELECT 1 FROM pg_rewrite x WHERE x.ev_class=c.oid AND x.oid<>r.oid)
  AND NOT EXISTS(SELECT 1 FROM pg_depend d JOIN pg_class t ON t.oid=d.refobjid WHERE d.classid='pg_rewrite'::regclass
    AND d.objid=r.oid AND d.refclassid='pg_class'::regclass AND t.relnamespace<>c.relnamespace)
 FROM pg_class c JOIN pg_rewrite r ON r.ev_class=c.oid AND r.rulename='_RETURN'
 WHERE c.relnamespace=$1::oid AND c.relkind='v'`, func(rows *sql.Rows) error {
		var name, text, deps string
		var ok bool
		if err := rows.Scan(&name, &text, &deps, &ok); err != nil {
			return err
		}
		rel := s[name]
		v := &viewDefinition{Digest: artifact.SHA256([]byte(text))}
		if !ok || rel.OID == 0 || text == "" || json.Unmarshal([]byte(deps), &v.Dependencies) != nil {
			return artifact.ErrInvalid
		}
		slices.Sort(v.Dependencies)
		rel.View = v
		s[name] = rel
		return nil
	}, m.control.scope)
	return indexes, err
}

func (r relation) matchesStructure(d definition, all []definition) bool {
	e := d.Entry
	if e == nil {
		return len(r.Members) == 0 && len(r.Primary) == 0 && r.Sequence == nil && r.View == nil
	}
	if (len(e.PrimaryKey) > 1 || len(r.Primary) > 0) && !slices.Equal(e.Physical().PrimaryKey, r.Primary) {
		return false
	}
	if (e.Kind == "sequence") != (r.Sequence != nil) || (e.Kind == "view") != (r.View != nil) || !r.matchMembers(e, false) {
		return false
	}
	if r.Sequence != nil {
		got, want := r.Sequence.Generator, *e.Generator
		want.Uses = nil
		want.Owner = e.Counter.Owner
		if e.Counter.Dialect == plan.SQLServerKingbaseRules {
			want.Cached, want.CacheSize = false, &e.Counter.CacheSize
		}
		return reflect.DeepEqual(got, want)
	}
	if r.View != nil {
		var want []string
		for _, dep := range all {
			if dep.Entry != nil && slices.Contains(e.Conversion.Dependencies, dep.Entry.StableID) {
				want = append(want, dep.Name)
			}
		}
		slices.Sort(want)
		return len(want) == len(e.Conversion.Dependencies) && slices.Equal(want, r.View.Dependencies)
	}
	return true
}

func (r relation) matchMembers(e *plan.Entry, foreign bool) bool {
	actual := r.Members
	if foreign {
		actual = r.Foreign
	}
	if e.Layout == nil {
		return len(actual) == 0
	}
	n := 0
	for _, it := range e.Layout.Items {
		d := it.Rule
		if (d.Kind == structure.Foreign) != foreign {
			continue
		}
		name := it.Name
		if d.Kind == structure.Generated || d.Kind == structure.Default {
			name = d.Column
		}
		got, ok := actual[d.Kind+":"+name]
		if !ok || got.Rule.Fingerprint() != d.Fingerprint() {
			return false
		}
		n++
	}
	return n == len(actual)
}

func (s schema) finalHash() (string, error) {
	type state struct {
		Foreign  map[string]catalog.PostgresMember
		Position *sequencePosition
	}
	current := map[string]state{}
	for name, r := range s {
		if len(r.Foreign) > 0 || r.Position != nil {
			current[name] = state{r.Foreign, r.Position}
		}
	}
	return artifact.Hash(current)
}

func (s schema) validFinal(status, digest string) bool {
	for _, r := range s {
		if r.Position != nil && r.Position.Called {
			return false
		}
	}
	if status == "PREPARING" || status == "LOADING" {
		for _, r := range s {
			if len(r.Foreign) != 0 {
				return false
			}
			if status == "PREPARING" && r.Position != nil && strconv.FormatInt(r.Position.Last, 10) != r.Sequence.Start {
				return false
			}
		}
		return digest == ""
	}
	got, err := s.finalHash()
	return err == nil && got == digest
}

func (s schema) finalized(p plan.Plan, sealed capture.Manifest) bool {
	for _, e := range p.Tables() {
		if !s[e.PhysicalName()].matchMembers(&e, true) {
			return false
		}
	}
	return s.positionsMatch(p, sealed)
}

func (s schema) positionsMatch(p plan.Plan, sealed capture.Manifest) bool {
	gens := p.Generators()
	if len(gens) != len(sealed.Generators) {
		return false
	}
	for i, o := range gens {
		pos := s[o.PhysicalName()].Position
		if pos == nil || pos.Called || sealed.Generators[i].ID != o.StableID || pos.Last != sealed.Generators[i].Next {
			return false
		}
	}
	return true
}

func (m *migration) createMembers(ctx context.Context, tx *sql.Tx, p plan.Plan, foreign bool, freeze func() error) error {
	for _, o := range p.Tables() {
		steps, err := o.StructureSteps()
		if err != nil {
			return err
		}
		for _, step := range steps {
			if step.Foreign == foreign {
				if freeze != nil {
					if err := freeze(); err != nil {
						return err
					}
				}
				if _, err := tx.ExecContext(ctx, step.SQL); err != nil {
					return err
				}
			}
		}
	}
	if !foreign {
		for _, o := range p.Generators() {
			if stmt := o.SequenceOwnership(); stmt != "" {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s schema) tableCount() int {
	n := 0
	for _, r := range s {
		if r.Sequence == nil && r.View == nil {
			n++
		}
	}
	return n
}
