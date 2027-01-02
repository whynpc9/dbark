package plan

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// The measured native-mode DM8 profile preserves quoted spelling. Compare
// additional folded keys conservatively, but never rewrite a user's spelling
// or normalize data values.
const identifierBytes = 128

type NameMap struct {
	Name      string       `json:"name"`
	Shortened bool         `json:"shortened"`
	Columns   []ColumnName `json:"columns,omitempty"`
}

type ColumnName struct {
	Ordinal   int    `json:"ordinal"`
	Name      string `json:"name"`
	Shortened bool   `json:"shortened"`
}

func fold(s string) string {
	return norm.NFKC.String(cases.Fold().String(norm.NFKC.String(s)))
}

// Include the entire candidate. Two names sharing a truncated prefix must
// not acquire the same suffix. A real conflict with a preserved name still
// blocks both objects in the second collision pass.
func shorten(s string) (string, bool) {
	return shortenTo(s, identifierBytes)
}

func shortenTo(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	suffix := "_" + artifact.SHA256([]byte(s))[:16]
	n := limit - len(suffix)
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + suffix, true
}

func forbiddenColumn(s string) bool {
	switch fold(s) {
	case "rowid", "trxid", "versions_starttime", "versions_endtime", "versions_starttrxid", "versions_endtrxid", "versions_operation":
		return true
	}
	return false
}

func forbiddenObject(s string) bool {
	key := fold(s)
	if reserved(key) {
		return true
	}
	for _, suffix := range []string{"$alog", "$aux", "$daux", "$raux", "$rot", "$uaux"} {
		if strings.HasSuffix(key, suffix) {
			return true
		}
	}
	return false
}

// DM8 migrations use a dedicated account with the same name as its schema.
func ReservedDM8Namespace(name string) bool {
	switch strings.ToUpper(name) {
	case "SYS", "SYSDBA", "SYSAUDITOR", "SYSSSO", "SYSTEM":
		return true
	}
	return false
}

func validSpelling(s string) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
}

func (o *Entry) refuse(reason string) {
	if !slices.Contains(o.Reasons, reason) {
		o.Reasons = append(o.Reasons, reason)
	}
}

func (o *Entry) planNames(namespace, prefix string) {
	name := prefix + o.Name
	n := &NameMap{}
	n.Name, n.Shortened = shorten(name)
	o.Names = n
	o.TargetName = quote(namespace) + "." + quote(n.Name)
	if !identifier(namespace) || !validSpelling(namespace) || ReservedDM8Namespace(namespace) ||
		strings.ContainsAny(namespace, `:@?/\%`) || !identifier(n.Name) || !validSpelling(name) || forbiddenObject(n.Name) {
		o.refuse("target_identifier")
	}
	before, after := map[string]bool{}, map[string]bool{}
	for _, c := range o.Columns {
		to, short := shorten(c.Name)
		n.Columns = append(n.Columns, ColumnName{c.Ordinal, to, short})
		if !identifier(to) || !validSpelling(c.Name) || forbiddenColumn(to) {
			o.refuse(fmt.Sprintf("column_%d_identifier", c.Ordinal))
		}
		a, b := fold(c.Name), fold(to)
		if before[a] || after[b] {
			o.refuse("column_name_collision")
		}
		before[a], after[b] = true, true
	}
}

// Physical returns the target names and declarations for target-side rendering and
// metadata checks. Source scans and canonical schemas retain catalog names.
func (o Entry) Physical() catalog.Object {
	dst := o.Object
	if o.Names == nil {
		return dst
	}
	dst.Name = o.Names.Name
	dst.Columns = slices.Clone(o.Columns)
	dst.PrimaryKey = slices.Clone(o.PrimaryKey)
	for i, c := range dst.Columns {
		for j, pk := range o.PrimaryKey {
			if pk == c.Name {
				dst.PrimaryKey[j] = o.Names.Columns[i].Name
			}
		}
		dst.Columns[i].Name = o.Names.Columns[i].Name
	}
	return o.targetDeclarations(dst)
}

func (o Entry) PhysicalName() string {
	if o.Names != nil {
		return o.Names.Name
	}
	return o.Name
}

// A binding records the catalog identity and the exact quoted destination.
// Unsupported SQL can be reviewed without ever generating executable DDL.
type Binding struct {
	catalog.Dependency
	Status string `json:"status"`
	Target string `json:"target,omitempty"`
	Column string `json:"column,omitempty"`
}

func (c Contract) bindReferences(objects []Entry) {
	calls := c.calls(objects)
	byID := make(map[string]*Entry, len(objects))
	for i := range objects {
		byID[objects[i].StableID] = &objects[i]
	}
	for i := range objects {
		o := &objects[i]
		for _, dep := range o.Dependencies {
			b := Binding{Dependency: dep, Status: "mapped"}
			dst := byID[dep.ObjectID]
			switch {
			case o.Kind == "sql_trigger" && dep == (catalog.Dependency{Kind: catalog.TriggerTransition}):
				b.Status = "trigger_local"
			case dep.ObjectID == "" || dep.Kind == catalog.AmbiguousFunction:
				b.Status = "unresolved"
			case dst == nil:
				b.Status = "outside_scope"
			case c.FormatVersion == PrereqVersion && dst.Kind == scalarFunction && o.Decision != Excluded:
				c.bindFunction(o, dst, &b, calls)
			case dst.Decision == Excluded:
				b.Status = "excluded"
			default:
				b.Target = dst.TargetName
				if dep.TargetColumn != 0 {
					for _, col := range dst.Names.Columns {
						if col.Ordinal == dep.TargetColumn {
							b.Column = quote(col.Name)
							break
						}
					}
					if b.Column == "" {
						b.Status = "unresolved"
					}
				}
			}
			if b.Status != "mapped" && b.Status != prerequisite && o.Decision != Excluded {
				o.refuse(b.Status + "_dependency")
			}
			o.Bindings = append(o.Bindings, b)
		}
	}
}
