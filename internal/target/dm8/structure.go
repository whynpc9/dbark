//go:build dm8

package dm8

import (
	"context"
	"database/sql"
	"strings"

	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/verify"
)

type observations map[[2]string]structure.Rule

func (obs observations) add(name string, r structure.Rule) {
	key := [2]string{r.Kind, name}
	if _, exists := obs[key]; exists {
		r.Rejected = "duplicate_definition"
	}
	obs[key] = r
}

// Check the entire relation even when the engine claims a constraint is
// trusted. UNKNOWN passes a CHECK. MATCH SIMPLE skips a reference if any
// component is NULL. Only entirely NULL tuples escape DM8 uniqueness.
func (m *migration) validateRows(ctx context.Context, o plan.Entry, shape *verify.TargetShape) error {
	if o.Layout == nil {
		return nil
	}
	for i, it := range o.Layout.Items {
		d := it.Rule
		var query string
		switch d.Kind {
		case structure.Check:
			expr, err := d.Expression.Negated().SQL()
			if err != nil {
				return err
			}
			query = "SELECT COUNT(*) FROM " + o.TargetName + " WHERE " + expr
		case structure.Foreign:
			var nonNull, match []string
			r := d.Reference
			for j, k := range d.Keys {
				key := "C." + quoteColumn(k.Name)
				nonNull = append(nonNull, key+" IS NOT NULL")
				match = append(match, "P."+quoteColumn(r.Columns[j])+"="+key)
			}
			query = "SELECT COUNT(*) FROM " + o.TargetName + " C WHERE " + strings.Join(nonNull, " AND ") +
				" AND NOT EXISTS (SELECT 1 FROM " + quoteColumn(r.Schema) + "." + quoteColumn(r.Table) + " P WHERE " + strings.Join(match, " AND ") + ")"
		case structure.Unique, structure.Index:
			if !d.Unique {
				continue
			}
			var nonNull, keys []string
			for _, k := range d.Keys {
				key := quoteColumn(k.Name)
				nonNull = append(nonNull, key+" IS NOT NULL")
				keys = append(keys, key)
			}
			query = "SELECT COUNT(*) FROM (SELECT 1 FROM " + o.TargetName + " WHERE " + strings.Join(nonNull, " OR ") +
				" GROUP BY " + strings.Join(keys, ",") + " HAVING COUNT(*)>1) D"
		default:
			continue
		}
		var bad int64
		if err := m.control.QueryRowContext(ctx, query).Scan(&bad); err != nil {
			return err
		}
		if bad != 0 {
			shape.Members[i].Validated = false
			shape.Constraints = false
		}
	}
	return nil
}

// CHECKs have one USER_CONS_COLUMNS row per referenced column, with no
// position. Read their definition exactly once. Join the referenced key by
// position and owner so that swapped columns cannot match.
const constraintsSQL = `SELECT C.CONSTRAINT_NAME,C.CONSTRAINT_TYPE,C.SEARCH_CONDITION,C.STATUS,C.VALIDATED,
 C.DEFERRABLE,C.DEFERRED,K.COLUMN_NAME,K.POSITION,C.R_OWNER,R.TABLE_NAME,R.COLUMN_NAME,C.DELETE_RULE
 FROM USER_CONSTRAINTS C
 LEFT JOIN USER_CONS_COLUMNS K ON K.CONSTRAINT_NAME=C.CONSTRAINT_NAME AND K.TABLE_NAME=C.TABLE_NAME AND C.CONSTRAINT_TYPE<>'C'
 LEFT JOIN USER_CONS_COLUMNS R ON R.OWNER=C.R_OWNER AND R.CONSTRAINT_NAME=C.R_CONSTRAINT_NAME AND R.POSITION=K.POSITION
 WHERE C.TABLE_NAME=? ORDER BY C.CONSTRAINT_NAME,K.POSITION`

func (m *migration) constraints(ctx context.Context, table string, live *tableShape, obs observations, parse func(*structure.Rule, string)) error {
	rows, err := m.control.QueryContext(ctx, constraintsSQL, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	live.Active = true
	byName := map[string]*structure.Rule{}
	for rows.Next() {
		var name, kind, state, validated, deferrable, deferred string
		var expr, column, owner, parent, remote, action sql.NullString
		var pos sql.NullInt64
		if err := rows.Scan(&name, &kind, &expr, &state, &validated, &deferrable, &deferred, &column, &pos,
			&owner, &parent, &remote, &action); err != nil {
			return err
		}
		d := byName[name]
		if d == nil {
			d = &structure.Rule{Disabled: state != "ENABLED", Untrusted: validated != "VALIDATED",
				Deferrable: deferrable != "NOT DEFERRABLE", Deferred: deferred != "IMMEDIATE"}
			if d.Disabled || d.Untrusted || d.Deferrable || d.Deferred {
				live.Active = false
			}
			switch kind {
			case "P", "U":
				d.Kind, d.Unique, d.Nulls, d.Method = structure.Unique, true, structure.AllNullDistinct, "NORMAL"
				if kind == "P" {
					d.Kind = structure.Primary
				}
			case "R":
				d.Kind = structure.Foreign
				d.Reference = &structure.Reference{Schema: owner.String, Table: parent.String, Delete: action.String, Match: "SIMPLE"}
			case "C":
				if strings.HasSuffix(expr.String, " BETWEEN 0 AND 255") {
					live.Checks = append(live.Checks, expr.String)
					continue
				}
				d.Kind = structure.Check
				parse(d, expr.String)
			default:
				live.Active = false
				continue
			}
			byName[name] = d
		}
		if kind != "C" {
			if !column.Valid || pos.Int64 != int64(len(d.Keys)+1) {
				live.Active = false
			}
			d.Keys = append(d.Keys, structure.Key{Name: column.String})
			if d.Reference != nil {
				d.Reference.Columns = append(d.Reference.Columns, remote.String)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for name, d := range byName {
		switch d.Kind {
		case structure.Primary:
			for _, k := range d.Keys {
				live.Primary = append(live.Primary, k.Name)
			}
			live.Members = append(live.Members, d.Fingerprint())
			continue
		case structure.Foreign:
			var ddl string
			if err := m.control.QueryRowContext(ctx, `SELECT DBMS_METADATA.GET_DDL('CONSTRAINT',?) FROM DUAL`, name).Scan(&ddl); err != nil {
				return err
			}
			d.Reference.Update = updateAction(m.endpoint.user, table, name, *d, ddl)
		}
		obs.add(name, *d)
	}
	return nil
}

// USER_CONSTRAINTS only discloses DELETE_RULE. Match the complete token
// sequence returned by DBMS_METADATA against the closed set of legal DDL.
// A name containing "ON UPDATE" is a quoted token, never a clause. Catalog
// text is used only as evidence and never executed.
func updateAction(schema, table, name string, d structure.Rule, ddl string) string {
	r := d.Reference
	base := "ALTER TABLE " + structure.Quote(schema) + "." + structure.Quote(table) + " ADD CONSTRAINT " + structure.Quote(name) +
		" FOREIGN KEY(" + structure.KeySQL(d.Keys) + ") REFERENCES " + structure.Quote(r.Table) + "(" + structure.ColumnSQL(r.Columns) + ")"
	if r.Delete != "NO ACTION" {
		base += " ON DELETE " + r.Delete
	}
	ending := " ENABLE;"
	if d.Disabled {
		ending = " DISABLE;"
	}
	digest := func(s string) string {
		return sqlsyntax.TokenDigest(sqlsyntax.Source{Dialect: sqlsyntax.SQLServer, SQL: s})
	}
	observed := digest(ddl)
	for _, action := range []string{"NO ACTION", "CASCADE", "SET NULL", "SET DEFAULT"} {
		candidate := base
		if action != "NO ACTION" {
			candidate += " ON UPDATE " + action
		}
		if digest(candidate+ending) == observed {
			return action
		}
	}
	return "unverified"
}

func (m *migration) indexes(ctx context.Context, table string, obs observations) error {
	rows, err := m.control.QueryContext(ctx, `SELECT I.INDEX_NAME,I.INDEX_TYPE,I.UNIQUENESS,I.STATUS,I.VISIBILITY,
		C.COLUMN_POSITION,C.COLUMN_NAME,C.DESCEND FROM USER_INDEXES I
		LEFT JOIN USER_IND_COLUMNS C ON I.INDEX_NAME=C.INDEX_NAME AND I.TABLE_NAME=C.TABLE_NAME
		WHERE I.TABLE_NAME=? AND I.GENERATED<>'Y' ORDER BY I.INDEX_NAME,C.COLUMN_POSITION`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, method, unique, state, visibility string
		var pos sql.NullInt64
		var col, order sql.NullString
		if err := rows.Scan(&name, &method, &unique, &state, &visibility, &pos, &col, &order); err != nil {
			return err
		}
		key := [2]string{structure.Index, name}
		d := obs[key]
		d.Kind, d.Method, d.Disabled = structure.Index, method, state != "VALID" || visibility != "VISIBLE"
		if unique == "UNIQUE" {
			d.Unique, d.Nulls = true, structure.AllNullDistinct
		}
		if unique != "UNIQUE" && unique != "NONUNIQUE" || pos.Int64 != int64(len(d.Keys)+1) || !col.Valid ||
			order.String != "ASC" && order.String != "DESC" {
			d.Rejected = "unknown_index_key"
		}
		d.Keys = append(d.Keys, structure.Key{Name: col.String, Descending: order.String == "DESC"})
		obs[key] = d
	}
	return rows.Err()
}
