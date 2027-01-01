package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/structure"
)

const PostgresContinuation = "postgresql_frozen_reservation_and_all_defaults_v1"

func (p *structurePlanner) pgPrimary(o *Entry) {
	d := o.PrimaryIndex
	if d == nil {
		if len(o.PrimaryKey) > 0 {
			o.refuse("missing_primary_index")
		}
		return
	}
	if d.Kind != structure.Primary || !d.Unique || d.Method != "btree" || d.Disabled || d.Filter || d.Deferrable || d.Deferred || d.Rejected != "" ||
		len(d.Keys) == 0 || len(d.Keys) > 16 || !slices.EqualFunc(d.Keys, o.PrimaryKey, func(k structure.Key, name string) bool {
		c, _, ok := column(o, name)
		return ok && !k.Descending && k.Name == name && !c.Nullable && integerColumn(c)
	}) {
		o.refuse("nonstandard_primary_key")
	}
}

func (p *structurePlanner) pgGenerated(o *Entry, c catalog.Column) {
	d := *c.Generated
	expr, ok := integerExpression(o, d)
	if !ok || !d.Persisted || !d.Deterministic || !d.Precise || d.Kind != structure.Generated || d.Column != c.Name ||
		c.Type != "int" || slices.Contains(o.PrimaryKey, c.Name) {
		o.refuse(fmt.Sprintf("column_%d_unsupported_generation", c.Ordinal))
		return
	}
	d.Expression = expr
	_, d.Column, _ = column(o, c.Name)
	o.Layout.Items = append(o.Layout.Items, Item{ID: o.StableID, Column: c.Ordinal, Rule: d})
}

// PG 17 can enforce uniqueness even if just one component of a composite
// key is NULL. This KES build permits duplicates in that case. Only a
// non-null key proves equivalence without approval.
func (p *structurePlanner) pgIndex(o, t *Entry, d structure.Rule) structure.Rule {
	if d.Filter {
		o.refuse("filtered_index")
	}
	if d.Method != "btree" || len(d.Keys) == 0 || len(d.Keys) > 16 || len(d.Include) > 0 || d.IgnoreDuplicate ||
		d.Kind == structure.Unique && !d.Unique || d.Unique && d.Nulls != structure.NotDistinct && d.Nulls != structure.Distinct {
		o.refuse("unsupported_index_semantics")
	}
	nullable, allNullable := false, true
	d.Keys = slices.Clone(d.Keys)
	for i, k := range d.Keys {
		c, name, ok := column(t, k.Name)
		d.Keys[i].Name = name
		allNullable = allNullable && c.Nullable
		if !ok || !integer(c) {
			o.refuse("index_comparison_unverified")
		}
		if c.Collation != "" {
			o.refuse("collation_case_accent_or_padding_unverified")
		}
		if d.Kind == structure.Unique && k.Descending {
			o.refuse("descending_unique_constraint")
		}
		nullable = nullable || c.Nullable
	}
	if p.contract.Rules == PostgresDM8Rules {
		d.Method = "NORMAL"
		if d.Unique {
			was := d.Nulls
			d.Nulls = structure.AllNullDistinct
			if len(o.Reasons) == 0 {
				switch {
				case was == structure.NotDistinct && allNullable:
					p.change(o, 0, "accept_nulls", "duplicate_all_null_keys_allowed", d)
				case was == structure.Distinct && nullable && len(d.Keys) > 1:
					p.change(o, 0, "accept_nulls", "duplicate_partial_null_keys_rejected", d)
				}
			}
		}
		return d
	}
	if d.Unique && d.Nulls == structure.NotDistinct {
		d.Nulls = structure.Distinct
		if nullable && len(o.Reasons) == 0 {
			p.change(o, 0, "accept_nulls", "duplicate_keys_with_any_null_component_allowed", d)
		}
	}
	return d
}

func pgCounter(o *Entry) *Counter {
	g := o.Generator
	if g == nil {
		o.refuse("generator_definition_required")
		return nil
	}
	start, ok := number(g.Start)
	lo, l := number(g.Minimum)
	hi, h := number(g.Maximum)
	inc, i := number(g.Increment)
	typ := catalog.Column{Type: g.Type}
	if !ok || !l || !h || lo >= hi || !validInteger(typ, lo) || !validInteger(typ, hi) || start < lo || start > hi ||
		g.CacheSize == nil || *g.CacheSize <= 0 || g.Cached != (*g.CacheSize > 1) || len(o.Features) > 0 || g.Column != 0 || g.NotForReplication {
		o.refuse("unsupported_sequence_domain")
	}
	if !i || inc <= 0 {
		o.refuse("generator_increment_unverified")
	}
	if g.Cycle {
		o.refuse("cyclic_sequence_unverified")
	}
	if slices.Contains(o.Features, "unverified_sequence_consumer") {
		o.refuse("unverified_sequence_consumer")
	}
	if len(o.Reasons) > 0 {
		return nil
	}
	return &Counter{Kind: "sequence", Rule: PostgresContinuation, Start: start, Increment: inc, Minimum: lo, Maximum: hi, Cached: g.Cached, CacheSize: *g.CacheSize}
}

func (p *structurePlanner) pgSequences(entries []Entry) {
	byID := make(map[string]*Entry, len(entries))
	for i := range entries {
		byID[entries[i].StableID] = &entries[i]
	}
	p.sequences = map[string]*Entry{}
	for i := range entries {
		o := &entries[i]
		if o.Kind != "sequence" || o.Decision == Excluded {
			continue
		}
		c := pgCounter(o)
		if c == nil {
			continue
		}
		for _, id := range o.Generator.Uses {
			if !bindSequence(o, byID[id], c, p.tables) {
				o.refuse("unverified_sequence_consumer")
			}
		}
		if owner := o.Generator.Owner; owner != nil {
			t := p.tables[[2]string{owner.Schema, owner.Table}]
			if owner.Internal || t == nil {
				o.refuse("identity_or_outside_sequence_owner")
			} else if _, name, ok := column(t, owner.Column); !ok {
				o.refuse("sequence_owner_column_required")
			} else {
				c.Owner = &catalog.SequenceOwner{Schema: p.contract.Target.Namespace, Table: t.PhysicalName(), Column: name}
			}
		}
		if p.contract.Rules == PostgresDM8Rules {
			c.Dialect = p.contract.Rules
			if c.Increment != 1 || c.Cached || c.Owner != nil || len(c.Bindings) > 1 || o.Generator.Type == "smallint" {
				o.refuse("unsupported_sequence_domain")
			} else if len(c.Bindings) == 1 {
				b := c.Bindings[0]
				if b.Type != o.Generator.Type {
					o.refuse("unverified_sequence_consumer")
				}
				c.TableID, c.Column = b.TableID, b.Column
			}
		}
		if len(o.Reasons) == 0 {
			o.Counter = c
			for _, id := range o.Generator.Uses {
				p.sequences[id] = o
			}
		}
	}
}

func (o Entry) SequenceOwnership() string {
	if o.Counter == nil || o.Counter.Owner == nil {
		return ""
	}
	a := o.Counter.Owner
	return "ALTER SEQUENCE " + o.TargetName + " OWNED BY " + quote(a.Schema) + "." + quote(a.Table) + "." + quote(a.Column) + ";\n"
}

// A reference is a quoted, schema-qualified regclass literal, not an SQL
// expression copied from the default. Both servers use standard strings.
func (l *Layout) postgresColumn(c catalog.Column, typ string) (string, bool) {
	if l == nil {
		return "", false
	}
	var found bool
	for _, it := range l.Items {
		d := it.Rule
		if d.Column != c.Name {
			continue
		}
		if found {
			return "", false
		}
		found = true
		switch d.Kind {
		case structure.Generated:
			expr, err := d.Expression.SQL()
			if err != nil || c.Generated == nil {
				return "", false
			}
			typ += " GENERATED ALWAYS AS (" + expr + ") STORED"
		case structure.Default:
			if seq := d.Sequence; seq != nil {
				ref := quote(seq.Schema) + "." + quote(seq.Name)
				typ += " DEFAULT nextval('" + strings.ReplaceAll(ref, "'", "''") + "'::regclass)"
			} else {
				expr, err := d.Expression.SQL()
				if err != nil {
					return "", false
				}
				typ += " DEFAULT (" + expr + ")"
			}
		default:
			return "", false
		}
	}
	for _, f := range c.Features {
		if f == "default" && found || f == "generated" && c.Generated != nil {
			continue
		}
		return "", false
	}
	return typ, found == slices.Contains(c.Features, "default") && (c.Generated != nil) == slices.Contains(c.Features, "generated")
}
