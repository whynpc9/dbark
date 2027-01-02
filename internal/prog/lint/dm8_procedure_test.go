package lint

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

func TestProcedureGrammar(t *testing.T) {
	in := fixture(t)
	target := &in.Context.Target
	target.Kind, target.Returns = inventory.Procedure, nil
	target.Parameters = append(target.Parameters, progctx.Argument{Name: "N", Type: "INT", Mode: "inout"})
	in.Context.Relations[0].Uses = []string{"read", "write"}
	header := dm8Header(*target)
	if header != `CREATE PROCEDURE "fn_total"("ID" INT, "N" IN OUT INT) AS` {
		t.Fatal(header)
	}
	for _, body := range []string{
		`UPDATE "Orders" SET "amount"="amount"+1 WHERE "id"=ID; N:=SQL%ROWCOUNT; SELECT "id" FROM "Orders" ORDER BY "id"; SELECT N AS COUNTED;`,
		`INSERT INTO "Orders" ("id", "amount") VALUES (ID, 0), (ID + 1, N); COMMIT; RETURN;`,
		`INSERT INTO "Orders" ("id") SELECT ID2 FROM ITEMS; DELETE FROM "Orders" WHERE "amount" IS NULL; ROLLBACK;`,
		`IF N=0 THEN RAISE_APPLICATION_ERROR(-20001,'private'); END IF; SELECT COUNT(*) INTO N FROM "Orders";`,
		`BEGIN N:=1/ID; EXCEPTION WHEN ZERO_DIVIDE THEN ROLLBACK; RAISE; END;`,
	} {
		if got := check(in, header+" BEGIN "+body+" END;"); got != "" {
			t.Errorf("unexpected findings: %s", got)
		}
	}
	for name, v := range map[string][2]string{
		"other schema":            {`DELETE FROM OTHER."Orders";`, "qualified_reference"},
		"other table":             {`INSERT INTO T ("id") VALUES(0);`, "unknown_relation"},
		"only read":               {`UPDATE ITEMS SET QTY=1;`, "read_only_relation"},
		"column":                  {`UPDATE "Orders" SET "not_here"=0;`, "unknown_column"},
		"duplicate":               {`UPDATE "Orders" SET "id"=0,"id"=1;`, "duplicate_name"},
		"insert arity":            {`INSERT INTO "Orders" ("id") VALUES(1,2);`, "column_count"},
		"query escape":            {`INSERT INTO "Orders" ("id") SELECT X FROM OTHER.T;`, "qualified_reference"},
		"where escape":            {`DELETE FROM "Orders" WHERE "id"=F(1);`, "unknown_function"},
		"unsupported transaction": {"ROLLBACK TO user_savepoint;", "syntax"},
		"dynamic":                 {"EXECUTE IMMEDIATE 'private';", "dynamic_sql"},
		"call":                    {"CALL action();", "forbidden_statement"},
		"ddl":                     {"DROP TABLE T;", "forbidden_statement"},
		"return value":            {"RETURN 2;", "syntax"},
		"handler":                 {"NULL; EXCEPTION WHEN OTHERS THEN NULL;", "hidden_error"},
	} {
		if got := check(in, header+" BEGIN "+v[0]+" END;"); !strings.Contains(got, v[1]) {
			t.Errorf("%s: %s", name, got)
		}
	}
	for _, dir := range []string{"IN", "OUT"} {
		if got := check(in, strings.Replace(header, "IN OUT", dir, 1)+" BEGIN NULL; END;"); !strings.Contains(got, "parameter_mode") {
			t.Error(dir, got)
		}
	}
	if got := check(in, header+" BEGIN NULL; END; /* harmless */ COMMIT;"); !strings.Contains(got, "extra_statement") {
		t.Error(got)
	}
}
