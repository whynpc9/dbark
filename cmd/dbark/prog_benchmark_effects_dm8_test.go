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
	if s == nil || s.Transaction != difftest.Open || s.Isolation != difftest.Reset || s.RolledBack ||
		s.DurableWrites || s.PartialWrites || !slices.Equal(s.Initial, s.Durable) ||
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
		if p.Mode != "inout" {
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
	if c.Kind != "procedure" || r == nil || len(r.Cases) == 0 || artifact.Decode(raw, &want) != nil || len(want) != len(r.Cases) {
		return "not_comparable"
	}
	different := false
	for _, k := range r.Cases {
		e, ok := want[k.Name]
		delete(want, k.Name)
		if !ok || len(k.Source) != difftest.Repetitions || len(k.Target) != difftest.Repetitions {
			return "not_comparable"
		}
		for _, o := range k.Source {
			if o.Kind != "procedure" || !e.matches(c.context, o.Effects) {
				return "not_comparable"
			}
		}
		for _, o := range k.Target {
			if o.Effects == nil || o.Kind != "procedure" && o.Kind != "error" {
				return "not_comparable"
			}
			if o.Kind != "procedure" || !reflect.DeepEqual(o.Effects, k.Source[0].Effects) {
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
