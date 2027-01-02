package readonly

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/source"
)

func suiteFor(t *testing.T, k *difftest.Contract) (difftest.Suite, workspace.Inputs) {
	t.Helper()
	text := []byte("format_version: 1\nobject: " + k.Schema + "." + k.Name + "\ncases:\n- name: simple\n  call: {arguments: {x: 7}}\n  observe: {return: true}\n")
	suite := k.Parse(map[string][]byte{"tests/one.yaml": text}, nil, artifact.SHA256(text))
	if len(suite.Findings) != 0 || len(suite.Cases) != 1 {
		t.Fatal("could not parse test cases")
	}
	inputs := workspace.Inputs{workspace.InSource: k.Outline.SourceSHA256, workspace.InTests: suite.Hash, workspace.InTestRules: difftest.Rules}
	return suite, inputs
}

func requestFor(t *testing.T, inv inventory.Inventory, k *difftest.Contract) (Request, difftest.Call) {
	t.Helper()
	suite, inputs := suiteFor(t, k)
	r, err := Prepare("run40", artifact.SHA256([]byte("plan40")), inv, inputs, k, suite)
	if err != nil {
		t.Fatal("preparing request", err)
	}
	c := suite.Cases[0]
	return r, difftest.Call{Arguments: c.Arguments, Omitted: c.Omitted, Rows: c.Rows}
}

func TestApprovalTracksEveryTestGateInput(t *testing.T) {
	inv, k := sqlObjects(t)
	suite, in := suiteFor(t, k)
	prepare := func(in workspace.Inputs) (Request, error) {
		return Prepare("run40", artifact.SHA256([]byte("plan40")), inv, in, k, suite)
	}
	base, err := prepare(in)
	if err != nil {
		t.Fatal(err)
	}
	// Derive this list from the gate so that new dependency evidence is
	// covered without adding another, parallel list in the runner.
	for key := range workspace.StageInputs("test", in) {
		changed := maps.Clone(in)
		changed[key] = artifact.SHA256([]byte("changed"))
		next, err := prepare(changed)
		same := err == nil && next.binding == base.binding
		// The previous test's route and authorization are independent of
		// a new decision, which always authorizes only the production side.
		previous := key == workspace.InSourceSide || key == workspace.InTwin || key == workspace.InReadonlyApproval
		if same != previous {
			t.Errorf("unexpected authorization binding for %s", key)
		}
	}
}

func sqlObjects(t *testing.T) (inventory.Inventory, *difftest.Contract) {
	t.Helper()
	src := catalog.Source{Kind: source.SQLServer, Database: "db", ServerFingerprint: artifact.SHA256([]byte("server")), ProductVersion: "16", Schemas: []string{"dbo"}}
	object := func(name, body string) inventory.Object {
		text := "CREATE FUNCTION dbo." + name + "(@x int) RETURNS int AS BEGIN RETURN " + body + " END"
		o := inventory.Object{Kind: inventory.ScalarFunction, NativeKind: "sql_scalar_function", Schema: "dbo", Name: name, QualifiedName: "[dbo].[" + name + "]", Language: "tsql",
			Security: &inventory.Security{ExecuteAs: "caller"}, Session: &inventory.Session{QuotedIdentifier: true, AnsiNulls: true}, Volatility: &inventory.Volatility{},
			Signature:    &inventory.Signature{Parameters: []inventory.Parameter{{Type: "int", Name: "@x", Mode: "in", Ordinal: 1}}, Returns: &inventory.Parameter{Type: "int"}},
			Definition:   inventory.Definition{State: inventory.Readable, Bytes: len(text), SHA256: artifact.SHA256([]byte(text))},
			Dependencies: []inventory.Dependency{}, Fingerprint: inventory.Fingerprint{Complete: true, OutlineVersion: outline.FormatVersion, OutlineStatus: outline.Complete, Features: []string{}}}
		o.StableID = o.Key().ID(src)
		return o
	}
	leaf := object("leaf", "@x+1")
	outer := object("outer40", "dbo.leaf(@x)")
	outer.Dependencies = append(outer.Dependencies, edge(leaf))
	inv, err := inventory.Seal(inventory.Snapshot{Source: src, Objects: []inventory.Object{outer, leaf}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := outer.Outline(src, "CREATE FUNCTION dbo.outer40(@x int) RETURNS int AS BEGIN RETURN dbo.leaf(@x) END")
	if err != nil {
		t.Fatal(err)
	}
	return inv, &difftest.Contract{StableID: outer.StableID, Schema: outer.Schema, Name: outer.Name, Outline: out, Returns: difftest.Field{Column: outer.Signature.Returns.Column()},
		Parameters: []difftest.Field{{Source: "x", Column: outer.Signature.Parameters[0].Column()}}}
}

func edge(o inventory.Object) inventory.Dependency {
	return inventory.Dependency{Schema: o.Schema, Name: o.Name, Kind: o.NativeKind, StableID: o.StableID, State: inventory.Resolved, Uses: []string{"execute"}, Catalog: true, Parsed: true}
}

func TestSQLServerBodyDistinguishesGlobalReadsFromText(t *testing.T) {
	inv, k := sqlObjects(t)
	o, ok := inv.Find(k.StableID)
	if !ok {
		t.Fatal("missing fixture function")
	}
	for _, tc := range []struct {
		body string
		pure bool
	}{
		{"RETURN @@LoCk_TiMeOuT", false},
		{"RETURN @@unknown_future_global", false},
		{"DECLARE @y int; SELECT @y = @@LOCK_TIMEOUT; RETURN @y", false},
		{"DECLARE @y int; SELECT @y = @x; RETURN @y", true},
		{"RETURN @x /* @@LOCK_TIMEOUT */", true},
		{"RETURN LEN(N'@@VERSION')", true},
	} {
		text := "CREATE FUNCTION dbo.outer40(@x int) RETURNS int AS BEGIN " + tc.body + " END"
		o.Definition.Bytes, o.Definition.SHA256 = len(text), artifact.SHA256([]byte(text))
		if sqlServerBody(inv.Source, o, text) != tc.pure {
			t.Errorf("unexpected purity decision for %q", tc.body)
		}
	}
}

func TestPurityRequiresEveryReachableObject(t *testing.T) {
	for name, change := range map[string]func(*inventory.Object){
		"procedure":              func(o *inventory.Object) { o.Kind = inventory.Procedure },
		"CLR":                    func(o *inventory.Object) { o.Kind = inventory.CLR },
		"extended procedure":     func(o *inventory.Object) { o.Kind = inventory.ExtendedProcedure },
		"native type mismatch":   func(o *inventory.Object) { o.NativeKind = "clr_scalar_function" },
		"encrypted":              func(o *inventory.Object) { o.Definition.State = inventory.Encrypted },
		"definition absent":      func(o *inventory.Object) { o.Definition.SHA256 = "" },
		"partial fingerprint":    func(o *inventory.Object) { o.Fingerprint.Complete = false },
		"unexpected fingerprint": func(o *inventory.Object) { o.Fingerprint.OutlineVersion++ },
		"partial parsing":        func(o *inventory.Object) { o.Fingerprint.OutlineStatus = outline.Partial },
		"unknown feature":        func(o *inventory.Object) { o.Fingerprint.Features = []string{"new_unsafe_feature"} },
		"volatile call":          func(o *inventory.Object) { o.Fingerprint.Features = []string{"sequence_value"} },
		"writes":                 func(o *inventory.Object) { o.Fingerprint.Features = []string{"writes"} },
		"dynamic SQL":            func(o *inventory.Object) { o.Fingerprint.Features = []string{"dynamic_sql"} },
		"CLR method":             func(o *inventory.Object) { o.Fingerprint.Features = []string{"clr_method"} },
		"xp":                     func(o *inventory.Object) { o.Fingerprint.Features = []string{"extended_procedure"} },
		"no signature":           func(o *inventory.Object) { o.Signature = nil },
		"unknown return type":    func(o *inventory.Object) { o.Signature.Returns.Type = "geography" },
		"alias parameter":        func(o *inventory.Object) { o.Signature.Parameters[0].UserType = "custom" },
		"no volatility":          func(o *inventory.Object) { o.Volatility = nil },
		"no security":            func(o *inventory.Object) { o.Security = nil },
		"no session":             func(o *inventory.Object) { o.Session = nil },
		"owner":                  func(o *inventory.Object) { o.Security.ExecuteAs = "owner" },
		"missing dependencies":   func(o *inventory.Object) { o.Dependencies = nil },
		"external":               func(o *inventory.Object) { o.Dependencies = []inventory.Dependency{{State: inventory.External}} },
		"cycle":                  func(o *inventory.Object) { o.Dependencies = []inventory.Dependency{edge(*o)} },
	} {
		for _, entry := range []bool{true, false} {
			inv, k := sqlObjects(t)
			for i, o := range inv.Objects {
				if (o.StableID == k.StableID) == entry {
					change(&inv.Objects[i])
				}
			}
			if _, err := closure(inv, k.StableID); !errors.Is(err, ErrImpure) {
				t.Errorf("%s (root=%t) admitted", name, entry)
			}
		}
	}
	for _, change := range []func(*inventory.Dependency){
		func(d *inventory.Dependency) { d.State = inventory.Ambiguous },
		func(d *inventory.Dependency) { d.Catalog = false },
		func(d *inventory.Dependency) { d.Parsed = false },
		func(d *inventory.Dependency) { d.Uses = []string{"read"} },
		func(d *inventory.Dependency) { d.Server = "linked" },
		func(d *inventory.Dependency) { d.Database = "elsewhere" },
		func(d *inventory.Dependency) { d.StableID = artifact.SHA256(nil) },
		func(d *inventory.Dependency) { d.Name = "different" },
	} {
		inv, k := sqlObjects(t)
		o, _ := inv.Find(k.StableID)
		change(&o.Dependencies[0])
		if _, err := closure(inv, k.StableID); !errors.Is(err, ErrImpure) {
			t.Error("unproven binding admitted")
		}
	}
	inv, k := sqlObjects(t)
	inv.Complete = false
	if _, err := closure(inv, k.StableID); !errors.Is(err, ErrImpure) {
		t.Fatal("incomplete inventory admitted")
	}
}

func TestSignedApprovalIsNotWorkspaceTrust(t *testing.T) {
	inv, k := sqlObjects(t)
	r, _ := requestFor(t, inv, k)
	t.Setenv(keyName, "")
	if _, err := r.Inspect(t.Context(), config.Source{}, keyName); !errors.Is(err, ErrApproval) {
		t.Fatal("missing operator key did not stop before credential resolution", err)
	}
	setKey(t)
	b := r.binding
	b.IdentityHash = artifact.SHA256([]byte("actual identity"))
	other := b
	for _, obsolete := range []string{"prog_readonly_v1", "prog_readonly_v2"} {
		other.Rules = obsolete
		if _, err := other.Confirm(keyName, "operator", "test"); !errors.Is(err, ErrApproval) {
			t.Fatal("accepted an obsolete purity decision", obsolete)
		}
	}
	other = b
	other.Repetitions++
	if _, err := other.Confirm(keyName, "operator", "test"); !errors.Is(err, ErrApproval) {
		t.Fatal("unexpected execution count")
	}
	other = b
	other.TimeoutMS++
	if _, err := other.Confirm(keyName, "operator", "test"); !errors.Is(err, ErrApproval) {
		t.Fatal("unexpected timeout")
	}
	data, err := b.Confirm(keyName, "operator", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Check(data); err != nil {
		t.Fatal(err)
	}
	var a Approval
	if err := artifact.Decode(data, &a); err != nil {
		t.Fatal(err)
	}
	a.IdentityHash = artifact.SHA256([]byte("different identity"))
	edited, _ := json.Marshal(a)
	for _, raw := range [][]byte{nil, []byte("{}"), edited, bytes.Replace(data, []byte("operator"), []byte("other"), 1), bytes.Replace(data, []byte("{"), []byte(`{"unknown":true,`), 1)} {
		if _, err := r.Check(raw); !errors.Is(err, ErrApproval) {
			t.Error("unsigned, changed or malformed approval accepted")
		}
	}
	for _, field := range []string{"RunID", "PlanHash", "StableID", "Definition", "ClosureHash", "InputsHash", "SuiteHash", "CallsHash", "Kind", "Rules"} {
		other := r
		reflect.ValueOf(&other.binding).Elem().FieldByName(field).SetString(artifact.SHA256([]byte("different")))
		if _, err := other.Check(data); !errors.Is(err, ErrApproval) {
			t.Errorf("stale %s accepted", field)
		}
	}
	setKey(t)
	if _, err := r.Open(config.Source{}, keyName, data); !errors.Is(err, ErrApproval) {
		t.Fatal("accepted a different trust root or reached credential resolution", err)
	}
	if _, err := r.Open(config.Source{}, keyName, nil); !errors.Is(err, ErrApproval) {
		t.Fatal("missing approval did not stop before credential resolution", err)
	}
}

func TestReadonlyNeverSignsDML(t *testing.T) {
	inv, k := sqlObjects(t)
	r, c := requestFor(t, inv, k)
	c.DML = []difftest.DML{{Op: "delete", All: true}}
	if _, err := r.callDigest(c); !errors.Is(err, ErrSuite) {
		t.Fatal("DML attached to a scalar call")
	}
	s, in := suiteFor(t, k)
	s.Cases[0].DML = c.DML
	if _, err := Prepare("run40", artifact.SHA256([]byte("plan40")), inv, in, k, s); !errors.Is(err, ErrSuite) {
		t.Fatal("DML inside a scalar suite")
	}
	s.Cases[0].DML = nil
	k.Trigger = &difftest.Trigger{}
	if _, err := Prepare("run40", artifact.SHA256([]byte("plan40")), inv, in, k, s); !errors.Is(err, ErrSuite) {
		t.Fatal("trigger contract on a scalar")
	}
}
