package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Every source definition contains this literal. It must never be printed.
const progMarker = "NEVER_LOG_35"

const progSource = `SET QUOTED_IDENTIFIER ON
GO
CREATE TABLE dbo.Orders (id int NOT NULL PRIMARY KEY, amount decimal(19,4) NOT NULL, rate decimal(5,4) NOT NULL)
GO
CREATE FUNCTION dbo.fn_net(@amount decimal(19,4), @rate decimal(5,4)) RETURNS decimal(19,4) AS
BEGIN
  IF @rate IS NULL OR @rate = 0 /* NEVER_LOG_35 */ RETURN @amount
  RETURN @amount * (1 - @rate)
END
GO
CREATE FUNCTION dbo.fn_total(@id int) RETURNS decimal(19,4) AS
BEGIN
  DECLARE @v decimal(19,4) = 0
  SELECT @v = @v + dbo.fn_net(amount, rate) FROM dbo.Orders WHERE id = @id AND 'NEVER_LOG_35' <> ''
  RETURN @v
END
GO
CREATE PROCEDURE dbo.p_dynamic AS EXEC ('SELECT ''NEVER_LOG_35''')
GO
CREATE PROCEDURE dbo.p_remote AS SELECT 'NEVER_LOG_35' FROM other35.dbo.t
GO
CREATE PROCEDURE dbo.p_plain AS SELECT id FROM dbo.Orders WHERE 'NEVER_LOG_35' <> ''
GO
`

// Correct and wrong translations that the scripted agent submits.
const (
	goodNet = `-- NEVER_LOG_35 discount
CREATE FUNCTION "fn_net"("AMOUNT" DECIMAL(19,4), "RATE" DECIMAL(5,4)) RETURN DECIMAL(19,4) AS
BEGIN
  IF RATE IS NULL OR RATE = 0 THEN
    RETURN AMOUNT;
  END IF;
  RETURN AMOUNT * (1 - RATE);
END;
`
	goodTotal = `CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS
  V DECIMAL(19,4) := 0;
BEGIN
  SELECT COALESCE(SUM("fn_net"("amount", "rate")), 0) INTO V FROM "Orders" WHERE "id" = ID;
  RETURN V; -- 中文 comment
END;
`
)

const progAccounts = `programs:
  sandbox: {dsn_env: BOX35, namespace: DBARK_SANDBOX}
  witness: {dsn_env: WIT35, namespace: DBARK_BUSINESS, table: DBARK_WITNESS}
`

type progRun struct {
	db      testkit.Database
	bin     testkit.Binary
	dir     string
	env     []string // operator: every credential
	agent   testkit.Agent
	hash    string
	private []string
}

func (p *progRun) check(t testing.TB, out testkit.Output) {
	t.Helper()
	for _, marker := range append([]string{progMarker, "sqlserver://", "dm+tls://", "SELECT ", p.db.Password}, p.private...) {
		if strings.Contains(out.Stdout+out.Stderr, marker) {
			t.Fatalf("sensitive text %.12q in output", marker)
		}
	}
}

// run is the operator. It returns the decoded JSON document.
func (p *progRun) run(t *testing.T, code int, args ...string) map[string]any {
	t.Helper()
	out := p.bin.RunIn(t, p.dir, p.env, append(append([]string{"prog"}, args...), "--json")...)
	p.check(t, out)
	if out.Code != code {
		t.Fatalf("prog %v: expected %d, got %+v", args, code, out)
	}
	var v map[string]any
	if out.Stdout != "" && json.Unmarshal([]byte(out.Stdout), &v) != nil {
		t.Fatalf("prog %v: invalid JSON", args)
	}
	return v
}

// startProg prepares a source database, an approved plan and a triaged
// inventory. The plan stays blocked because it cannot create the programs.
func startProg(t *testing.T, bin testkit.Binary, dsn, ca string) *progRun {
	t.Helper()
	return startProgWith(t, bin, dsn, ca, progSource, "")
}

// startProgWith takes the objects of the source database and more lines for
// the programs section.
func startProgWith(t *testing.T, bin testkit.Binary, dsn, ca, source, accounts string) *progRun {
	t.Helper()
	return startProgData(t, bin, dsn, ca, source, accounts, false)
}

func startProgData(t *testing.T, bin testkit.Binary, dsn, ca, source, accounts string, prereq bool) *progRun {
	t.Helper()
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, "CREATE DATABASE prog35\nGO\nCREATE DATABASE other35\nGO\nUSE prog35\nGO\n"+source)
	profile, err := filepath.Abs("../../evidence/programmability/dm8/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	p := &progRun{db: db, bin: bin, dir: t.TempDir()}
	if err := os.Mkdir(filepath.Join(p.dir, "drafts"), 0o700); err != nil {
		t.Fatal(err)
	}
	p.env = []string{"SRC35=" + strings.Replace(db.DSN("sa", db.Password), "database=master", "database=prog35", 1), "DST35=" + dsn}
	yaml := `format_version: 1
source: {kind: sqlserver, dsn_env: SRC35, schemas: [dbo], ca_file: '` + db.CAFile + `'}
target: {` + dboMapping + `kind: dm8, dsn_env: DST35, namespace: DBARK_PROBE, ca_file: '` + ca + `', profile_file: '` + profile + `'}
security: {encryption_key_env: KEY35}
` + progAccounts + strings.ReplaceAll(accounts, "CA_FILE", db.CAFile)
	write := func(text string) { writeFile(t, filepath.Join(p.dir, "migration.yaml"), []byte(text)) }
	write(yaml)
	cli := func(code int, args ...string) string {
		out := p.bin.RunIn(t, p.dir, p.env, args...)
		if out.Code != code {
			t.Fatalf("%v: expected %d, got %+v", args, code, out)
		}
		return out.Stdout
	}
	cli(0, "inspect", "--config", "migration.yaml", "--out", "inv.json")
	// The operator approves whatever the fixture tables need. An approval
	// quotes a hash from the plan before it.
	var got plan.Plan
	for round, done := 0, false; !done; round++ {
		out := filepath.Join("drafts", fmt.Sprint(round))
		cli(3, "plan", "--config", "migration.yaml", "--inventory", "inv.json", "--out", out)
		got = plan.Plan{}
		if json.Unmarshal([]byte(readFile(t, filepath.Join(p.dir, out, "plan.json"))), &got) != nil {
			t.Fatal("invalid plan")
		}
		done = true
		types, changes := []string{}, []config.StructureApproval{}
		for _, o := range got.Objects {
			if o.TypeApprovalHash != "" {
				types = append(types, o.TypeApprovalHash)
			}
			for _, c := range o.Changes {
				changes = append(changes, config.StructureApproval{ObjectID: c.ObjectID, Column: c.Column, Action: c.Action, Approval: config.Approval{Ref: "DB-35", Hash: c.Hash}})
			}
			// A trigger host or a function caller needs separate evidence.
			// Only skip the initial draft here. Recheck the approved scope.
			if triggerHost(o, got.Objects) || prereq && o.Kind == "table" && o.Decision == plan.Blocked && got.FormatVersion == plan.PrereqVersion {
				continue
			}
			if o.Kind == "table" && o.Decision != plan.Auto {
				done = false
				if o.Decision != plan.OverrideRequired || round == 3 {
					t.Fatalf("fixture table is %s: %v", o.Decision, o.Reasons)
				}
			}
		}
		if done {
			if err := os.Rename(filepath.Join(p.dir, out), filepath.Join(p.dir, "approved")); err != nil {
				t.Fatal(err)
			}
			break
		}
		policy, err := json.Marshal(map[string]any{"type_approvals": types, "structure_approvals": changes})
		if err != nil {
			t.Fatal(err)
		}
		write(yaml + "policy: " + string(policy) + "\n")
	}
	p.hash = got.PlanHash
	p.agent = testkit.Agent{Binary: bin, Dir: p.dir, Prog: "prog", Config: "migration.yaml", Check: p.check}
	return p
}

func (p *progRun) initArgs(objects ...string) []string {
	return append(append([]string{"workspace", "init"}, objects...), "--config", "migration.yaml", "--plan", "approved/plan.json", "--expected-plan-hash", p.hash)
}

func appendTo(t *testing.T, path, text string) (restore func()) {
	t.Helper()
	old := readFile(t, path)
	writeFile(t, path, []byte(old+text))
	return func() { writeFile(t, path, []byte(old)) }
}

func triggerHost(o plan.Entry, entries []plan.Entry) bool {
	return (o.Kind == "table" || o.Kind == "view") && slices.Contains(o.Features, "dependent_object") &&
		slices.ContainsFunc(entries, func(t plan.Entry) bool { return t.Kind == "sql_trigger" && t.Parent == o.Name && t.Schema == o.Schema })
}
