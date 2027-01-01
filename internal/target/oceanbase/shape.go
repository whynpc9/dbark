//go:build oceanbase

package oceanbase

import (
	"strconv"
	"strings"

	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/structure"
)

// SHOW CREATE uses MySQL display widths, expands nullable defaults and
// renders stored expressions with backticks even in ANSI_QUOTES mode.
func nativeType(typ string) string {
	typ = strings.ToLower(typ)
	switch typ {
	case "bigint":
		return "bigint(20)"
	case "int":
		return "int(11)"
	case "smallint":
		return "smallint(6)"
	case "tinyint unsigned":
		return "tinyint(3) unsigned"
	case "datetime(0)", "time(0)":
		return strings.TrimSuffix(typ, "(0)")
	}
	if strings.HasPrefix(typ, "varchar(") || typ == "longtext" {
		typ += " COLLATE utf8mb4_bin"
	}
	return typ
}

func matchesExpr(rule structure.Rule, expr string) bool {
	if strings.Contains(expr, `"`) {
		return false
	}
	got, why := structure.Parse(rule.Kind, strings.ReplaceAll(expr, "`", `"`))
	if why != "" {
		return false
	}
	actual, err := got.SQL()
	expected, e := rule.Expression.SQL()
	return err == nil && e == nil && actual == expected
}

// Check every column and member independently before anchoring the first
// native fingerprint. A marker alone survives ALTER in the INTENT window.
func matchesTable(o plan.Entry, r relation) bool {
	lines := strings.Split(r.Definition, "\n")
	obj := o.Physical()
	n := len(obj.Columns)
	if len(lines) < n+2 || n != len(o.Mappings) || o.Layout == nil || lines[0] != "CREATE TABLE "+quote(obj.Name)+" (" {
		return false
	}
	columns := map[string]structure.Rule{}
	checks := map[string]structure.Rule{}
	domains := map[string]bool{}
	members := map[string]bool{}
	keys := func(s string) string { return strings.ReplaceAll(s, `","`, `", "`) }
	if len(obj.PrimaryKey) > 0 {
		members["PRIMARY KEY ("+keys(structure.ColumnSQL(obj.PrimaryKey))+")"] = true
	}
	indexes := 0
	for _, item := range o.Layout.Items {
		d := item.Rule
		switch d.Kind {
		case structure.Default, structure.Generated:
			columns[d.Column] = d
		case structure.Check:
			checks[quote(item.Name)] = d
		case structure.Unique, structure.Index:
			if r.Indexes[item.Name].OID <= 0 {
				return false
			}
			indexes++
			prefix := "KEY "
			if d.Unique {
				prefix = "UNIQUE KEY "
			}
			members[prefix+quote(item.Name)+" ("+keys(structure.KeySQL(d.Keys))+") BLOCK_SIZE 16384 LOCAL"] = true
		case structure.Foreign: // reconciled separately after publication
		default:
			return false
		}
	}
	if indexes != len(r.Indexes) {
		return false
	}
	for i, c := range obj.Columns {
		if o.Mappings[i].Canonical.Kind == "bool" {
			domains["((`"+c.Name+"` in (0,1)))"] = true
		}
		rest, ok := strings.CutPrefix(lines[i+1], quote(c.Name)+" "+nativeType(o.Mappings[i].Target))
		if !ok {
			return false
		}
		d, defined := columns[c.Name]
		delete(columns, c.Name)
		if d.Kind == structure.Generated {
			rest, ok = strings.CutPrefix(rest, " GENERATED ALWAYS AS ")
			expr, suffix, end := strings.Cut(rest, " STORED")
			if !ok || !end || !matchesExpr(d, expr) {
				return false
			}
			rest = suffix
		}
		if !c.Nullable {
			rest, ok = strings.CutPrefix(rest, " NOT NULL")
			if !ok {
				return false
			}
		}
		want := ""
		switch {
		case d.Kind == structure.Default:
			if d.Expression == nil || d.Expression.Op != "integer" {
				return false
			}
			want = " DEFAULT '" + strconv.FormatInt(d.Expression.Integer, 10) + "'"
		case !defined && c.Nullable:
			want = " DEFAULT NULL"
		}
		if rest != want {
			return false
		}
	}
	for _, line := range lines[n+1 : len(lines)-1] {
		if members[line] {
			delete(members, line)
			continue
		}
		name, expr, ok := strings.Cut(line, " CHECK ")
		name, hasName := strings.CutPrefix(name, "CONSTRAINT ")
		if !ok || !hasName {
			return false
		}
		if domains[expr] {
			delete(domains, expr)
			continue
		}
		if rule, found := checks[name]; !found || !matchesExpr(rule, expr) {
			return false
		}
		delete(checks, name)
	}
	return len(members)+len(columns)+len(checks)+len(domains) == 0
}
