package progctx

import (
	"fmt"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/inventory"
)

func input(t *testing.T) *Input {
	t.Helper()
	p, err := profile.Read("../../../evidence/programmability/dm8/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	param := func(name, typ string, size int) inventory.Parameter {
		return inventory.Parameter{Name: name, Type: typ, MaxBytes: size, Precision: 10, Mode: "in", Nullable: true}
	}
	ret := param("", "int", 4)
	object := func(name, kind string) inventory.Object {
		return inventory.Object{StableID: name, Name: name, QualifiedName: name, Kind: kind, Signature: &inventory.Signature{Returns: &ret}}
	}
	o := object("f", inventory.ScalarFunction)
	o.Signature.Parameters = []inventory.Parameter{param("@Id", "int", 4)}
	o.Dependencies = []inventory.Dependency{
		{Schema: "dbo", Name: "t", Kind: "table", StableID: "t", State: inventory.Resolved, Uses: []string{"read"}},
		{Schema: "dbo", Name: "g", Kind: "sql_scalar_function", StableID: "g", State: inventory.Resolved},
		{Name: "objects", Kind: "view", State: inventory.System},
	}
	in := &Input{Object: o, Profile: p, LintRules: "r", Functions: []string{}}
	in.Verdict.Reasons = []string{}
	in.Object.Fingerprint.Features = []string{}
	in.Inventory.Objects = []inventory.Object{o, object("g", inventory.ScalarFunction), object("s", inventory.Synonym)}
	in.Plan.Source.Kind, in.Plan.Target.Kind = "sqlserver", "dm8"
	col := catalog.Column{Ordinal: 1, Name: "i", Type: "int", MaxBytes: 4, Precision: 10}
	in.Plan.Objects = []plan.Entry{
		{Object: catalog.Object{StableID: "f", Name: "f"}, Decision: plan.Blocked, Names: &plan.NameMap{Name: "f"}},
		{Object: catalog.Object{StableID: "g", Name: "g"}, Decision: plan.Blocked, Names: &plan.NameMap{Name: `G"2`}},
		{Object: catalog.Object{StableID: "t", Schema: "dbo", Name: "t", Kind: "table", Structure: catalog.Structure{Columns: []catalog.Column{col}, PrimaryKey: []string{"i"}}}, Decision: plan.Auto,
			Names: &plan.NameMap{Name: "T2", Columns: []plan.ColumnName{{Name: "I2"}}}, Mappings: []plan.Mapping{{Target: "INT CHECK (x)"}}},
	}
	return in
}

func blockers(c Context) string {
	var out []string
	for _, b := range c.Blockers {
		out = append(out, strings.TrimSpace(b.Reason+" "+b.Name))
	}
	return strings.Join(out, "; ")
}

func TestContextUsesPlannedNames(t *testing.T) {
	in := input(t)
	c, err := Build(*in)
	if err != nil || len(c.Blockers) != 0 {
		t.Fatal(err, c.Blockers)
	}
	got := fmt.Sprint(c.Target.Quoted, c.Target.Parameters[0].Name, c.Target.Parameters[0].Type, " ", c.Relations[0].Quoted, c.Relations[0].PrimaryKey, c.Relations[0].Columns[0].Name, c.Relations[0].Columns[0].Type, " ", c.Routines[0].Quoted)
	if got != `"f"IDINT "T2"[I2]I2INT "G""2"` {
		t.Fatal(got)
	}
	data, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Build(*input(t))
	if text, _ := again.Encode(); string(text) != string(data) {
		t.Fatal("not deterministic")
	}
	if _, err := Decode(data); err != nil {
		t.Fatal("cannot read current context", err)
	}
	if _, err := Decode([]byte(strings.Replace(string(data), `"format_version": 5`, `"format_version": 4`, 1))); err == nil {
		t.Fatal("accepted another version")
	}
	if c.SecretScan.Status != "clean" || c.SecretScan.Limitation == "" || c.Fixtures.Mode != "synthetic_only" || c.Fixtures.Sensitive {
		t.Fatalf("unexpected default privacy fields: %+v %+v", c.SecretScan, c.Fixtures)
	}
	c.Platform.Functions = []string{strings.Repeat("x", MaxBytes)}
	if _, err := c.Encode(); err != ErrTooLarge {
		t.Fatal("no limit", err)
	}
}

func TestContextFlagsSecretsWithoutLeaking(t *testing.T) {
	in := input(t)
	in.Inventory.Source.Kind = "sqlserver"
	in.SourceText = "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @u varchar(200) = 'sqlserver://u:CtxFakePass41!@127.0.0.1:1433'\n  RETURN 1\nEND"
	c, err := Build(*in)
	if err != nil {
		t.Fatal(err)
	}
	if c.SecretScan.Status != "suspected_secrets" || !c.SecretScan.ReviewRequired || len(c.SecretScan.Findings) != 1 {
		t.Fatalf("expected secret finding: %+v", c.SecretScan)
	}
	data, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "CtxFakePass41!") {
		t.Fatal("context.json leaked secret literal")
	}
}

func TestUnresolvedInputsBlock(t *testing.T) {
	for want, change := range map[string]func(*Input){
		"name_not_planned f":                      func(in *Input) { in.Plan.Objects[0].Names = nil },
		"name_not_planned g":                      func(in *Input) { in.Plan.Objects[1].Reasons = []string{"name_collision"} },
		"table_not_approved [dbo].[t]":            func(in *Input) { in.Plan.Objects[2].Decision = plan.Blocked },
		"dependency_kind_not_supported [dbo].[t]": func(in *Input) { in.Object.Dependencies[0].Kind = "view" },
		"synonym_not_supported s":                 func(in *Input) { in.Object.Dependencies[1].StableID = "s" },
		"type_not_mapped f @Id":                   func(in *Input) { in.Object.Signature.Parameters[0].Type = "sql_variant" },
		"parameter_name f @ID": func(in *Input) {
			p := in.Object.Signature.Parameters[0]
			p.Name = "@ID"
			in.Object.Signature.Parameters = append(in.Object.Signature.Parameters, p)
		},
		"target_name_collision [dbo].[t]": func(in *Input) { in.Plan.Objects[2].Names.Name = "F" },
		"profile_restricted":              func(in *Input) { in.Profile = profile.Report{} },
	} {
		in := input(t)
		change(in)
		c, err := Build(*in)
		if err != nil {
			t.Fatal(err)
		}
		if got := blockers(c); got != want && (want != "profile_restricted" || !strings.HasPrefix(got, want)) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestProcedureNeedsMeasuredCapabilities(t *testing.T) {
	for _, key := range []string{"prog_language", "prog_commit_in_procedure", "prog_exception_model", "prog_multiple_result_sets", "prog_object_status", "prog_object_recheck", "prog_procedure_inout_parameters", "prog_default_parameters"} {
		in := input(t)
		in.Object.Kind = inventory.Procedure
		in.Object.Signature.Returns = nil
		in.Object.Signature.Parameters[0].Mode = "inout"
		in.Object.Signature.Parameters[0].HasDefault = true
		before, err := Build(*in)
		if err != nil || len(before.Blockers) > 0 {
			t.Fatal("tested profile refused", err, blockers(before))
		}
		delete(in.Profile.Profile.Capabilities, key)
		after, err := Build(*in)
		if err != nil || !strings.Contains(blockers(after), "procedure_capability_not_proven "+key) {
			t.Error("accepted missing procedure proof", key, err)
		}
	}
}

func TestTriggerContextUsesHostIdentityAndMeasuredProfile(t *testing.T) {
	in := input(t)
	in.Inventory.Source.Kind = "sqlserver"
	in.Inventory.Complete = true
	in.SourceText = "CREATE TRIGGER dbo.f ON dbo.t AFTER INSERT AS INSERT dbo.t(i) SELECT i FROM inserted"
	in.Inventory.Environment.NestedTriggers = true
	in.Inventory.Environment.RecursiveTriggers = true
	parent := catalog.Key{Schema: "dbo", Name: "t", Kind: "table"}.ID(in.Inventory.Source)
	in.Plan.Objects[2].StableID = parent
	o := &in.Object
	o.Schema, o.Parent, o.Kind, o.NativeKind = "dbo", "t", inventory.Trigger, "sql_trigger"
	o.Session = &inventory.Session{QuotedIdentifier: true}
	o.Signature = nil
	o.Trigger = &inventory.TriggerInfo{TransitionRules: catalog.TriggerTransition, TableID: parent, Timing: "after", Level: "statement", Events: []string{"insert"}}
	o.Dependencies = []inventory.Dependency{{Schema: "dbo", Name: "t", Kind: "table", StableID: parent, State: inventory.Resolved, Uses: []string{"write"}}}
	in.Inventory.Objects = []inventory.Object{*o}
	c, err := Build(*in)
	if err != nil || len(c.Blockers) != 0 || len(c.Relations) != 1 || c.Target.Header != `CREATE TRIGGER "f" AFTER INSERT ON "T2" FOR EACH ROW` || len(c.Relations[0].Uses) != 2 {
		t.Fatal(err, c.Target.Header, blockers(c))
	}
	delete(in.Profile.Evidence.Observations, "prog_trigger_recursion")
	c, _ = Build(*in)
	if !strings.Contains(blockers(c), "trigger_capability_not_proven prog_trigger_recursion") {
		t.Fatal("missing measurement")
	}
	o.Trigger.TableID = "wrong"
	c, _ = Build(*in)
	if !strings.Contains(blockers(c), "trigger_parent_unknown") {
		t.Fatal("wrong host")
	}
}
