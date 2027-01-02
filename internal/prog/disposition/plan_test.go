package disposition

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
)

func TestCatalogAndProposals(t *testing.T) {
	ids := map[string]bool{}
	for _, e := range Catalog() {
		if e.ID == "" || ids[e.ID] || e.Topic == "" || e.Check == "" || e.ID == Novel {
			t.Fatal(e.ID)
		}
		ids[e.ID] = true
	}
	if len(ids) < 13 {
		t.Fatal("missing behavior entries")
	}
	for _, strategy := range []string{Translate, Reimplement, ReplaceWithBuiltin, MoveToApp, Exclude} {
		p := Plan{FormatVersion: FormatVersion, Strategy: strategy, Reason: "reviewed", Differences: []Difference{}}
		if strategy == MoveToApp {
			p.Destination = "app"
		}
		raw, _ := json.Marshal(p)
		if _, err := Parse(raw, nil); err != nil {
			t.Fatal(strategy, err)
		}
	}
	d := Difference{ID: "integer_division", Case: "a", Observation: "out_params.1", Hash: strings.Repeat("a", 64), Reason: "explicit truncation", Impact: "quotient output"}
	v := TestPlan{Risk: "multiple_result_sets", Plan: "observe both", Cases: []string{"a"}}
	check := func(label string, ok bool, change func(*Plan)) {
		t.Helper()
		p := Plan{FormatVersion: FormatVersion, Strategy: Translate, Reason: "review", Differences: []Difference{d}, Testing: []TestPlan{v}}
		change(&p)
		raw, _ := json.Marshal(p)
		got, err := Parse(raw, []string{v.Risk})
		if ok != (err == nil) {
			t.Error(label, err)
		}
		if ok && (!got.Cases([]string{"a"}) || got.Cases([]string{"b"})) {
			t.Fatal("stale case references")
		}
	}
	check("known", true, func(p *Plan) {})
	check("novel", true, func(p *Plan) { p.Differences[0].ID = Novel; p.Differences[0].Description = "new behavior" })
	for label, f := range map[string]func(*Plan){
		"novel without explanation": func(p *Plan) { p.Differences[0].ID = Novel },
		"unknown id":                func(p *Plan) { p.Differences[0].ID = "unknown" },
		"unscoped":                  func(p *Plan) { p.Differences[0].Impact = " " },
		"no reason":                 func(p *Plan) { p.Differences[0].Reason = "" },
		"wildcard":                  func(p *Plan) { p.Differences[0].Case = "*" },
		"table waiver":              func(p *Plan) { p.Differences[0].Observation = "tables.1" },
		"broad":                     func(p *Plan) { p.Differences[0].Observation = "result_sets" },
		"case reused":               func(p *Plan) { p.Differences = append(p.Differences, d) },
		"no observation":            func(p *Plan) { p.Differences[0].Hash = "" },
		"unknown risk":              func(p *Plan) { p.Testing[0].Risk = "made_up" },
		"empty strategy":            func(p *Plan) { p.Testing[0].Plan = "" },
		"duplicate strategy":        func(p *Plan) { p.Testing = append(p.Testing, v) },
		"unsupported version":       func(p *Plan) { p.FormatVersion++ },
		"unsupported strategy":      func(p *Plan) { p.Strategy = "automatic" },
		"missing destination":       func(p *Plan) { p.Strategy = MoveToApp; p.Differences = []Difference{}; p.Testing = nil },
		"not code":                  func(p *Plan) { p.Strategy = Exclude },
	} {
		check(label, false, f)
	}
	for _, s := range []string{"", "{}", `{"format_version":1,"strategy":"translate","reason":"r","differences":[],"approved":true}`, `{"format_version":1,"strategy":"exclude","strategy":"translate","reason":"r","differences":[]}`} {
		if _, err := Parse([]byte(s), nil); err == nil {
			t.Fatal("unsupported field or incomplete proposal")
		}
	}
}

func basis() Basis {
	h := artifact.SHA256(nil)
	return Basis{Catalog: CatalogVersion, Route: Route, StableID: "id", Source: h, Target: h, Disposition: h, Context: h, Profile: "profile", Rules: "rules", Suite: h, Twin: h, Sandbox: h}
}

func TestConsentsRequireExactScope(t *testing.T) {
	b := basis()
	file, err := Decode(nil, b.StableID)
	if err != nil {
		t.Fatal(err)
	}
	p := Plan{Testing: []TestPlan{{Risk: "transaction_control", Plan: "verify failure", Cases: []string{"a"}}}}
	risks := []string{"transaction_control", "multiple_result_sets"}
	if len(file.Pending(b, p, risks)) != 2 {
		t.Fatal("agent plan counted as approval")
	}
	q := Request{Basis: b, Kind: Testing, Item: risks[0], Scope: p.Testing[0].Hash()}
	raw, err := file.Confirm(q, "operator", "decided after review", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	file, err = Decode(raw, b.StableID)
	if err != nil {
		t.Fatal(err)
	}
	if missing := file.Pending(b, p, risks); len(missing) != 1 || missing[0] != risks[1] {
		t.Fatal("risk approved as a group")
	}
	for _, field := range []string{"catalog", "profile", "context", "target", "suite", "rules", "disposition", "twin", "waivers", "sandbox", "source"} {
		changed := b
		switch field {
		case "catalog":
			changed.Catalog++
		case "profile":
			changed.Profile += "x"
		case "context":
			changed.Context += "x"
		case "target":
			changed.Target += "x"
		case "suite":
			changed.Suite += "x"
		case "rules":
			changed.Rules += "x"
		case "disposition":
			changed.Disposition += "x"
		case "twin":
			changed.Twin += "x"
		case "waivers":
			changed.Waivers += "x"
		case "sandbox":
			changed.Sandbox += "x"
		case "source":
			changed.Source += "x"
		}
		if len(file.Pending(changed, p, risks)) != 2 {
			t.Error("old decision survived", field)
		}
	}
	if _, err := Decode([]byte(strings.Replace(string(raw), "operator", "other", 1)), b.StableID); err == nil {
		t.Fatal("changed decision accepted")
	}
	q.Kind, q.Item = CompiledOnly, Untested
	if _, err := file.Confirm(q, "operator", "reviewed", time.Now()); err == nil {
		t.Fatal("compiled-only with existing tests")
	}
	q.Basis.Suite = ""
	q.Item = ""
	if _, err := file.Confirm(q, "operator", "reviewed", time.Now()); err == nil {
		t.Fatal("no explicit untested acknowledgement")
	}
	q.Item = Untested
	if _, err := file.Confirm(q, "operator", "reviewed", time.Now()); err != nil {
		t.Error(err)
	}
}

func TestCompiledOnlyRequiresSeparateConsent(t *testing.T) {
	b := basis()
	b.Suite = ""
	b.Twin = ""
	p := Plan{FormatVersion: FormatVersion, Strategy: Translate, Differences: []Difference{}}
	f, _ := Decode(nil, b.StableID)
	scope := artifact.SHA256([]byte("compile"))
	if _, err := f.ForCompile(b, p, scope); err == nil {
		t.Fatal("automatic opt-in")
	}
	data, err := f.Confirm(Request{Basis: b, Kind: CompiledOnly, Item: Untested, Scope: scope}, "operator", "explicit opt-in", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f, err = Decode(data, b.StableID)
	if err != nil {
		t.Fatal(err)
	}
	g, err := f.ForCompile(b, p, scope)
	if err != nil || g.Warning != Untested || g.Mode != CompiledOnly || len(g.Decisions) != 1 {
		t.Fatal("missing warning", err)
	}
	if _, err := f.ForCompile(b, p, scope+"x"); err == nil {
		t.Fatal("stale compile accepted")
	}
	if _, err := f.ForTest(b, p, nil); err == nil {
		t.Fatal("compiled-only counted as tested")
	}
	b.Suite = artifact.SHA256([]byte("tests"))
	if _, err := f.ForCompile(b, p, scope); err == nil {
		t.Fatal("existing tests bypassed")
	}
}

func TestLegacyScalarPlansDoNotGainExceptions(t *testing.T) {
	for _, raw := range []string{
		`{"format_version":1,"strategy":"translate","differences":[]}`,
		`{"format_version":1,"strategy":"reimplement","differences":[]}`,
	} {
		p, err := Parse([]byte(raw), nil)
		if err != nil || p.FormatVersion != FormatVersion || !p.SQL() || len(p.Testing)+len(p.Differences) != 0 {
			t.Fatal("legacy scalar proposal not normalized")
		}
	}
	for _, raw := range []string{
		`{"format_version":1,"strategy":"translate","differences":["novel"]}`,
		`{"format_version":1,"strategy":"translate","differences":[],"testing_strategy":[]}`,
		`{"format_version":1,"strategy":"replace_with_builtin","differences":[]}`,
		`{"format_version":1,"strategy":"translate","differences":null}`,
		`{"format_version":2,"strategy":"translate","differences":[]}`,
	} {
		if _, err := Parse([]byte(raw), nil); err == nil {
			t.Fatal("incomplete or ambiguous proposal upgraded")
		}
	}
}

func TestTriggerDifferences(t *testing.T) {
	for _, id := range []string{"trigger_timing", "trigger_granularity", "trigger_transition_rows", "trigger_nesting", "trigger_recursion"} {
		if !Known(id) {
			t.Error("missing trigger check", id)
		}
	}
}
