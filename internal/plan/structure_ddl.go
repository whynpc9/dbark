package plan

import (
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/structure"
)

type StructureStep struct {
	ID       string
	Name     string
	SQL      string
	Deferred bool
	Foreign  bool
	Index    bool
}

// A blocked draft may still preview independent tables. Omit the whole
// dependent chain if a referenced table cannot be rendered, including cycles.
func (c Contract) omittedTables() map[string]bool {
	if c.FormatVersion < StructureVersion || c.Executable {
		return nil
	}
	dependents := map[string][]string{}
	var todo []string
	for _, o := range c.Tables() {
		if o.Decision == Blocked || o.Decision == OverrideRequired || o.structurePending() {
			todo = append(todo, o.PhysicalName())
		}
		if o.Layout == nil {
			continue
		}
		for _, it := range o.Layout.Items {
			if r := it.Rule.Reference; r != nil {
				dependents[r.Table] = append(dependents[r.Table], o.PhysicalName())
			}
		}
	}
	omit := map[string]bool{}
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		if !omit[name] {
			omit[name] = true
			todo = append(todo, dependents[name]...)
		}
	}
	return omit
}

func (o Entry) StructureSteps() ([]StructureStep, error) {
	if o.Layout == nil {
		return nil, nil
	}
	var steps []StructureStep
	for _, it := range o.Layout.Items {
		d := it.Rule
		switch d.Kind {
		case structure.Index:
			if IsOceanBase(o.Layout.Rules) {
				continue // OceanBase creates indexes inline before loading any data.
			}
			create := "CREATE "
			if d.Unique {
				create += "UNIQUE "
			}
			stmt := create + "INDEX " + quote(it.Name) + " ON " + o.TargetName + " (" + structure.KeySQL(d.Keys) + ");\n"
			steps = append(steps, StructureStep{ID: it.ID, Name: it.Name, SQL: stmt, Deferred: o.Direct != nil, Index: true})
		case structure.Check, structure.Unique:
			if o.Direct == nil {
				continue
			}
			members, reasons := (&Layout{Items: []Item{it}}).table(nil)
			if len(members) != 1 || len(reasons) != 0 {
				return nil, artifact.ErrInvalid
			}
			stmt := "ALTER TABLE " + o.TargetName + " ADD " + strings.TrimSpace(members[0]) + ";\n"
			steps = append(steps, StructureStep{ID: it.ID, Name: it.Name, SQL: stmt, Deferred: true})
		case structure.Foreign:
			r := d.Reference
			if r == nil {
				return nil, artifact.ErrInvalid
			}
			stmt := "ALTER TABLE " + o.TargetName + " ADD CONSTRAINT " + quote(it.Name) + " FOREIGN KEY (" + structure.KeySQL(d.Keys) +
				") REFERENCES " + quote(r.Schema) + "." + quote(r.Table) + " (" + structure.ColumnSQL(r.Columns) + ")"
			for _, a := range []struct{ event, action string }{{"DELETE", r.Delete}, {"UPDATE", r.Update}} {
				switch a.action {
				case "CASCADE", "SET NULL":
					stmt += " ON " + a.event + " " + a.action
				case "NO ACTION":
				default:
					return nil, artifact.ErrInvalid
				}
			}
			steps = append(steps, StructureStep{ID: it.ID, Name: it.Name, SQL: stmt + ";\n", Deferred: true, Foreign: true})
		}
	}
	return steps, nil
}

func (l *Layout) column(c catalog.Column, typ string, identity bool) (string, bool) {
	if l == nil {
		return typ, len(c.Features) == 0
	}
	hasDefault := false
	for _, it := range l.Items {
		d := it.Rule
		if d.Column != c.Name {
			continue
		}
		var sql string
		if d.Kind == structure.Default && d.Sequence != nil {
			sql = d.Sequence.SQL()
		} else {
			var err error
			if sql, err = d.Expression.SQL(); err != nil {
				return "", false
			}
		}
		switch d.Kind {
		case structure.Default:
			if hasDefault {
				return "", false
			}
			hasDefault = true
			// Place DEFAULT before the intrinsic tinyint domain check.
			base, check, _ := strings.Cut(typ, " CHECK ")
			typ = base + " DEFAULT (" + sql + ")"
			if check != "" {
				typ += " CHECK " + check
			}
		case structure.Generated:
			typ += " GENERATED ALWAYS AS (" + sql + ") VIRTUAL"
		default:
			return "", false
		}
	}
	for _, flag := range c.Features {
		if flag == "identity" && identity || flag == "computed" && c.Generated != nil || flag == "default_or_rule" && hasDefault {
			continue
		}
		return "", false
	}
	return typ, true
}

func (l *Layout) table(features []string) ([]string, []string) {
	var members, reasons []string
	if l == nil {
		return nil, slices.Clone(features)
	}
	var secondary, dependent bool
	for _, it := range l.Items {
		d := it.Rule
		switch d.Kind {
		case structure.Unique:
			members = append(members, "    CONSTRAINT "+quote(it.Name)+" UNIQUE ("+structure.KeySQL(d.Keys)+")")
			secondary, dependent = true, true
		case structure.Check:
			expr, err := d.Expression.SQL()
			if err != nil {
				reasons = append(reasons, "unsupported_check")
				continue
			}
			members = append(members, "    CONSTRAINT "+quote(it.Name)+" CHECK ("+expr+")")
			dependent = true
		case structure.Index:
			secondary = true
		case structure.Default, structure.Foreign:
			dependent = true
		case structure.Generated:
		default:
			reasons = append(reasons, "unsupported_member_kind")
		}
	}
	for _, feature := range features {
		if feature == "secondary_index" && secondary || feature == "dependent_object" && dependent {
			continue
		}
		reasons = append(reasons, feature)
	}
	return members, reasons
}
