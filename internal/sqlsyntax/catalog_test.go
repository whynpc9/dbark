package sqlsyntax_test

import (
	"os"
	"testing"

	"github.com/whynpc9/dbark/internal/testkit"
)

// Reproduce the catalog samples using only the fixed, disposable setup scripts.
// Corpus SQL itself is never submitted to a database.
func TestCatalog(t *testing.T) {
	want := make(map[string]string)
	for _, c := range corpus(t) {
		if c.Catalog {
			want[c.ID] = c.SQL
		}
	}
	for _, dialect := range []string{"sqlserver", "postgresql"} {
		t.Run(dialect, func(t *testing.T) {
			t.Parallel()
			db := testkit.StartDatabase(t, dialect)
			setup, err := os.ReadFile("testdata/" + dialect + ".sql")
			if err != nil {
				t.Fatal(err)
			}
			db.SQL(t, string(setup))
			for _, name := range []string{"v_totals", "v_detail", "v_rank", "v_udf", "v_cte", "v_conditional", "default", "generated", "check", "sign_test"} {
				id := dialect + "_" + name
				got := db.SQL(t, catalogSQL(dialect, name))
				if got == "" || got != want[id] {
					t.Errorf("%s catalog definition changed, re-evaluate the sample: %q", id, got)
				}
			}
		})
	}
}

func catalogSQL(dialect, name string) string {
	if dialect == "sqlserver" {
		switch name {
		case "default":
			return "SELECT definition FROM sys.default_constraints WHERE parent_object_id=OBJECT_ID('dbo.orders') AND name='df_qty';"
		case "generated", "sign_test":
			if name == "generated" {
				name = "total"
			}
			return "SELECT definition FROM sys.computed_columns WHERE object_id=OBJECT_ID('dbo.orders') AND name='" + name + "';"
		case "check":
			return "SELECT definition FROM sys.check_constraints WHERE parent_object_id=OBJECT_ID('dbo.orders') AND name='ck_amount';"
		default:
			return "SELECT CAST(OBJECT_DEFINITION(OBJECT_ID('dbo." + name + "')) AS nvarchar(1000));"
		}
	}
	switch name {
	case "default", "generated", "sign_test":
		column := name
		if name == "default" {
			column = "qty"
		}
		if name == "generated" {
			column = "total"
		}
		return "SELECT pg_get_expr(d.adbin,d.adrelid) FROM pg_attrdef d JOIN pg_attribute a ON d.adrelid=a.attrelid AND d.adnum=a.attnum WHERE d.adrelid='public.orders'::regclass AND a.attname='" + column + "';"
	case "check":
		return "SELECT pg_get_expr(conbin,conrelid) FROM pg_constraint WHERE conrelid='public.orders'::regclass AND conname='ck_amount';"
	default:
		return "SELECT pg_get_viewdef('public." + name + "'::regclass, true);"
	}
}
