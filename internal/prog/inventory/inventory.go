// Package inventory records the programmable objects of a source database:
// procedures, functions, triggers, synonyms, CLR objects and scheduled jobs.
// It holds hashes, names and types. SQL definitions stay in memory.
package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// FormatVersion covers the JSON shape, the meaning of its codes and the
// inputs of the inventory hash. Readers reject every other version.
const FormatVersion = 1

// Kinds are shared by all source dialects. NativeKind keeps the source's own
// name, which is part of the stable id.
const (
	Procedure           = "procedure"
	ScalarFunction      = "scalar_function"
	TableFunction       = "table_function"
	InlineTableFunction = "inline_table_function"
	Trigger             = "trigger"
	DDLTrigger          = "ddl_trigger"
	Synonym             = "synonym"
	AgentJob            = "agent_job"
	CLR                 = "clr"
	ExtendedProcedure   = "extended_procedure"
)

// Definition states. Only Readable carries a hash of the full text.
const (
	Readable   = "readable"
	Encrypted  = "encrypted"
	NotVisible = "not_visible"
	NoText     = "none" // CLR, synonyms and extended procedures have no SQL
)

type Definition struct {
	State  string `json:"state"`
	SHA256 string `json:"sha256,omitempty"`
	Bytes  int    `json:"bytes,omitempty"`
}

// Parameter describes an argument, a return value or a result column with
// its base type. UserType names an alias or table type on top of it.
type Parameter struct {
	Ordinal    int    `json:"ordinal"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	UserType   string `json:"user_type,omitempty"`
	MaxBytes   int    `json:"max_bytes"`
	Precision  int    `json:"precision"`
	Scale      int    `json:"scale"`
	Nullable   bool   `json:"nullable"`
	Mode       string `json:"mode,omitempty"` // in or inout. T-SQL OUTPUT is inout
	HasDefault bool   `json:"has_default,omitempty"`
	ReadOnly   bool   `json:"read_only,omitempty"`
	TableType  bool   `json:"table_type,omitempty"`
}

// Column lets the plan's type rules apply to a parameter.
func (p Parameter) Column() catalog.Column {
	return catalog.Column{Ordinal: p.Ordinal, Name: p.Name, Type: p.Type, MaxBytes: p.MaxBytes,
		Precision: p.Precision, Scale: p.Scale, Nullable: p.Nullable}
}

type Signature struct {
	Parameters []Parameter `json:"parameters"`
	Returns    *Parameter  `json:"returns,omitempty"`
	Columns    []Parameter `json:"result_columns,omitempty"`
}

// Security names the identity that the body runs as: caller, owner or a
// database principal.
type Security struct {
	ExecuteAs string `json:"execute_as"`
}

// Volatility is what the source itself claims about a routine.
type Volatility struct {
	Deterministic    bool   `json:"deterministic"`
	SystemDataAccess bool   `json:"system_data_access"`
	UserDataAccess   bool   `json:"user_data_access"`
	SchemaBound      bool   `json:"schema_bound"`
	NullOnNullInput  bool   `json:"null_on_null_input"`
	Declared         string `json:"declared,omitempty"` // PostgreSQL provolatile
}

// Session options are stored with the definition and change its meaning.
type Session struct {
	AnsiNulls        bool `json:"ansi_nulls"`
	QuotedIdentifier bool `json:"quoted_identifier"`
}

type TriggerInfo struct {
	TransitionRules   string   `json:"transition_rules,omitempty"`
	TableID           string   `json:"table_id,omitempty"`
	Timing            string   `json:"timing"`
	Level             string   `json:"level"`
	Events            []string `json:"events"`
	Order             []string `json:"order,omitempty"` // first:insert, last:update
	Disabled          bool     `json:"disabled"`
	NotForReplication bool     `json:"not_for_replication"`
}

type JobStep struct {
	ID        int    `json:"id"`
	Subsystem string `json:"subsystem"`
	SHA256    string `json:"command_sha256"`
}

type Job struct {
	Enabled bool      `json:"enabled"`
	Steps   []JobStep `json:"steps"`
}

// Dependency states.
const (
	Resolved  = "resolved"
	Missing   = "missing"
	Ambiguous = "ambiguous" // the binding depends on the caller's schema
	External  = "external"  // another database or server
	System    = "system"
)

// Dependency merges what the source catalog recorded and what the outline
// found in the text. Disagreement is kept and never resolved in favor of one.
type Dependency struct {
	Server   string   `json:"server,omitempty"`
	Database string   `json:"database,omitempty"`
	Schema   string   `json:"schema,omitempty"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	StableID string   `json:"stable_id,omitempty"`
	State    string   `json:"state"`
	Uses     []string `json:"uses"`
	Catalog  bool     `json:"in_catalog"`
	Parsed   bool     `json:"in_definition"`
}

// Disagrees reports a reference that only one side knows. The catalog never
// lists system objects, so they cannot disagree.
func (d Dependency) Disagrees() bool { return d.State != System && d.Catalog != d.Parsed }

// Fingerprint lists the features that matter for triage. Without a complete
// outline the absence of a feature proves nothing.
type Fingerprint struct {
	Complete       bool     `json:"complete"`
	OutlineStatus  string   `json:"outline_status,omitempty"`
	OutlineVersion int      `json:"outline_format_version,omitempty"`
	Problems       []string `json:"outline_problems,omitempty"`
	Features       []string `json:"features"`
	ResultSets     int      `json:"result_sets"`
}

func (f Fingerprint) Has(code string) bool { return slices.Contains(f.Features, code) }

type Object struct {
	StableID      string       `json:"stable_id"`
	Schema        string       `json:"schema,omitempty"`
	Name          string       `json:"name"`
	Parent        string       `json:"parent,omitempty"`
	QualifiedName string       `json:"qualified_name"`
	Kind          string       `json:"kind"`
	NativeKind    string       `json:"native_kind"`
	Language      string       `json:"language"`
	Definition    Definition   `json:"definition"`
	Signature     *Signature   `json:"signature,omitempty"`
	Security      *Security    `json:"security,omitempty"`
	Volatility    *Volatility  `json:"volatility,omitempty"`
	Session       *Session     `json:"session,omitempty"`
	Trigger       *TriggerInfo `json:"trigger,omitempty"`
	Job           *Job         `json:"job,omitempty"`
	Dependencies  []Dependency `json:"dependencies"`
	Fingerprint   Fingerprint  `json:"fingerprint"`
}

// Key is the identity that the migration plan uses for the same object.
func (o Object) Key() catalog.Key {
	return catalog.Key{Schema: o.Schema, Kind: o.NativeKind, Parent: o.Parent, Name: o.Name}
}

// Digest covers everything recorded about the object. Approvals and
// exclusions bind to it, so any change in the source invalidates them.
func (o Object) Digest() (string, error) { return artifact.Hash(o) }

// Environment holds database settings that change what programs do.
type Environment struct {
	CompatibilityLevel int    `json:"compatibility_level"`
	Collation          string `json:"collation"`
	RecursiveTriggers  bool   `json:"recursive_triggers"`
	NestedTriggers     bool   `json:"nested_triggers"`
	SnapshotReads      bool   `json:"read_committed_snapshot"`
}

type Snapshot struct {
	Source      catalog.Source `json:"source"`
	Environment Environment    `json:"environment"`
	Complete    bool           `json:"inventory_complete"`
	Gaps        []catalog.Gap  `json:"permission_gaps"`
	// NotInspected lists optional areas that the account cannot see. They
	// hold no definitions of this database, so the inventory stays complete.
	NotInspected []catalog.Gap `json:"not_inspected"`
	Objects      []Object      `json:"objects"`
}

type Inventory struct {
	FormatVersion int       `json:"format_version"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"created_at"`
	InventoryHash string    `json:"inventory_hash"`
	Snapshot
}

// Result pairs an inventory with the SQL text it was made from.
type Result struct {
	Inventory
	text map[string]string
}

// Text returns the definition of a readable object. Handle it as sensitive.
func (r Result) Text(id string) (string, bool) { s, ok := r.text[id]; return s, ok }

var ErrUnsupportedSource = errors.New("program inspection is not implemented for this source")

// Inspect is the source seam. Each dialect fills the same format.
func Inspect(ctx context.Context, db *sql.DB, kind string, schemas []string) (Result, error) {
	switch kind {
	case "sqlserver":
		return inspectSQLServer(ctx, db, schemas)
	}
	return Result{}, ErrUnsupportedSource
}

// Supports lets commands refuse a source before they open a connection.
func Supports(kind string) bool { return kind == "sqlserver" }

// Outline rebuilds the structure of one definition with its session options.
func (o Object) Outline(source catalog.Source, text string) (*outline.Outline, error) {
	if source.Kind != "sqlserver" || o.Session == nil {
		return nil, ErrUnsupportedSource
	}
	return outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: text, QuotedIdentifierOff: !o.Session.QuotedIdentifier}), nil
}

func (i Inventory) Find(id string) (Object, bool) {
	n, ok := slices.BinarySearchFunc(i.Objects, id, func(o Object, id string) int { return strings.Compare(o.StableID, id) })
	if !ok {
		return Object{}, false
	}
	return i.Objects[n], true
}

func (s Snapshot) hash() (string, error) {
	for i, o := range s.Objects {
		if o.StableID != o.Key().ID(s.Source) || i > 0 && s.Objects[i-1].StableID >= o.StableID {
			return "", artifact.ErrInvalid
		}
	}
	return artifact.Hash(struct {
		FormatVersion int
		Snapshot
	}{FormatVersion, s})
}

// Seal orders a snapshot, decides its completeness and hashes it. Every source
// dialect ends here.
func Seal(s Snapshot) (Inventory, error) {
	slices.Sort(s.Source.Schemas)
	if s.Source.Schemas == nil {
		s.Source.Schemas = []string{}
	}
	order := func(a, b catalog.Gap) int {
		return strings.Compare(a.Scope+"\x00"+a.Reason, b.Scope+"\x00"+b.Reason)
	}
	for _, list := range []*[]catalog.Gap{&s.Gaps, &s.NotInspected} {
		slices.SortFunc(*list, order)
		if *list = slices.Compact(*list); *list == nil {
			*list = []catalog.Gap{}
		}
	}
	if s.Objects = slices.Clone(s.Objects); s.Objects == nil {
		s.Objects = []Object{}
	}
	slices.SortFunc(s.Objects, func(a, b Object) int { return strings.Compare(a.StableID, b.StableID) })
	s.Complete = len(s.Gaps) == 0
	i := Inventory{FormatVersion: FormatVersion, Status: "prog_inspected", CreatedAt: time.Now().UTC(), Snapshot: s}
	if !s.Complete {
		i.Status = "prog_inventory_incomplete"
	}
	var err error
	i.InventoryHash, err = s.hash()
	return i, err
}

// Encode is the exact content of prog-inventory.json.
func (i Inventory) Encode() ([]byte, error) {
	data, err := json.MarshalIndent(i, "", "  ")
	if err != nil || len(data) >= catalog.MaxBytes {
		return nil, artifact.ErrInvalid
	}
	return append(data, '\n'), nil
}

// Decode rejects unknown fields and recomputes the hash and every stable id.
func Decode(data []byte) (Inventory, error) {
	var i Inventory
	if artifact.Decode(data, &i) != nil || i.FormatVersion != FormatVersion || i.Complete != (len(i.Gaps) == 0) ||
		(i.Status == "prog_inspected") != i.Complete {
		return Inventory{}, artifact.ErrInvalid
	}
	if hash, err := i.hash(); err != nil || hash != i.InventoryHash {
		return Inventory{}, artifact.ErrInvalid
	}
	return i, nil
}
