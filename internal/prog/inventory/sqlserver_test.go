package inventory

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

// The fixture has every object kind that a SQL Server source can hold, except
// CLR modules, which need an assembly.
func TestInspectSQLServerPrograms(t *testing.T) {
	db := testkit.StartDatabase(t, "sqlserver")
	fixture, err := os.ReadFile("testdata/sqlserver.sql")
	if err != nil {
		t.Fatal(err)
	}
	db.SQL(t, "CREATE DATABASE prog35\nGO\nCREATE DATABASE other35\nGO\nCREATE LOGIN reader35 WITH PASSWORD='"+db.Password+"'\nGO\nUSE prog35\nGO\n"+string(fixture))
	pool, err := source.Open(source.SQLServer, strings.Replace(db.DSN("reader35", db.Password), "database=master", "database=prog35", 1), db.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	read := func(schemas ...string) Result {
		t.Helper()
		r, err := Inspect(t.Context(), pool, "sqlserver", schemas)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := read(); r.Complete || !slices.Contains(r.Gaps, catalog.Gap{Scope: "prog35", Reason: "expression_dependencies_not_visible"}) {
		t.Fatal("unreadable dependency view not reported", r.Gaps)
	}
	db.SQL(t, "USE prog35\nGRANT SELECT ON sys.sql_expression_dependencies TO reader35")
	r := read()
	if want := []catalog.Gap{{Scope: "[dbo].[p_secret]", Reason: "encrypted_definition"}}; r.Complete || !slices.Equal(r.Gaps, want) {
		t.Fatal("gaps", r.Gaps)
	}
	if want := []catalog.Gap{{Scope: "msdb", Reason: "agent_jobs_not_visible"}}; !slices.Equal(r.NotInspected, want) {
		t.Fatal("not inspected", r.NotInspected)
	}
	objects := map[string]Object{}
	for _, o := range r.Objects {
		objects[o.QualifiedName] = o
	}
	for name, want := range map[string]struct {
		kind     string
		features string
	}{
		"[dbo].[fn_net]":      {ScalarFunction, "schema_bound"},
		"[dbo].[fn_total]":    {ScalarFunction, ""},
		"[dbo].[fn_rows]":     {InlineTableFunction, ""},
		"[dbo].[fn_list]":     {TableFunction, "loop,table_variable,user_defined_type,writes"},
		"[dbo].[p_dynamic]":   {Procedure, "dynamic_sql,execute_as"},
		"[dbo].[p_many]":      {Procedure, "multiple_result_sets,result_set,transaction_control"},
		"[dbo].[p_secret]":    {Procedure, ""},
		"[dbo].[p_remote]":    {Procedure, "cross_database,extended_procedure,result_set,session_state,synonym,system_object,temp_table"},
		"[dbo].[p_numbered]":  {Procedure, "numbered_procedure,result_set"},
		"[dbo].[tr_order]":    {Trigger, "writes"},
		"[dbo].[tr_instead]":  {Trigger, "disabled,instead_of,writes"},
		"[tr_ddl]":            {DDLTrigger, "print"},
		"[dbo].[syn_other]":   {Synonym, "cross_database"},
		"[sales].[fn_absent]": {ScalarFunction, ""},
	} {
		o, ok := objects[name]
		if got := strings.Join(o.Fingerprint.Features, ","); !ok || o.Kind != want.kind || got != want.features {
			t.Errorf("%s: %t %s %q, want %s %q", name, ok, o.Kind, got, want.kind, want.features)
		}
		delete(objects, name)
	}
	if len(objects) != 0 {
		t.Error("unexpected objects", len(objects))
	}
	find := func(name string) Object {
		i := slices.IndexFunc(r.Objects, func(o Object) bool { return o.QualifiedName == name })
		return r.Objects[i]
	}
	net := find("[dbo].[fn_net]")
	if s := net.Signature; len(s.Parameters) != 2 || s.Parameters[0].HasDefault || !s.Parameters[1].HasDefault || s.Parameters[1].Type != "decimal" ||
		s.Parameters[1].Precision != 5 || s.Returns == nil || s.Returns.Type != "money" || !net.Volatility.SchemaBound || !net.Volatility.Deterministic ||
		!net.Session.QuotedIdentifier || net.Security.ExecuteAs != "caller" {
		t.Errorf("fn_net: %+v %+v", *s, *net.Volatility)
	}
	if text, ok := r.Text(net.StableID); !ok || !strings.Contains(text, "fn_net") {
		t.Error("definition text missing")
	}
	if _, ok := r.Text(find("[dbo].[p_secret]").StableID); ok || find("[dbo].[p_secret]").Definition.State != Encrypted {
		t.Error("encrypted definition treated as readable")
	}
	deps := func(name string) string {
		var out []string
		for _, d := range find(name).Dependencies {
			s := d.Name + ":" + d.State
			if d.Disagrees() {
				s += ":disagrees"
			}
			out = append(out, s)
		}
		return strings.Join(out, ",")
	}
	for name, want := range map[string]string{
		"[dbo].[fn_total]":    "Orders:resolved,fn_net:resolved",
		"[dbo].[p_many]":      "Orders:resolved",
		"[dbo].[p_dynamic]":   "", // the table is only named inside the string
		"[dbo].[p_remote]":    "xp_msver:system,syn_other:resolved,t:external",
		"[dbo].[tr_order]":    "OrderLog:resolved",
		"[sales].[fn_absent]": "nowhere:missing",
	} {
		if got := deps(name); got != want {
			t.Errorf("%s: dependencies %q, want %q", name, got, want)
		}
	}
	if tr := find("[dbo].[tr_order]"); tr.Trigger == nil || tr.Trigger.Timing != "after" || strings.Join(tr.Trigger.Events, ",") != "insert,update" ||
		strings.Join(tr.Trigger.Order, ",") != "first:insert" || tr.Trigger.TableID == "" || tr.Parent != "Orders" {
		t.Errorf("trigger %+v", tr.Trigger)
	}
	if d := find("[dbo].[p_dynamic]"); d.Security.ExecuteAs != "owner" || d.Session.QuotedIdentifier || d.Signature.Parameters[1].Mode != "inout" {
		t.Errorf("p_dynamic %+v %+v %+v", d.Security, d.Session, d.Signature)
	}

	again := read()
	if again.InventoryHash != r.InventoryHash {
		t.Error("inventory hash is not deterministic")
	}
	data, err := r.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "SECRET_LITERAL") || strings.Contains(strings.ToUpper(string(data)), "SELECT") {
		t.Error("inventory contains SQL text")
	}
	if got, err := Decode(data); err != nil || got.InventoryHash != r.InventoryHash {
		t.Error("cannot read own inventory", err)
	}
	// A migration plan must use the same ids.
	plain, err := catalog.Inspect(t.Context(), pool, "sqlserver", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, o := range plain.Objects {
		ids[o.StableID] = o.QualifiedName
	}
	for _, o := range r.Objects {
		if o.Kind != DDLTrigger && ids[o.StableID] != o.QualifiedName {
			t.Errorf("%s has another id in the migration inventory", o.QualifiedName)
		}
		for _, d := range o.Dependencies {
			if d.State == Resolved && d.Kind != "user_type" && ids[d.StableID] == "" {
				t.Errorf("%s depends on an unknown id for %s", o.QualifiedName, d.Name)
			}
		}
	}
	if sales := read("sales"); len(sales.Objects) != 2 { // the DDL trigger has no schema
		t.Error("schema scope", len(sales.Objects))
	}

	db.SQL(t, "USE msdb\nCREATE USER reader35 FOR LOGIN reader35\nGRANT SELECT ON dbo.sysjobs TO reader35\nGRANT SELECT ON dbo.sysjobsteps TO reader35\n"+
		"EXEC dbo.sp_add_job @job_name='nightly35'\nEXEC dbo.sp_add_jobstep @job_name='nightly35', @step_name='one', @subsystem='TSQL', @command='EXEC dbo.p_many', @database_name='prog35'\nGO\n"+
		"USE prog35\nDENY VIEW DEFINITION ON dbo.fn_net TO reader35")
	r = read()
	i := slices.IndexFunc(r.Objects, func(o Object) bool { return o.Kind == AgentJob })
	if i < 0 || r.Objects[i].Name != "nightly35" || len(r.Objects[i].Job.Steps) != 1 || r.Objects[i].Job.Steps[0].Subsystem != "tsql" || len(r.NotInspected) != 0 {
		t.Error("agent job not recorded", r.NotInspected)
	}
	// A denied object can vanish from sys.objects. The gap must remain.
	if r.Complete || !slices.Contains(r.Gaps, catalog.Gap{Scope: "prog35", Reason: "definition_denied"}) {
		t.Error("denied definition not reported", r.Gaps)
	}
	if out, _ := json.Marshal(r.Inventory); strings.Contains(string(out), "p_many'") {
		t.Error("job command leaked")
	}
}
