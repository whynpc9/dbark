package lint

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

func TestTriggerGrammar(t *testing.T) {
	in := fixture(t)
	in.Context.Target = progctx.Target{Kind: inventory.Trigger, Name: "tr"}
	in.Context.Source.Trigger = &inventory.TriggerInfo{TableID: "host", Timing: "after", Level: "statement", Events: []string{"update"}}
	host := &in.Context.Relations[0]
	host.StableID, host.Kind, host.Uses = "host", "table", []string{"trigger_on"}
	in.Context.Relations[1].Uses = []string{"write"}
	const prefix = `CREATE TRIGGER "tr" AFTER UPDATE ON "Orders" FOR EACH `
	const write = `INSERT INTO ITEMS (ID2,QTY) VALUES (:NEW."id",:OLD."amount");`
	for _, body := range []string{
		"ROW BEGIN " + write + " END;",
		`ROW WHEN (NEW."amount" <> OLD."amount") BEGIN ` + write + " END;",
		`ROW BEGIN IF :NEW."amount" <> :OLD."amount" OR (:NEW."amount" IS NULL AND :OLD."amount" IS NOT NULL) THEN ` + write + " END IF; END;",
		`STATEMENT BEGIN UPDATE ITEMS SET QTY=QTY+1 WHERE ID2=1; END;`,
		`ROW BEGIN IF :NEW."id"=0 THEN RAISE_APPLICATION_ERROR(-20001,'redacted'); END IF; END;`,
	} {
		if got := check(in, prefix+body); got != "" {
			t.Error(got)
		}
	}
	base := prefix + "ROW BEGIN " + write + " END;"
	for _, change := range [][3]string{
		{" AFTER ", " BEFORE ", "trigger_timing"},
		{" AFTER ", " INSTEAD OF ", "trigger_timing"},
		{"UPDATE", "UPDATE OF ID", "trigger_events"},
		{"UPDATE", "UPDATE OR INSERT", "trigger_events"},
		{"UPDATE", "DELETE", "trigger_events"},
		{"UPDATE", "UPDATE OR UPDATE", "trigger_events"},
		{`"Orders"`, "ITEMS", "trigger_host"},
		{`"Orders"`, `OTHER."Orders"`, "qualified_reference"},
		{"ROW", "STATEMENT", "trigger_transition"},
		{`:NEW."id"`, `:OLD."absent"`, "unknown_column"},
		{`:OLD."amount"`, `:BROKEN."id"`, "trigger_transition"},
		{`:NEW."id"`, `NEW."id"`, "qualified_reference"},
		{"ROW BEGIN", `ROW WHEN (:NEW."id"=0) BEGIN`, "trigger_transition"},
		{"CREATE", "CREATE OR REPLACE", "or_replace"},
		{"CREATE TRIGGER", "CREATE PROCEDURE", "object_kind"},
		{"END;", "END; DROP TABLE ITEMS;", "extra_statement"},
		{write, `UPDATE "Orders" SET "id"=0;`, "read_only_relation"},
		{write, "UPDATE OTHER.T SET ID=1;", "qualified_reference"},
		{write, `:NEW."id":=1;`, "unsupported_statement"},
		{write, "COMMIT;", "transaction_control"},
		{write, "ROLLBACK;", "transaction_control"},
		{write, "RETURN 1;", "trigger_return"},
		{write, "EXECUTE IMMEDIATE 'hidden';", "dynamic_sql"},
		{write, "SELECT QTY FROM ITEMS;", "result_set_in_function"},
		{write, "INSERT INTO ITEMS (ID2) SELECT ID FROM inserted;", "unknown_relation"},
	} {
		if got := check(in, strings.Replace(base, change[0], change[1], 1)); !strings.Contains(got, change[2]) {
			t.Errorf("%s wanted %s got %s", change[1], change[2], got)
		}
	}
	in.Context.Source.Trigger.Timing = "instead_of"
	host.Kind = "view"
	if got := check(in, strings.Replace(base, " AFTER ", " INSTEAD OF ", 1)); got != "" {
		t.Error(got)
	}
	in.Context.Source.Trigger.Events = []string{"insert"}
	for _, test := range []struct{ text, code string }{
		{`FOR EACH STATEMENT BEGIN NULL; END;`, "trigger_level"},
		{"FOR EACH ROW BEGIN " + write + " END;", "trigger_transition"},
		{`FOR EACH ROW BEGIN INSERT INTO ITEMS(ID2) VALUES(:NEW."id"); END;`, ""},
	} {
		if got := check(in, `CREATE TRIGGER "tr" INSTEAD OF INSERT ON "Orders" `+test.text); (got != "") != (test.code != "") || !strings.Contains(got, test.code) {
			t.Error(test.code, got)
		}
	}
}
