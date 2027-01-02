package difftest

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestOneSideAlone(t *testing.T) {
	c := contract()
	id := branches(t, c)
	plain := "- name: a\n  call: {arguments: {a: 1}}\n  observe: {return: true, error: true}\n  covers: [" + id[1] + "]\n"
	clock := strings.Replace(plain, id[1], id[1]+", "+id[2], 1)
	masked := clock + "  nondeterministic: {return: reads the clock}\n"
	message := strings.Replace(plain, "error: true", "error: {message: no stock}", 1)
	counter := func(n int) Result { return Result{Value: []string{"1", "2"}[n%2]} }
	timeout := func(int) Result { return Result{Timeout: true} }
	for name, v := range map[string]struct {
		body, side string
		fake       fake
		want       string
	}{
		"source value":      {plain, SourceOnly, fake{call: returns("1.50")}, "value"},
		"target value":      {plain, TargetOnly, fake{call: returns("1.50")}, "value"},
		"null":              {plain, TargetOnly, fake{call: returns(nil)}, "null"},
		"error":             {plain, TargetOnly, fake{call: fails(DivideZero, "")}, "error divide_by_zero"},
		"unknown error":     {plain, SourceOnly, fake{call: fails(OtherError, "")}, "error other"},
		"message":           {message, SourceOnly, fake{call: fails(UserRaised, "no stock 1")}, "error user_raised"},
		"other message":     {message, SourceOnly, fake{call: fails(UserRaised, "x")}, "-error_message_differs"},
		"grants":            {plain, TargetOnly, fake{call: fails(Permission, "")}, "-target_permission"},
		"source timeout":    {plain, SourceOnly, fake{call: timeout}, "-source_timeout"},
		"target timeout":    {plain, TargetOnly, fake{call: timeout}, "-target_timeout"},
		"digits":            {plain, TargetOnly, fake{call: returns("1.501")}, "-target_value_outside_contract"},
		"moves":             {plain, SourceOnly, fake{call: counter}, "-undeclared_nondeterminism"},
		"call context":      {plain, TargetOnly, fake{call: counter}, "-target_depends_on_call_context"},
		"equal by chance":   {clock, SourceOnly, fake{call: returns("1")}, "-undeclared_nondeterminism"},
		"declared":          {masked, SourceOnly, fake{call: counter}, "value"},
		"masks a stable":    {plain + "  nondeterministic: {return: because}\n", SourceOnly, fake{call: returns("1")}, "-nondeterminism_not_in_source"},
		"error, unobserved": {strings.Replace(plain, ", error: true", "", 1), TargetOnly, fake{call: fails(DivideZero, "")}, "-error_not_observed"},
		"value, unobserved": {strings.Replace(plain, "return: true, ", "", 1), TargetOnly, fake{call: returns("1")}, "-return_not_observed"},
		"argument changed":  {plain, TargetOnly, fake{call: returns("1"), set: func(o *Outcome) { o.Arguments[0] = int64(2) }}, "-target_changed_fixture"},
		"fixture refused":   {plain, SourceOnly, fake{call: returns("1"), set: func(o *Outcome) { o.Setup = &Failure{Category: Constraint}; o.Results = nil }}, "-source_refused_fixture"},
	} {
		v.fake.ways = 1
		if v.side == TargetOnly {
			v.fake.ways = 2
		}
		d, err := c.Diagnose(t.Context(), suite(c, v.body), v.side, &v.fake)
		if err != nil {
			t.Fatal(name, err)
		}
		k := d.Cases[0]
		got := strings.TrimSpace(k.Outcome + " " + k.Category)
		if k.Reason != "" {
			got += "-" + k.Reason
		}
		if got != v.want || d.Complete() != (k.Reason == "") {
			t.Errorf("%s: %q %s, want %q", name, got, d.Status, v.want)
		}
		if d.Coverage.Basis != SingleSide || (d.TargetSHA256 == "") != (v.side == SourceOnly || c.TargetSHA256 == "") {
			t.Error(name, d.Coverage.Basis)
		}
		// Nothing that reads the report of a full test can accept this one.
		text, _ := json.Marshal(d)
		for _, word := range []string{"test_result_hash", `"tested"`, `"equal"`, "verdict", `"inputs"`} {
			if strings.Contains(string(text), word) {
				t.Error(name, "contains", word)
			}
		}
	}
}

func TestOneSideStops(t *testing.T) {
	c := contract()
	two := "- name: a\n  call: {arguments: {a: 1}}\n  observe: {return: true}\n- name: b\n  call: {arguments: {a: 1}}\n  observe: {return: true}\n"
	f := &fake{ways: 1, call: func(int) Result { return Result{Timeout: true} }}
	d, err := c.Diagnose(t.Context(), suite(c, two), TargetOnly, f)
	if err != nil || d.Complete() || d.Cases[1].Reason != "not_run" || f.calls != 1 {
		t.Fatal(err, d.Cases, f.calls)
	}
	lost := errors.New("rows remain")
	if _, err := c.Diagnose(t.Context(), suite(c, two), TargetOnly, &fake{ways: 1, call: returns("1"), err: lost}); !errors.Is(err, lost) {
		t.Fatal("a dirty side must fail the command", err)
	}
	d, err = c.Diagnose(t.Context(), suite(c, two+"  x: 1\n"), SourceOnly, nil)
	if err != nil || d.Complete() || len(d.Findings) == 0 {
		t.Fatal(err, d)
	}
}

// A sensitive workspace may hold real rows. Its reports say what happened and
// never with which value.
func TestPrivateReports(t *testing.T) {
	c := contract()
	id := branches(t, c)
	body := "- name: a\n  call: {arguments: {a: 1}}\n  observe: {return: true, error: true}\n  covers: [" + id[1] + "]\n"
	hashes := map[string]bool{}
	for _, private := range []bool{false, true} {
		c.Private = private
		for _, call := range []func(int) Result{returns("1234.56"), returns("6543.21"), fails(DivideZero, "1234.56")} {
			r, err := c.Run(t.Context(), suite(c, body), nil, &fake{ways: 1, call: call}, &fake{ways: 2, call: call})
			if err != nil || r.Cases[0].Verdict != Equal || r.Withheld != private {
				t.Fatal(err, r.Cases)
			}
			hashes[r.ResultHash] = true
			d, err := c.Diagnose(t.Context(), suite(c, body), TargetOnly, &fake{ways: 2, call: call})
			if err != nil || d.Withheld != private {
				t.Fatal(err)
			}
			for _, v := range []any{r, d} {
				text, _ := json.Marshal(v)
				shown := strings.Contains(string(text), "1234.56") || strings.Contains(string(text), "6543.21")
				if shown == private {
					t.Errorf("private %v: %s", private, text)
				}
			}
		}
	}
	// Three open results, and two kinds of results without values.
	if len(hashes) != 5 {
		t.Error("result hashes", len(hashes))
	}
}
