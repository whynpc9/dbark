//go:build oceanbase

package oceanbase

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/value"
)

func TestUnconfirmedTable(t *testing.T) {
	o := plan.Entry{
		Object:   catalog.Object{Name: "items", Structure: catalog.Structure{PrimaryKey: []string{"id"}, Columns: []catalog.Column{{Name: "id"}, {Name: "active", Nullable: true}}}},
		Mappings: []plan.Mapping{{Target: "INT"}, {Target: "TINYINT(1)", Canonical: value.Type{Kind: "bool"}}},
		Layout:   &plan.Layout{},
	}
	ddl := `CREATE TABLE "items" (
"id" int(11) NOT NULL
"active" tinyint(1) DEFAULT NULL
PRIMARY KEY ("id")
CONSTRAINT "items_check_1" CHECK ((` + "`active`" + ` in (0,1)))
) COMMENT = 'dbk_marker'`
	if !matchesTable(o, relation{Definition: ddl}) {
		t.Fatal("canonical table not recognized")
	}
	for _, change := range [][2]string{
		{"NOT NULL", "NOT NULL DEFAULT '0'"}, {"int(11)", "bigint(20)"}, {"DEFAULT NULL", "NOT NULL"},
		{"0,1", "0,2"}, {"PRIMARY KEY (\"id\")", "PRIMARY KEY (\"active\")"}, {"PRIMARY KEY", "\"other\" int(11) DEFAULT NULL\nPRIMARY KEY"},
	} {
		if matchesTable(o, relation{Definition: strings.Replace(ddl, change[0], change[1], 1)}) {
			t.Fatal("accepted changed table", change)
		}
	}
	if matchesTable(o, relation{Definition: ddl, Indexes: map[string]physical{"shadow": {OID: 71}}}) {
		t.Fatal("accepted unexpected index")
	}
}

func TestUnconfirmedView(t *testing.T) {
	d := step{
		token: "dbk_marker", name: "positive", namespace: "sales",
		entry: plan.Entry{Names: &plan.NameMap{Columns: []plan.ColumnName{{Name: "id"}}}},
		query: `SELECT "a"."id" AS "id" FROM "sales"."items" AS "a" INNER JOIN "sales"."orders" AS "b" ON ("a"."id" = "b"."item") WHERE ("b"."qty" != 0)`,
	}
	ddl := `CREATE VIEW "positive" AS select "dbk_marker"."id" AS "id" from (select "sales"."a"."id" AS "id" from ("sales"."items" "a" join "sales"."orders" "b" on (("a"."id" = "b"."item"))) where ("b"."qty" <> 0)) "dbk_marker"`
	if !d.matchesView(ddl) {
		t.Fatal("equivalent native definition not recognized")
	}
	for _, change := range [][2]string{
		{"dbk_marker", "another"}, {`"sales"."a"`, `"other"."a"`}, {`"a"."id" AS`, `"b"."id" AS`},
		{`"orders"`, `"unexpected"`}, {" join ", " left join "}, {`"item"`, `"id"`}, {"<> 0", "= 0"}, {"<> 0", "<> 1"},
		{"where (", "where (" + "1=1 OR "}, {"where", "union select"},
	} {
		if d.matchesView(strings.Replace(ddl, change[0], change[1], 1)) {
			t.Fatal("accepted changed view", change)
		}
	}
}
