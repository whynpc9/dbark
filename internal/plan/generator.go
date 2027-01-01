package plan

import (
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/structure"
)

type CounterBinding struct {
	TableID string `json:"table_id"`
	Column  int    `json:"column_ordinal"`
	Type    string `json:"type"`
}

// Counter is the approved target domain. Existing single-binding approvals
// retain their original representation. PostgreSQL may have many consumers.
type Counter struct {
	Dialect   string                 `json:"target_rules,omitempty"`
	Bindings  []CounterBinding       `json:"bindings,omitempty"`
	CacheSize int64                  `json:"cache_size,omitempty"`
	Owner     *catalog.SequenceOwner `json:"owner,omitempty"`
	Kind      string                 `json:"kind"`
	Rule      string                 `json:"continuation_rule"`
	TableID   string                 `json:"table_id,omitempty"`
	Column    int                    `json:"column_ordinal,omitempty"`
	Start     int64                  `json:"start"`
	Increment int64                  `json:"increment"`
	Minimum   int64                  `json:"minimum"`
	Maximum   int64                  `json:"maximum"`
	Cycle     bool                   `json:"cycle"`
	Cached    bool                   `json:"cached"`
}

func (c Contract) Generators() []Entry {
	var out []Entry
	for _, o := range c.Objects {
		if o.Decision == Auto && o.Counter != nil {
			out = append(out, o)
		}
	}
	return out
}

func (o Entry) SequenceDDL() string {
	g := o.Counter
	if g.Rule == PostgresContinuation && g.Dialect == "" || g.Dialect == SQLServerKingbaseRules {
		if o.Generator == nil {
			return ""
		}
		typ := map[string]string{"smallint": "SMALLINT", "int": "INTEGER", "bigint": "BIGINT"}[o.Generator.Type]
		return fmt.Sprintf("CREATE SEQUENCE %s AS %s START WITH %d INCREMENT BY %d MINVALUE %d MAXVALUE %d NO CYCLE CACHE %d;\n", o.TargetName, typ, g.Start, g.Increment, g.Minimum, g.Maximum, g.CacheSize)
	}
	return fmt.Sprintf("CREATE SEQUENCE %s START WITH %d INCREMENT BY 1 MINVALUE %d MAXVALUE %d NOCYCLE NOCACHE;\n",
		o.TargetName, g.Start, g.Minimum, g.Maximum)
}

func (o Entry) GeneratorStep() string {
	if o.Kind == "sequence" {
		return o.StableID
	}
	id, _ := artifact.Hash([]string{"identity", o.StableID})
	return id
}

func number(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && strconv.FormatInt(n, 10) == s
}

func counter(o *Entry) *Counter {
	g := o.Generator
	if g == nil {
		o.refuse("generator_definition_required")
		return nil
	}
	if g.Increment != "1" {
		o.refuse("generator_increment_unverified")
	}
	if g.Cycle {
		o.refuse("cyclic_sequence_unverified")
	}
	if g.NotForReplication {
		o.refuse("generator_replication_mode")
	}
	if len(g.Uses) > 1 {
		o.refuse("shared_sequence_unverified")
	}
	start, ok := number(g.Start)
	c := &Counter{Start: start, Increment: 1, Minimum: math.MinInt32, Maximum: math.MaxInt32}
	switch g.Type {
	case "int":
	case "bigint":
		c.Minimum, c.Maximum = math.MinInt64, math.MaxInt64
	default:
		o.refuse("generator_type_unverified")
	}
	switch o.Kind {
	case "table":
		c.Kind, c.TableID, c.Column = "identity", o.StableID, g.Column
		c.Rule = "frozen_identity_current_unit_v1"
		// On this DM8 build BIGINT identity reserves the two endpoints.
		// The column itself can still hold historical signed integer values.
		if g.Type == "bigint" {
			c.Minimum++
			c.Maximum--
		}
		if g.Cached || g.CacheSize != nil || len(g.Uses) > 0 || g.Minimum != "" || g.Maximum != "" ||
			!slices.ContainsFunc(o.Columns, func(col catalog.Column) bool {
				return col.Ordinal == g.Column && col.Type == g.Type && !col.Nullable && col.Generated == nil && slices.Equal(col.Features, []string{"identity"})
			}) {
			o.refuse("unsupported_identity_column")
		}
	case "sequence":
		c.Kind = "sequence"
		c.Rule = "frozen_high_water_unit_v1"
		lo, validLo := number(g.Minimum)
		hi, validHi := number(g.Maximum)
		if !validLo || !validHi || lo >= hi || lo < c.Minimum || hi > c.Maximum || g.Column != 0 ||
			len(o.Features) > 0 || g.CacheSize != nil && (!g.Cached || *g.CacheSize <= 0) {
			o.refuse("unsupported_sequence_domain")
		}
		c.Minimum, c.Maximum = lo, hi
	default:
		o.refuse("unsupported_generator_owner")
	}
	if !ok || start < c.Minimum || start > c.Maximum {
		o.refuse("unsupported_generator_start")
	}
	if len(o.Reasons) > 0 {
		return nil
	}
	return c
}

// Resolve both directions. A default outside the selected schemas or an
// opaque module using NEXT VALUE FOR must not turn into an unbound sequence.
func (p *structurePlanner) generators(entries []Entry) {
	byID := make(map[string]*Entry, len(entries))
	for i := range entries {
		byID[entries[i].StableID] = &entries[i]
	}
	p.sequences = map[string]*Entry{}
	for i := range entries {
		o := &entries[i]
		if o.Decision == Excluded || o.Kind != "sequence" && o.Generator == nil {
			continue
		}
		dst := counter(o)
		if dst == nil {
			continue
		}
		if p.contract.Rules == SQLServerKingbaseRules {
			if o.Kind == "table" {
				o.refuse("unsupported_identity_column")
				continue
			}
			dst.Dialect, dst.CacheSize = p.contract.Rules, 1
		}
		if o.Kind == "table" {
			o.Counter = dst
			p.change(o, dst.Column, "reseed_identity", "sealed_restart_seed_and_target_identity_domain", structure.Rule{Kind: "identity", Method: dst.Rule})
			continue
		}
		if len(o.Generator.Uses) == 1 {
			d := byID[o.Generator.Uses[0]]
			if !bindSequence(o, d, dst, p.tables) {
				o.refuse("unverified_sequence_consumer")
				continue
			}
			if dst.Dialect == SQLServerKingbaseRules {
				dst.Bindings = []CounterBinding{{TableID: dst.TableID, Column: dst.Column, Type: o.Generator.Type}}
			}
			p.sequences[d.StableID] = o
		}
		o.Counter = dst
		if o.Generator.Cached {
			p.change(o, 0, "disable_cache", "target_nocache_does_not_restore_unused_allocations", structure.Rule{Kind: "sequence", Method: dst.Rule})
		}
	}
}

func bindSequence(seq, d *Entry, c *Counter, tables map[[2]string]*Entry) bool {
	if d == nil || d.Decision == Excluded || d.Rule == nil || d.Kind != structure.Default || d.Rule.Kind != structure.Default ||
		d.Rule.Rejected != "" || d.Rule.Expression != nil || d.Rule.Sequence == nil || d.Rule.Sequence.Schema != seq.Schema || d.Rule.Sequence.Name != seq.Name ||
		len(d.Dependencies) != 2 {
		return false
	}
	t := tables[[2]string{d.Schema, d.Parent}]
	if t == nil {
		return false
	}
	col, _, ok := column(t, d.Rule.Column)
	if !ok || c.Rule != PostgresContinuation && col.Type != seq.Generator.Type || !integerColumn(col) ||
		!slices.Contains(d.Dependencies, catalog.Dependency{Kind: "sequence", ObjectID: seq.StableID}) ||
		!slices.Contains(d.Dependencies, catalog.Dependency{Kind: "parent", ObjectID: t.StableID, TargetColumn: col.Ordinal}) {
		return false
	}
	if c.Rule == PostgresContinuation {
		c.Bindings = append(c.Bindings, CounterBinding{t.StableID, col.Ordinal, col.Type})
	} else {
		c.TableID, c.Column = t.StableID, col.Ordinal
	}
	return true
}
