package catalog

import (
	"cmp"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/profile"
)

// Key identifies an object without splitting a dotted or quoted name. An
// index is local to its table. Constraints also carry their parent.
type Key struct {
	Schema string `json:"schema" yaml:"schema"`
	Kind   string `json:"kind" yaml:"kind"`
	Parent string `json:"parent,omitempty" yaml:"parent"`
	Name   string `json:"name" yaml:"name"`
}

func (o Object) Key() Key { return Key{o.Schema, o.Kind, o.Parent, o.Name} }

func (k Key) ID(s Source) string {
	// The v1 identity input is an array of strings and cannot fail to marshal.
	id, _ := artifact.Hash([]string{s.Kind, s.ServerFingerprint, s.Database, k.Schema, k.Kind, k.Parent, k.Name})
	return id
}

func NormalizeKeys(keys []Key) error {
	slices.SortFunc(keys, func(a, b Key) int {
		return cmp.Or(strings.Compare(a.Schema, b.Schema), strings.Compare(a.Kind, b.Kind),
			strings.Compare(a.Parent, b.Parent), strings.Compare(a.Name, b.Name))
	})
	for i, k := range keys {
		if k.Schema == "" || k.Kind == "" || k.Name == "" || k.Kind == "index" && k.Parent == "" || i > 0 && keys[i-1] == k {
			return artifact.ErrInvalid
		}
	}
	return nil
}

// AmbiguousFunction names a local candidate reported by SQL Server. Its ID
// is diagnostic only and must never authorize a binding.
const AmbiguousFunction = "ambiguous_function"

// TriggerTransition is a SQL Server DML trigger's local INSERTED or
// DELETED pseudo-table. It does not authorize an unresolved expression.
const TriggerTransition = "trigger_transition_v1"

// Dependencies are catalog bindings, never fragments of a SQL definition.
// Zero ordinals identify whole objects. Unbound or cross-database names
// cannot be guessed from text or from the current default schema.
type Dependency struct {
	Kind         string `json:"kind"`
	ObjectID     string `json:"object_id,omitempty"`
	SourceColumn int    `json:"source_column,omitempty"`
	TargetColumn int    `json:"target_column,omitempty"`
	Position     int    `json:"position,omitempty"`
}

func compareDependency(a, b Dependency) int {
	return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ObjectID, b.ObjectID), cmp.Compare(a.Position, b.Position),
		cmp.Compare(a.SourceColumn, b.SourceColumn), cmp.Compare(a.TargetColumn, b.TargetColumn))
}

type Environment struct {
	ClientPlatform string          `json:"client_platform"`
	Driver         *profile.Driver `json:"driver,omitempty"`
	Edition        string          `json:"edition"`
	Compatibility  int             `json:"compatibility_level"`
	Collation      string          `json:"collation"`
	CodePage       int             `json:"code_page"`
	TimeZone       string          `json:"time_zone"`
	Tables         int             `json:"visible_tables"`
	Views          int             `json:"visible_views"`
	Unverified     []string        `json:"unverified"`
}

// ForHash retains source properties and driver provenance, but the host
// that inspected the catalog is only a disclosure. The target profile
// independently binds the tested execution platform.
func (e Environment) ForHash() Environment {
	e.ClientPlatform = ""
	return e
}

type Discovery struct {
	LargeObjects []PostgresLargeObject `json:"large_objects,omitempty"`
	Database     []Key                 `json:"database_objects"`
	// An explicitly empty expectation is distinct from no checklist.
	Expected    []Key       `json:"expected_objects,omitzero"`
	Missing     []Key       `json:"missing_objects"`
	Unexpected  []Key       `json:"unexpected_objects"`
	Environment Environment `json:"environment"`
}

// Reconcile the complete visible database before the user's schema filter.
// The selected objects must be exactly the corresponding subset.
func (s *Snapshot) reconcile(verify bool) error {
	d := s.Discovery
	if d.Database == nil {
		d.Database = []Key{}
	}
	if NormalizeKeys(d.Database) != nil || NormalizeKeys(d.Expected) != nil {
		return artifact.ErrInvalid
	}
	visible, selectedKeys := make(map[Key]bool), make(map[Key]bool)
	var tables, views int
	for _, k := range d.Database {
		visible[k] = true
		if selected(s.Source.Schemas, k.Schema) {
			selectedKeys[k] = true
		}
		switch k.Kind {
		case "table":
			tables++
		case "view":
			views++
		}
	}
	for _, o := range s.Objects {
		if !selectedKeys[o.Key()] {
			return artifact.ErrInvalid
		}
		delete(selectedKeys, o.Key())
	}
	if len(selectedKeys) != 0 {
		return artifact.ErrInvalid
	}

	missing, unexpected := []Key{}, []Key{}
	if d.Expected != nil {
		for _, k := range d.Expected {
			if !visible[k] {
				missing = append(missing, k)
			}
			delete(visible, k)
		}
		for _, k := range d.Database {
			if visible[k] {
				unexpected = append(unexpected, k)
			}
		}
	}
	if verify && (!slices.Equal(missing, d.Missing) || !slices.Equal(unexpected, d.Unexpected) ||
		d.Environment.Tables != tables || d.Environment.Views != views) {
		return artifact.ErrInvalid
	}
	d.Missing, d.Unexpected = missing, unexpected
	d.Environment.Tables, d.Environment.Views = tables, views
	for _, item := range []struct {
		reason  string
		present bool
	}{
		{"expected_object_not_visible", len(missing) != 0}, {"unexpected_object", len(unexpected) != 0},
	} {
		g := Gap{s.Source.Database, item.reason}
		if verify && slices.Contains(s.Gaps, g) != item.present {
			return artifact.ErrInvalid
		}
		if !verify && item.present {
			s.Gaps = append(s.Gaps, g)
		}
	}
	gaps := s.environmentGaps()
	if verify && !slices.Equal(d.Environment.Unverified, gaps) {
		return artifact.ErrInvalid
	}
	d.Environment.Unverified = gaps
	return nil
}

// These are operational inputs. Limits in migration.yaml are budgets, not
// observations of source data, available storage or the cutover window.
func (s Snapshot) environmentGaps() []string {
	gaps := []string{"largest_table_bytes", "largest_row_bytes", "largest_value_bytes", "freeze_window", "freeze_owner",
		"target_log_capacity", "target_free_disk", "temporary_free_disk", "control_table_permission", "staging_table_permission",
		"dedicated_namespace_permission", "network_baseline", "source_tls_details"}
	e := s.Discovery.Environment
	if e.ClientPlatform == "" {
		gaps = append(gaps, "source_client_platform")
	}
	if e.Driver == nil {
		gaps = append(gaps, "source_driver")
	}
	if e.Collation == "" || e.CodePage == 0 {
		gaps = append(gaps, "source_encoding_or_collation")
	}
	if e.TimeZone == "" {
		gaps = append(gaps, "source_time_zone")
	}
	if e.Edition == "" || e.Compatibility == 0 {
		gaps = append(gaps, "source_edition_or_mode")
	}
	if len(s.Gaps) > 0 {
		gaps = append(gaps, "database_coverage")
	}
	if s.Discovery.Expected == nil {
		gaps = append(gaps, "independent_database_checklist")
	}
	slices.Sort(gaps)
	return gaps
}
