// Package readonly admits individual, approved calls on the inspected source.
// It has no fixture setup, writable connection fallback or arbitrary SQL API.
package readonly

import (
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/value"
)

// Rules covers the accepted programs, dependency proof and execution policy.
const Rules = "prog_readonly_v1"

var (
	ErrImpure     = errors.New("cannot prove that the function and everything it calls are pure")
	ErrApproval   = errors.New("production read-only execution needs a current approval for this object and these inputs")
	ErrProtection = errors.New("cannot verify the source identity, current definitions or enforced read-only transaction")
	ErrSuite      = errors.New("production read-only tests require valid single-value calls without fixtures")
)

func digest(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }

// A graph is deliberately smaller than an inventory. Include all reachable
// definitions and bindings, but never authorize a second entry point.
type graph struct {
	Source      catalog.Source
	Environment inventory.Environment
	Root        string
	Objects     []inventory.Object
}

func closure(inv inventory.Inventory, id string) (graph, error) {
	g := graph{Source: inv.Source, Environment: inv.Environment, Root: id}
	if inv.FormatVersion != inventory.FormatVersion || !inv.Complete || len(inv.Gaps) != 0 ||
		!digest(inv.InventoryHash) || !digest(inv.Source.ServerFingerprint) || inv.Source.Database == "" || inv.Source.ProductVersion == "" {
		return g, ErrImpure
	}
	// Visiting the same object via two paths is fine. A cycle is not proof.
	active, seen := map[string]bool{}, map[string]bool{}
	var visit func(string) bool
	visit = func(id string) bool {
		if active[id] || len(active) >= 64 {
			return false
		}
		if seen[id] {
			return true
		}
		o, ok := inv.Find(id)
		if !ok || id != o.Key().ID(inv.Source) || !candidate(inv.Source.Kind, o) {
			return false
		}
		active[id] = true
		for _, d := range o.Dependencies {
			if d.State != inventory.Resolved || !d.Catalog || !d.Parsed || d.Server != "" || d.Database != "" ||
				!slices.Equal(d.Uses, []string{"execute"}) || !digest(d.StableID) {
				return false
			}
			target, ok := inv.Find(d.StableID)
			if !ok || target.Schema != d.Schema || target.Name != d.Name || target.NativeKind != d.Kind || !visit(d.StableID) {
				return false
			}
		}
		delete(active, id)
		seen[id] = true
		g.Objects = append(g.Objects, o)
		return true
	}
	if !visit(id) {
		return g, ErrImpure
	}
	slices.SortFunc(g.Objects, func(a, b inventory.Object) int { return strings.Compare(a.StableID, b.StableID) })
	return g, nil
}

// No table, view, sequence, synonym, extension, dynamic code or method enters
// this subset. A new fingerprint feature needs an explicit policy decision.
func candidate(kind string, o inventory.Object) bool {
	f := o.Fingerprint
	if o.Schema == "" || o.Name == "" || o.Parent != "" || o.QualifiedName == "" ||
		o.Definition.State != inventory.Readable || !digest(o.Definition.SHA256) || o.Definition.Bytes <= 0 ||
		o.Signature == nil || o.Signature.Parameters == nil || o.Volatility == nil || o.Security == nil ||
		o.Security.ExecuteAs != "caller" || o.Trigger != nil || o.Job != nil || o.Dependencies == nil ||
		!f.Complete || f.OutlineStatus != outline.Complete || f.OutlineVersion != outline.FormatVersion ||
		len(f.Problems) != 0 || f.Features == nil || f.ResultSets != 0 {
		return false
	}
	for i, p := range o.Signature.Parameters {
		if p.Mode != "in" || p.Ordinal != i+1 || !simple(p) {
			return false
		}
	}
	switch o.Kind {
	case inventory.ScalarFunction:
		if o.Signature.Returns == nil || !simple(*o.Signature.Returns) || len(o.Signature.Columns) != 0 {
			return false
		}
	case inventory.InlineTableFunction:
		if o.Signature.Returns != nil || len(o.Signature.Columns) == 0 {
			return false
		}
		for _, p := range o.Signature.Columns {
			if !simple(p) {
				return false
			}
		}
	default:
		return false
	}
	switch kind {
	case source.SQLServer:
		return o.Language == "tsql" && o.Session != nil && o.Session.QuotedIdentifier && o.Session.AnsiNulls &&
			(o.Kind == inventory.ScalarFunction && o.NativeKind == "sql_scalar_function" ||
				o.Kind == inventory.InlineTableFunction && o.NativeKind == "sql_inline_table_valued_function") &&
			(len(f.Features) == 0 || slices.Equal(f.Features, []string{"schema_bound"}))
	case source.Postgres:
		return o.Kind == inventory.ScalarFunction && o.NativeKind == "routine" && (o.Language == "sql" || o.Language == "plpgsql") &&
			(o.Volatility.Declared == "immutable" || o.Volatility.Declared == "stable") && len(f.Features) == 0
	}
	return false
}

func simple(p inventory.Parameter) bool {
	_, err := value.Describe(p.Column())
	return err == nil && p.UserType == "" && !p.TableType && !p.ReadOnly
}

func (g graph) hash() (string, error) {
	return artifact.Hash(g)
}
