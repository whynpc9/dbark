package twin

import (
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

var ErrTrigger = errors.New("this trigger is outside the isolated DML test subset")

// CheckTrigger checks each trigger in the firing chain, including branches
// that the cases never reach. A read from a transition table is local only
// in that trigger. A qualified name is always a real relation.
func CheckTrigger(inv inventory.Inventory, o inventory.Object, q *outline.Outline, src []byte) error {
	if !inv.Complete || len(inv.TriggerBlockers(o)) != 0 || o.StableID != o.Key().ID(inv.Source) ||
		o.Definition.State != inventory.Readable || !o.Fingerprint.Complete || o.Session == nil || o.Security == nil ||
		o.Security.ExecuteAs != "caller" || o.Language != "tsql" || q == nil || q.Status != outline.Complete ||
		q.Object.Kind != inventory.Trigger || q.Object.Language != "tsql" || q.SourceSHA256 != o.Definition.SHA256 ||
		artifact.SHA256(src) != q.SourceSHA256 || len(q.Dynamic) != 0 {
		return ErrTrigger
	}
	parent, _ := inv.TriggerParent(o)
	events := slices.Clone(q.Object.Events)
	slices.Sort(events)
	if !slices.Equal(q.Object.Name, []string{o.Schema, o.Name}) || !slices.Equal(q.Object.On, []string{parent.Schema, parent.Name}) ||
		q.Object.Timing != o.Trigger.Timing || !slices.Equal(events, o.Trigger.Events) {
		return ErrTrigger
	}
	for _, f := range o.Fingerprint.Features {
		switch f {
		case "writes", "instead_of", "raise", "row_count", "update_columns":
		default:
			return ErrTrigger
		}
	}
	for _, d := range o.Dependencies {
		if d.State != inventory.Resolved || !d.Catalog || !d.Parsed || d.Kind != "table" || d.StableID == "" || d.Database != "" || d.Server != "" ||
			len(d.Uses) == 0 || slices.ContainsFunc(d.Uses, func(s string) bool { return s != "read" && s != "write" }) {
			return ErrTrigger
		}
	}
	for _, a := range q.Accesses {
		if a.Kind == "transition_table" && a.Mode == "read" && len(a.Name) == 1 && (strings.EqualFold(a.Name[0], "inserted") || strings.EqualFold(a.Name[0], "deleted")) {
			continue
		}
		if a.Kind != "relation" || len(a.Name) != 2 || !slices.ContainsFunc(o.Dependencies, func(d inventory.Dependency) bool {
			return a.Name[0] == d.Schema && a.Name[1] == d.Name && slices.Contains(d.Uses, a.Mode)
		}) {
			return ErrTrigger
		}
	}
	for _, call := range q.Calls {
		if call.Resolution != outline.Builtin || call.Kind != "function" || len(call.Name) != 1 {
			return ErrTrigger
		}
		switch strings.ToLower(call.Name[0]) {
		case "abs", "isnull", "nullif", "coalesce", "len", "datalength", "lower", "upper", "substring", "cast", "convert", "sum", "count", "count_big", "min", "max", "round", "update":
		default:
			return ErrTrigger
		}
	}
	mode := sqlsyntax.Modes{QuotedIdentifierOff: !o.Session.QuotedIdentifier}
	for _, tok := range sqlsyntax.Tokens(sqlsyntax.SQLServer, string(src), mode) {
		if tok.Kind == sqlsyntax.TokenBad || tok.Kind == sqlsyntax.TokenVariable && strings.HasPrefix(tok.Text, "@@") && !strings.EqualFold(tok.Text, "@@rowcount") {
			return ErrTrigger
		}
	}
	for _, stmt := range q.Statements {
		switch stmt.Kind {
		case "block", "if", "insert", "update", "delete":
		case "set_option", "return", "raise":
			if stmt.At.Start < 0 || stmt.At.End > len(src) || stmt.At.End <= stmt.At.Start {
				return ErrTrigger
			}
			part := sqlsyntax.Tokens(sqlsyntax.SQLServer, string(src[stmt.At.Start:stmt.At.End]), mode)
			if len(part) > 0 && part[len(part)-1].Key == ";" {
				part = part[:len(part)-1]
			}
			switch {
			case len(part) == 3 && part[0].Key == "SET" && part[1].Key == "NOCOUNT" && part[2].Key == "ON":
			case len(part) == 1 && part[0].Key == "RETURN":
			case len(part) > 0 && part[0].Key == "THROW":
			default:
				return ErrTrigger
			}
		default:
			return ErrTrigger
		}
	}
	return nil
}
