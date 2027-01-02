// Package catalog describes source metadata. No connection, row, key
// boundary or raw SQL expression belongs in an inventory.
package catalog

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
	"github.com/whynpc9/dbark/internal/structure"
)

const FormatVersion = ViewVersion
const PrereqVersion = 8
const PostgresVersion = 6
const PostgresStructureVersion = 7
const ViewVersion = 5
const GeneratorVersion = 4
const StructureVersion = 3
const ScopeVersion = 2
const MaxBytes = 64 << 20

type Source struct {
	Kind              string   `json:"kind"`
	ServerFingerprint string   `json:"server_fingerprint"`
	Database          string   `json:"database"`
	ProductVersion    string   `json:"product_version"`
	Schemas           []string `json:"schemas"`
}

type Column struct {
	Postgres  *PostgresType   `json:"postgresql,omitempty"`
	Ordinal   int             `json:"ordinal"`
	Name      string          `json:"name"`
	Type      string          `json:"type"`
	MaxBytes  int             `json:"max_bytes"`
	Precision int             `json:"precision"`
	Scale     int             `json:"scale"`
	Nullable  bool            `json:"nullable"`
	Collation string          `json:"collation,omitempty"`
	Features  []string        `json:"features,omitempty"`
	Generated *structure.Rule `json:"generated,omitempty"`
}

type Structure struct {
	Hierarchy    []PostgresEdge            `json:"postgresql_hierarchy,omitempty"`
	View         *sqlsyntax.ViewDefinition `json:"view_definition,omitempty"`
	Columns      []Column                  `json:"columns,omitempty"`
	PrimaryKey   []string                  `json:"primary_key,omitempty"`
	Features     []string                  `json:"features,omitempty"`
	Dependencies []Dependency              `json:"dependencies,omitempty"`
	PrimaryIndex *structure.Rule           `json:"primary_index,omitempty"`
	Rule         *structure.Rule           `json:"rule,omitempty"`
	Members      []string                  `json:"member_fingerprints,omitempty"`
	Generator    *Generator                `json:"generator,omitempty"`
}

type Object struct {
	StableID         string `json:"stable_id"`
	Schema           string `json:"schema"`
	Name             string `json:"name"`
	Parent           string `json:"parent,omitempty"`
	QualifiedName    string `json:"qualified_name"`
	Kind             string `json:"kind"`
	Fingerprint      string `json:"structure_fingerprint"`
	DefinitionDigest string `json:"definition_digest,omitempty"`
	SystemNamed      bool   `json:"system_named,omitempty"`
	Structure
}

type Gap struct {
	Scope  string `json:"scope"`
	Reason string `json:"reason"`
}

type Snapshot struct {
	Source    Source     `json:"source"`
	Complete  bool       `json:"inventory_complete"`
	Gaps      []Gap      `json:"permission_gaps"`
	Objects   []Object   `json:"objects"`
	Discovery *Discovery `json:"discovery,omitempty"`
}

type Inventory struct {
	FormatVersion   int       `json:"format_version"`
	Status          string    `json:"status"`
	ReadyForCutover bool      `json:"ready_for_cutover"`
	CreatedAt       time.Time `json:"created_at"`
	DisplayOrder    []string  `json:"display_order,omitempty"`
	InventoryHash   string    `json:"inventory_hash"`
	Snapshot
}

func QuoteSQLServer(name string) string {
	return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
}

func QuotePostgres(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (o Object) PostgresName() string {
	return QuotePostgres(o.Schema) + "." + QuotePostgres(o.Name)
}

func (o Object) Qualified() string {
	q := QuoteSQLServer(o.Schema) + "."
	if o.Kind == "index" {
		q += QuoteSQLServer(o.Parent) + "."
	}
	return q + QuoteSQLServer(o.Name)
}

func (o *Object) identify(s Source, verify bool) error {
	if o.Name == "" || o.Schema == "" || o.Kind == "" ||
		(len(s.Schemas) > 0 && !slices.Contains(s.Schemas, o.Schema)) {
		return artifact.ErrInvalid
	}
	id := o.Key().ID(s)
	slices.SortFunc(o.Dependencies, compareDependency)
	o.Dependencies = slices.Compact(o.Dependencies)
	slices.Sort(o.Features)
	if o.Generator != nil {
		slices.Sort(o.Generator.Uses)
	}
	if o.Rule != nil {
		if o.Kind != o.Rule.Kind || o.Parent == "" {
			return artifact.ErrInvalid
		}
		slices.Sort(o.Rule.Include)
	}
	slices.SortFunc(o.Columns, func(a, b Column) int { return cmp.Compare(a.Ordinal, b.Ordinal) })
	names := make(map[string]bool)
	for i, c := range o.Columns {
		if c.Ordinal < 1 || (i > 0 && o.Columns[i-1].Ordinal == c.Ordinal) ||
			names[c.Name] || c.Name == "" || c.Type == "" {
			return artifact.ErrInvalid
		}
		names[c.Name] = true
		slices.Sort(c.Features)
	}
	for _, key := range o.PrimaryKey {
		if !names[key] {
			return artifact.ErrInvalid
		}
		delete(names, key)
	}
	fingerprint, err := artifact.Hash(o.Structure)
	if err != nil {
		return err
	}
	name := o.Qualified()
	if s.Kind == "postgresql" {
		name = o.PostgresName()
	}
	if verify && (o.QualifiedName != name || o.StableID != id || o.Fingerprint != fingerprint) {
		return artifact.ErrInvalid
	}
	o.QualifiedName, o.StableID, o.Fingerprint = name, id, fingerprint
	return nil
}

// Seal takes ownership of the snapshot. Primary key order is semantic. Column
// order follows the catalog ordinal, independent of the order of delivery.
func Seal(s Snapshot) (Inventory, error) {
	version := FormatVersion
	if s.Source.Kind == "sqlserver" && slices.ContainsFunc(s.Objects, Object.HasCalls) {
		version = PrereqVersion
	}
	return sealScope(s, version)
}

func sealScope(s Snapshot, version int) (Inventory, error) {
	if s.Discovery == nil {
		s.Discovery = &Discovery{}
		for _, o := range s.Objects {
			s.Discovery.Database = append(s.Discovery.Database, o.Key())
		}
	}
	if err := s.reconcile(false); err != nil {
		return Inventory{}, err
	}
	return sealVersion(s, version)
}

func seal(s Snapshot) (Inventory, error) {
	return sealVersion(s, 1)
}

func sealVersion(s Snapshot, version int) (Inventory, error) {
	i := Inventory{FormatVersion: version, CreatedAt: time.Now().UTC(), Snapshot: s}
	i.Complete, i.Status = len(i.Gaps) == 0, "inspected"
	if !i.Complete {
		i.Status = "incomplete"
	}
	if err := i.normalize(false); err != nil {
		return Inventory{}, err
	}
	return i, nil
}

func (i *Inventory) normalize(verify bool) error {
	pg := i.FormatVersion == PostgresVersion || i.FormatVersion == PostgresStructureVersion
	if pg && i.Source.Kind != "postgresql" || i.FormatVersion == PrereqVersion && (i.Source.Kind != "sqlserver" || !slices.ContainsFunc(i.Objects, Object.HasCalls)) ||
		!pg && i.Discovery != nil && len(i.Discovery.LargeObjects) != 0 {
		return artifact.ErrInvalid
	}
	if i.Source.Kind != "sqlserver" && (i.Source.Kind != "postgresql" || i.FormatVersion < ViewVersion) ||
		i.Source.Database == "" || i.Source.ServerFingerprint == "" ||
		i.Source.ProductVersion == "" {
		return artifact.ErrInvalid
	}
	if i.Source.Schemas == nil {
		i.Source.Schemas = []string{}
	}
	if i.Gaps == nil {
		i.Gaps = []Gap{}
	}
	if i.Objects == nil {
		i.Objects = []Object{}
	}
	slices.Sort(i.Source.Schemas)
	slices.SortFunc(i.Gaps, func(a, b Gap) int {
		return cmp.Or(strings.Compare(a.Scope, b.Scope), strings.Compare(a.Reason, b.Reason))
	})
	// The multiset of child semantics belongs in the table fingerprint.
	// The names, including auto-generated constraint names, do not.
	members := make(map[[2]string][]string)
	for _, o := range i.Objects {
		if !pg && len(o.Hierarchy) != 0 || i.FormatVersion != PrereqVersion && o.HasCalls() ||
			slices.ContainsFunc(o.Columns, func(c Column) bool { return (c.Postgres != nil) != pg }) ||
			i.FormatVersion < StructureVersion && o.HasStructure() || i.FormatVersion < GeneratorVersion && o.HasGenerator() ||
			o.View != nil && (i.FormatVersion < ViewVersion || o.Kind != "view" || o.View.Grammar != sqlsyntax.Grammar && o.View.Grammar != sqlsyntax.CallGrammar || (o.View.Failure == nil) == (len(o.View.Tokens) == 0)) {
			return artifact.ErrInvalid
		}
		if o.Rule != nil {
			key := [2]string{o.Schema, o.Parent}
			members[key] = append(members[key], o.Rule.Fingerprint())
		}
	}
	for n := range i.Objects {
		o := &i.Objects[n]
		var want []string
		if o.Kind == "table" {
			want = members[[2]string{o.Schema, o.Name}]
			slices.Sort(want)
		}
		slices.Sort(o.Members)
		if verify && !slices.Equal(want, o.Members) {
			return artifact.ErrInvalid
		}
		o.Members = want
		if err := i.Objects[n].identify(i.Source, verify); err != nil {
			return err
		}
	}
	slices.SortFunc(i.Objects, func(a, b Object) int { return strings.Compare(a.StableID, b.StableID) })
	for n := 1; n < len(i.Objects); n++ {
		if i.Objects[n].StableID == i.Objects[n-1].StableID {
			return artifact.ErrInvalid
		}
	}
	hash, err := i.Snapshot.Hash()
	if err != nil {
		return err
	}
	if verify && hash != i.InventoryHash {
		return artifact.ErrInvalid
	}
	i.InventoryHash = hash
	return nil
}

func (o Object) HasCalls() bool {
	has := func(d *structure.Rule) bool { return d != nil && len(d.Expression.Calls()) != 0 }
	return o.View != nil && o.View.Grammar == sqlsyntax.CallGrammar || has(o.Rule) || has(o.PrimaryIndex) ||
		slices.ContainsFunc(o.Columns, func(c Column) bool { return has(c.Generated) })
}

func (o Object) HasStructure() bool {
	return o.SystemNamed || o.Rule != nil || o.PrimaryIndex != nil || len(o.Members) != 0 ||
		slices.ContainsFunc(o.Columns, func(c Column) bool { return c.Generated != nil })
}

func (o Object) HasGenerator() bool {
	return o.Generator != nil || o.Rule != nil && o.Rule.Sequence != nil
}

// Hash expects a normalized snapshot. Copy the disclosure before omitting
// the inspector's platform so the published inventory still records it.
func (s Snapshot) Hash() (string, error) {
	if s.Discovery != nil {
		d := *s.Discovery
		d.Environment = d.Environment.ForHash()
		s.Discovery = &d
	}
	return artifact.Hash(s)
}

func Read(path string) (Inventory, error) {
	data, err := artifact.ReadFile(path, MaxBytes)
	var i Inventory
	if err != nil || artifact.Decode(data, &i) != nil || i.ReadyForCutover ||
		i.Complete != (len(i.Gaps) == 0) || (i.Complete && i.Status != "inspected") ||
		(!i.Complete && i.Status != "incomplete") {
		return Inventory{}, artifact.ErrInvalid
	}
	switch i.FormatVersion {
	case 1:
		if i.Discovery != nil || slices.ContainsFunc(i.Objects, func(o Object) bool { return o.DefinitionDigest != "" || len(o.Dependencies) > 0 }) {
			return Inventory{}, artifact.ErrInvalid
		}
	case ScopeVersion, StructureVersion, GeneratorVersion, FormatVersion, PostgresVersion, PostgresStructureVersion, PrereqVersion:
		if i.Discovery == nil || i.reconcile(true) != nil {
			return Inventory{}, artifact.ErrInvalid
		}
	default:
		return Inventory{}, artifact.ErrInvalid
	}
	if i.normalize(true) != nil {
		return Inventory{}, artifact.ErrInvalid
	}
	return i, nil
}
