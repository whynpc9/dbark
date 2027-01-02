package programs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
)

type serverError string

func (e serverError) Error() string { return "near DO_NOT_LEAK: " + string(e) }

func testCode(err error) string {
	var e serverError
	errors.As(err, &e)
	return string(e)
}

var dialects = map[string]Dialect{"dm8": DM8(testCode), "kingbasees": Kingbase(testCode), "oceanbase_mysql": OceanBase(testCode)}

// answers maps "account statement-prefix" to a reply that replaces the
// behavior of a correct server.
type reply struct {
	rows string
	err  error
}

type server struct {
	dialect Dialect
	change  map[string]reply
	log     []string
}

// A correct server refuses the sandbox with the measured codes, gives the
// owner what it asks for, and matches every expected step otherwise.
func (f *server) session(account string) Session {
	d := f.dialect
	expand := func(s string, o Object) string {
		return strings.NewReplacer("{t}", o.Namespace+"."+o.Table, "{n}", o.Namespace, "{p}", "q").Replace(s)
	}
	return func(ctx context.Context, stmt string, rows bool) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		f.log = append(f.log, account+" "+stmt)
		for prefix, r := range f.change {
			if strings.HasPrefix(account+" "+stmt, prefix) {
				return r.rows, r.err
			}
		}
		switch {
		case strings.HasPrefix(stmt, "SELECT ID,V FROM ") && account != "sandbox":
			return "1|1", nil
		case stmt == d.Grants && d.Kind == "oceanbase_mysql":
			return "GRANT USAGE ON *.* TO 'dbark_sandbox';GRANT ALTER, CREATE ON `dbark_sandbox`.* TO 'dbark_sandbox'", nil
		case stmt == d.Grants, stmt == d.Empty:
			return "0", nil
		}
		if account == "sandbox" {
			for _, o := range []Object{migration, business} {
				for _, a := range d.Attempts {
					if stmt == expand(a.SQL, o) {
						return "", serverError(a.Code)
					}
				}
				for _, e := range d.Escapes {
					if stmt == expand(e.SQL, o) {
						return "", serverError(e.Code)
					}
				}
			}
		}
		return "", nil
	}
}

var migration, business = Object{"main", "q_w"}, Object{"other", "witness"}

func (f *server) accounts() Accounts {
	return Accounts{Control: f.session("control"), Sandbox: f.session("sandbox"), Business: f.session("business"),
		Migration: Object{Namespace: "main"}, BusinessObject: business}
}

func isolation(t *testing.T, d Dialect, change map[string]reply) (profile.Capability, string, *server) {
	t.Helper()
	f := &server{dialect: d, change: change}
	r := &profile.Report{Profile: profile.Profile{Capabilities: map[string]profile.Capability{}}, Evidence: profile.Evidence{Observations: map[string]string{}}}
	a := f.accounts()
	a.Migration = migration
	d.isolation(t.Context(), r, a, "q")
	observed := r.Evidence.Observations["prog_sandbox_isolation"]
	if strings.Contains(observed, "DO_NOT_LEAK") || strings.Contains(observed, "witness") {
		t.Fatal("server text or object name in evidence")
	}
	return r.Profile.Capabilities["prog_sandbox_isolation"], observed, f
}

func TestIsolationVerdict(t *testing.T) {
	refused := func(d Dialect, i int) string { return d.Attempts[i].Code }
	for kind, d := range dialects {
		t.Run(kind, func(t *testing.T) {
			if c, observed, _ := isolation(t, d, nil); c.State != profile.Supported || c.Provenance != "tested" {
				t.Fatal("correct server rejected:", observed)
			}
			for _, tc := range []struct {
				name   string
				change map[string]reply
				want   profile.State
			}{
				{"read allowed", map[string]reply{"sandbox SELECT COUNT(*) FROM other": {}, "sandbox SELECT count(*) FROM other": {}}, profile.Unsupported},
				{"write allowed", map[string]reply{"sandbox INSERT INTO main.": {}}, profile.Unsupported},
				{"DDL allowed", map[string]reply{"sandbox ALTER TABLE other.": {}}, profile.Unsupported},
				{"escape allowed", map[string]reply{"sandbox CREATE VIEW q_": {}}, profile.Unsupported},
				// A missing object or a typo fails too, but proves nothing.
				{"other error", map[string]reply{"sandbox INSERT INTO main.": {err: serverError("1146")}}, profile.Unverified},
				{"lost connection", map[string]reply{"sandbox DELETE FROM main.": {err: errors.New("DO_NOT_LEAK")}}, profile.Unverified},
				{"denied to everyone", map[string]reply{"business UPDATE ": {err: serverError(refused(d, 2))}}, profile.Unverified},
				{"witness missing", map[string]reply{"business SELECT ID,V": {err: serverError("1146")}}, profile.Unverified},
				{"witness changed", map[string]reply{"business SELECT ID,V": {rows: "1|2"}}, profile.Unverified},
				{"audit unreadable", map[string]reply{"sandbox " + d.Grants: {err: serverError("1142")}}, profile.Unverified},
				{"extra grants", map[string]reply{"sandbox " + d.Grants: {rows: "1"}}, profile.Unsupported},
				{"witness not dropped", map[string]reply{"control DROP TABLE q_w": {err: serverError("1")}}, profile.Unverified},
			} {
				if c, observed, _ := isolation(t, d, tc.change); c.State != tc.want {
					t.Errorf("%s: %s, %s", tc.name, c.State, observed)
				}
			}
		})
	}
}

// A breach may have changed the protected object. Its owner repairs it.
func TestBreachIsUndoneByOwner(t *testing.T) {
	for kind, d := range dialects {
		for _, tc := range []struct{ allowed, undo string }{
			{"sandbox INSERT INTO other.", "business DELETE FROM other.witness WHERE"},
			{"sandbox CREATE TABLE other.", "business DROP TABLE other.q_"},
			{"sandbox CREATE VIEW q_", "sandbox DROP VIEW q_"},
		} {
			_, _, f := isolation(t, d, map[string]reply{tc.allowed: {}})
			if last := strings.Join(f.log[max(0, len(f.log)-2):], "\n"); !strings.Contains(last, tc.undo) {
				t.Errorf("%s: %s not undone", kind, tc.allowed)
			}
		}
	}
}

func TestOceanBaseGrantAudit(t *testing.T) {
	const usage, own = "GRANT USAGE ON *.* TO 'dbark_sandbox'", "GRANT SELECT, DROP ON `dbark_sandbox`.* TO 'dbark_sandbox'"
	confined := dialects["oceanbase_mysql"].Confined
	if !confined(usage + ";" + own) {
		t.Fatal("own database refused")
	}
	for _, rows := range []string{
		"", usage, own, own + ";" + own,
		"GRANT SELECT ON *.* TO 'dbark_sandbox';" + own,
		usage + ";" + own + " WITH GRANT OPTION",
		usage + ";" + own + ";GRANT SELECT ON `dbark_business`.* TO 'dbark_sandbox'",
		usage + ";GRANT SELECT ON `dbark_business`.* TO 'dbark_sandbox'",
		usage + ";GRANT SELECT ON `dbark_sandbox_2`.* TO 'dbark_sandbox'",
		usage + ";GRANT 'role'@'%' TO 'dbark_sandbox'",
	} {
		if confined(rows) {
			t.Error("accepted", rows)
		}
	}
}

func TestStepsNeedExactResults(t *testing.T) {
	d := Dialect{Code: testCode}
	var log []string
	var next []reply
	s := func(_ context.Context, stmt string, _ bool) (string, error) {
		log = append(log, stmt)
		if len(next) == 0 {
			return "", nil
		}
		r := next[0]
		next = next[1:]
		return r.rows, r.err
	}
	for _, tc := range []struct {
		name  string
		step  step
		reply reply
		want  error
		undo  bool
	}{
		{"match", step{SQL: "A{p}", Want: "{p}|1", Undo: "U{p}"}, reply{rows: "q|1"}, nil, true},
		{"mismatch", step{SQL: "A", Want: "1", Undo: "U"}, reply{rows: "2"}, errResult, true},
		{"refused", step{SQL: "A", Code: "42", Undo: "U"}, reply{err: serverError("42")}, nil, false},
		{"refused otherwise", step{SQL: "A", Code: "42", Undo: "U"}, reply{err: serverError("43")}, errRefusal, false},
		{"allowed", step{SQL: "A", Code: "42", Undo: "U"}, reply{}, errAllowed, true},
		{"expected warning", step{SQL: "A", Warn: "125", Undo: "U"}, reply{err: Warning("125")}, nil, true},
		{"missing warning", step{SQL: "A", Warn: "125", Undo: "U"}, reply{}, errResult, true},
		{"unexpected warning", step{SQL: "A", Undo: "U"}, reply{err: Warning("125")}, errResult, true},
	} {
		log, next = nil, []reply{tc.reply}
		err := d.run(t.Context(), s, s, "q", []step{tc.step})
		if !errors.Is(err, tc.want) || err != nil && tc.want == nil || (len(log) == 2) != tc.undo {
			t.Errorf("%s: %v, %v", tc.name, err, log)
		}
	}
	log, next = nil, []reply{{}, {err: serverError("1")}}
	if err := d.run(t.Context(), s, s, "q", []step{{SQL: "A", Undo: "U"}}); !errors.Is(err, errCleanup) {
		t.Fatal("failed cleanup ignored")
	}
}

func TestModeRulesOutEveryItem(t *testing.T) {
	r := &profile.Report{Profile: profile.Profile{Capabilities: map[string]profile.Capability{}}, Evidence: profile.Evidence{Observations: map[string]string{}}}
	Declare(r)
	Mode(r, "", "pg")
	if c := r.Profile.Capabilities["prog_instance_mode"]; c.State != profile.Unverified {
		t.Fatal("unread mode decided the verdict")
	}
	Mode(r, "oracle", "pg")
	for _, k := range profile.ProgramItems {
		if c := r.Profile.Capabilities[k]; c.State != profile.Unsupported || !strings.Contains(r.Evidence.Observations[k], "oracle") {
			t.Error("item left open in the wrong mode", k)
		}
	}
	// The probe must not touch a server in this state.
	dialects["kingbasees"].Probe(t.Context(), r, Accounts{}, "q")
}

func TestProbeStopsOnOccupiedSandbox(t *testing.T) {
	for kind, d := range dialects {
		f := &server{dialect: d, change: map[string]reply{"sandbox " + d.Empty: {rows: "1"}}}
		r := &profile.Report{Profile: profile.Profile{Capabilities: map[string]profile.Capability{}}, Evidence: profile.Evidence{Observations: map[string]string{}}}
		Declare(r)
		Mode(r, "x", "x")
		d.Probe(t.Context(), r, f.accounts(), "q")
		if len(f.log) != 1 || r.Profile.Capabilities["prog_sandbox_workspace"].State != profile.Unverified {
			t.Errorf("%s: changed an occupied sandbox", kind)
		}
	}
}

// Every adapter must decide every item, each under a declared name.
func TestDialectsCoverAllItems(t *testing.T) {
	shared := []string{"prog_instance_mode", "prog_sandbox_workspace", "prog_sandbox_isolation", "prog_function_list"}
	for kind, d := range dialects {
		seen := map[string]bool{}
		for _, k := range shared {
			seen[k] = true
		}
		for _, it := range d.Items {
			if seen[it.Name] || it.State == profile.Unverified || it.Limit == "" || it.Observed == "" || len(it.Steps) == 0 {
				t.Errorf("%s: incomplete %s", kind, it.Name)
			}
			seen[it.Name] = true
		}
		for _, k := range profile.ProgramItems {
			if !seen[k] {
				t.Errorf("%s: missing %s", kind, k)
			}
		}
		if len(seen) != len(profile.ProgramItems) {
			t.Errorf("%s: undeclared item", kind)
		}
	}
}

func TestResolveKeepsOnlyExecutedCalls(t *testing.T) {
	var sent []string
	s := func(_ context.Context, stmt string, _ bool) (string, error) {
		sent = append(sent, stmt)
		if strings.Contains(stmt, "NOPE") {
			return "", serverError("1305")
		}
		return "1", nil
	}
	got, err := resolve(t.Context(), s, testCode, "COUNT(*)\nNOPE(1)\nSQLCODE := BEGIN X; END;\ncurrent_date\n")
	if err != nil || strings.Join(got, ",") != "COUNT,SQLCODE,current_date" || sent[2] != "BEGIN X; END;" {
		t.Fatal(got, sent, err)
	}
	lost := func(context.Context, string, bool) (string, error) { return "", errors.New("broken pipe") }
	if _, err := resolve(t.Context(), lost, testCode, "COUNT(*)"); err == nil {
		t.Fatal("lost connection shortened the list")
	}
}
