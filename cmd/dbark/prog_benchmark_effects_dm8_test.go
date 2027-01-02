//go:build dm8

package main_test

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"slices"
	"strconv"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/testkit/progbench"
	"github.com/whynpc9/dbark/internal/value"
)

// These hand-computed answers for the integer fixtures are independent of
// source and target SQL. Encode only to compare with the CLI's private
// observations. "null" preserves SQL NULL without admitting JSON null.
type expectedEffects struct {
	Error    string                `json:"error,omitempty"`
	Tx       string                `json:"transaction,omitempty"`
	Affected []int64               `json:"affected,omitempty"`
	Out      []string              `json:"out,omitempty"`
	RowCount *int64                `json:"rowcount,omitempty"`
	Columns  []string              `json:"columns,omitempty"`
	Rows     [][]string            `json:"rows,omitempty"`
	Tables   map[string][][]string `json:"tables,omitempty"`
}

func intValues(fields []string) ([]any, error) {
	row := make([]any, len(fields))
	for i, s := range fields {
		if s != "null" {
			n, err := strconv.ParseInt(s, 10, 32)
			if err != nil {
				return nil, err
			}
			row[i] = n
		}
	}
	return row, nil
}

// In this corpus there is at most one ordered result set. Its schema and
// row order matter, including when no rows are returned.
func (e expectedEffects) ordered() (difftest.Digest, error) {
	var columns []catalog.Column
	for _, name := range e.Columns {
		columns = append(columns, catalog.Column{Name: name, Type: "int", Nullable: true})
	}
	enc, err := value.New("prog_result_set", difftest.Rules, columns)
	if err != nil {
		return difftest.Digest{}, err
	}
	h := sha256.New()
	h.Write([]byte("dbark-prog-ordered-v1"))
	h.Write(enc.Schema[:])
	for _, fields := range e.Rows {
		row, err := intValues(fields)
		if err != nil {
			return difftest.Digest{}, err
		}
		hashed, err := enc.RowHash(row)
		if err != nil {
			return difftest.Digest{}, err
		}
		h.Write(hashed[:])
	}
	return difftest.Digest{Schema: hex.EncodeToString(enc.Schema[:]), Count: int64(len(e.Rows)), Hash: hex.EncodeToString(h.Sum(nil))}, nil
}

func (e expectedEffects) matches(ctx progctx.Context, s *difftest.EffectSummary) bool {
	tx := difftest.Open
	if e.Error != "" {
		if !slices.Contains([]string{difftest.Overflow, difftest.Constraint}, e.Error) || e.Tx != difftest.RolledBack ||
			len(e.Out)+len(e.Columns)+len(e.Rows) != 0 || e.RowCount != nil {
			return false
		}
		tx = e.Tx
	} else if e.Tx != "" {
		return false
	}
	if s == nil || s.Transaction != tx || s.Isolation != difftest.Reset || s.RolledBack != (tx == difftest.RolledBack) ||
		s.DurableWrites || s.PartialWrites || !slices.Equal(s.Initial, s.Durable) ||
		!slices.Equal(e.Affected, s.Affected) ||
		!reflect.DeepEqual(e.RowCount, s.RowCount) || len(e.Out) != len(s.Out) ||
		len(e.Tables) != len(ctx.Relations) || len(s.Tables) != len(e.Tables) || len(s.Initial) != len(e.Tables) {
		return false
	}
	out, err := intValues(e.Out)
	if err != nil {
		return false
	}
	i := 0
	for _, p := range ctx.Target.Parameters {
		if p.Mode != "inout" || e.Error != "" {
			continue
		}
		if i >= len(out) || p.SourceType != "int" {
			return false
		}
		enc, err := value.New("prog_value", difftest.Rules, []catalog.Column{{Name: p.Source, Type: "int", Nullable: true}})
		if err != nil {
			return false
		}
		hash, err := enc.RowHash([]any{out[i]})
		if err != nil || hex.EncodeToString(hash[:]) != s.Out[i] {
			return false
		}
		i++
	}
	if i != len(out) {
		return false
	}
	if len(e.Columns) > 0 {
		d, err := e.ordered()
		if err != nil || len(s.Sets) != 1 || d != s.Sets[0] {
			return false
		}
	} else if len(s.Sets) > 0 || len(e.Rows) > 0 {
		return false
	}
	for i, rel := range ctx.Relations {
		rows, ok := e.Tables[rel.Name]
		if !ok {
			return false
		}
		table := difftest.Table{StableID: rel.StableID}
		for _, col := range rel.Columns {
			if col.SourceType != "int" {
				return false
			}
			table.Columns = append(table.Columns, difftest.Field{Column: catalog.Column{Name: col.Source, Type: "int", Nullable: col.Nullable}})
		}
		d, err := difftest.TableDigest(table, int64(len(rows)), func(add func([]any) error) error {
			for _, fields := range rows {
				row, err := intValues(fields)
				if err != nil {
					return err
				}
				if err = add(row); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil || d != s.Tables[i] {
			return false
		}
	}
	return true
}

func (c dmChallenge) oracle(g progbench.Gate, r *difftest.Report) string {
	raw := c.files["reference/expected.json"]
	if c.Kind == "function" {
		return progbench.Oracle(g, r, raw)
	}
	var want map[string]expectedEffects
	if r == nil || len(r.Cases) == 0 || artifact.Decode(raw, &want) != nil || len(want) != len(r.Cases) ||
		(c.Kind == "trigger") != (r.Trigger != nil) {
		return "not_comparable"
	}
	ctx := c.context
	if tr := r.Trigger; tr != nil {
		if !tr.Valid() || tr.TableID != c.TableID || len(tr.Tables) != len(ctx.Relations) {
			return "not_comparable"
		}
		// The report records physical table order. Resolve each identity in
		// the captured context before comparing the hand-computed digests.
		ctx.Relations = nil
		for _, id := range tr.Tables {
			idx := slices.IndexFunc(c.context.Relations, func(rel progctx.Relation) bool { return rel.StableID == id })
			if idx < 0 {
				return "not_comparable"
			}
			ctx.Relations = append(ctx.Relations, c.context.Relations[idx])
		}
	}
	different := false
	for _, k := range r.Cases {
		e, ok := want[k.Name]
		delete(want, k.Name)
		if !ok || len(k.Source) != difftest.Repetitions || len(k.Target) != difftest.Repetitions ||
			(len(e.Affected) > 0) != (c.Kind == "trigger") {
			return "not_comparable"
		}
		kind := c.Kind
		if e.Error != "" {
			kind = "error"
		}
		for _, o := range k.Source {
			if o.Kind != kind || o.Category != e.Error || !e.matches(ctx, o.Effects) {
				return "not_comparable"
			}
		}
		for _, o := range k.Target {
			if o.Effects == nil || o.Kind != c.Kind && o.Kind != "error" {
				return "not_comparable"
			}
			if o.Kind != kind || o.Category != e.Error || !reflect.DeepEqual(o.Effects, k.Source[0].Effects) {
				different = true
			}
		}
	}
	if different || g.Different != 0 {
		return "differ"
	}
	if !g.Tested() {
		return "not_comparable"
	}
	return "equal"
}
