//go:build dm8 && linux

package main_test

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/workspace"
	"github.com/whynpc9/dbark/internal/testkit"
)

const readonlySource = `SET QUOTED_IDENTIFIER ON
SET ANSI_NULLS ON
GO
ALTER DATABASE SCOPED CONFIGURATION SET TSQL_SCALAR_UDF_INLINING = OFF
GO
CREATE TABLE dbo.canary40(id int PRIMARY KEY)
INSERT dbo.canary40 VALUES(51)
GO
CREATE FUNCTION dbo.pure40(@x int) RETURNS int AS BEGIN RETURN @x+1 END
GO
CREATE FUNCTION dbo.other40(@x int) RETURNS int AS BEGIN RETURN @x+1 END
GO
CREATE FUNCTION dbo.read40(@x int) RETURNS int AS BEGIN RETURN (SELECT MAX(id) FROM dbo.canary40) END
GO
CREATE PROCEDURE dbo.write40 AS INSERT dbo.canary40 VALUES (52)
GO
`

const readonlyTarget = `CREATE FUNCTION "pure40"(X INT) RETURN INT AS
BEGIN
  RETURN X+1;
END;
`

const readonlyCases = `format_version: 1
object: dbo.pure40
cases:
- name: simple
  call: {arguments: {x: 918273644}}
  observe: {return: true}
`

const readonlyObject = "dbo.pure40"

func operatorKey(t *testing.T) string {
	t.Helper()
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		t.Fatal("fixture key")
	}
	return base64.StdEncoding.EncodeToString(k[:])
}

type readonlyRun struct {
	*diffRun
	operator         testkit.Agent
	reader, key, box string
	path             string
}

// These are two fresh testkit containers, with no twin and no stored
// credentials. Only the setup connection changes the test database's mode.
func startReadonly(t *testing.T) *readonlyRun {
	t.Helper()
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("requires local SQL Server and DM8 fixtures")
	}
	dm := testkit.StartDM8(t)
	dm.PreparePrograms(t)
	dsn, ca := dm.Gateway(t)
	box, witness := dm.ProgramURLs(dsn)
	d := &diffRun{dm: dm, progRun: startProgWith(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca, readonlySource, "")}
	d.src = strings.TrimPrefix(d.env[0], "SRC35=")
	d.env = append(d.env, "BOX35="+box, "WIT35="+witness)
	d.run(t, 0, "inspect", "--config", "migration.yaml")
	d.run(t, 0, "triage")
	d.run(t, 0, d.initArgs()...)
	d.run(t, 0, "sandbox", "init", "--config", "migration.yaml")
	d.db.SQL(t, "CREATE LOGIN reader40 WITH PASSWORD='"+d.db.Password+"'\nGO\n"+`
USE prog35
GO
CREATE USER reader40 FOR LOGIN reader40
GRANT VIEW DEFINITION TO reader40
GRANT SELECT ON sys.sql_expression_dependencies TO reader40
GRANT EXECUTE ON SCHEMA::dbo TO reader40
GO`)
	r := &readonlyRun{diffRun: d, operator: d.agent, key: operatorKey(t), box: box,
		reader: strings.Replace(d.db.DSN("reader40", d.db.Password), "database=master", "database=prog35", 1)}
	d.private = []string{r.key, "918273644", "918273645"}
	d.a = d.agent
	d.a.Env = []string{"BOX35=" + box, "SRC35=", "KEY35=", "DST35=", "WIT35=", "TWIN35="}
	r.operator.Env = []string{"SRC35=" + r.reader, "KEY35=" + r.key, "BOX35=" + box, "DST35=", "WIT35=", "TWIN35="}
	r.path = d.a.Workspace(t, readonlyObject)
	d.a.Write(t, readonlyObject, "tests/basic.yaml", readonlyCases)
	d.compile(t, readonlyObject, readonlyTarget)
	return r
}

func (r *readonlyRun) command(t *testing.T, a testkit.Agent, code int, args ...string) testkit.Output {
	t.Helper()
	out := a.CLI(t, r.config(args...)...)
	if out.Code != code {
		t.Fatalf("%s expected %d, got %d (%s)", args[0], code, out.Code, out.Stderr)
	}
	return out
}

func (r *readonlyRun) approve(t *testing.T, code int, answer func() string) string {
	t.Helper()
	out := r.bin.RunTTYWith(t, r.dir, r.operator.Env, "to authorize: ", answer, "prog", "readonly", "approve", readonlyObject, "--config", "migration.yaml", "--approver", "operator40", "--reason", "synthetic inputs", "--json")
	r.check(t, out)
	if out.Code != code {
		t.Fatalf("approval expected %d, got %d (%s)", code, out.Code, out.Stderr)
	}
	if code != 0 {
		if out.Stdout != "" {
			t.Fatal("refusal returned an approval")
		}
		return ""
	}
	data := r.privateFile(t, workspace.ReadonlyApprovalFile)
	hash := artifact.SHA256(data)
	if !strings.Contains(out.Stdout, hash) || !strings.Contains(out.Stderr, difftest.ProductionReadonly) || !strings.Contains(out.Stderr, "5000 ms") {
		t.Fatal("approval lacks operator evidence")
	}
	return hash
}

func (r *readonlyRun) privateFile(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join(r.path, name)
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("missing or public report", name)
	}
	text := readFile(t, path)
	for _, protected := range append([]string{r.reader, r.db.Password, r.box, "sqlserver://", "dm+tls://"}, r.private...) {
		if strings.Contains(text, protected) {
			t.Fatal("plain text in protected report", name)
		}
	}
	return []byte(text)
}

func (r *readonlyRun) tested(t *testing.T, approval string) string {
	t.Helper()
	out := r.command(t, r.operator, 0, "test", readonlyObject, "--production-readonly")
	var report difftest.Report
	if artifact.Decode(r.privateFile(t, workspace.ResultFile("test")), &report) != nil || !report.Passed() || !report.Withheld ||
		report.SourceSide != difftest.ProductionReadonly || report.ReadonlyApproval != approval || report.Twin != "" ||
		report.Inputs[workspace.InReadonlyApproval] != approval || report.Inputs[workspace.InSourceSide] != report.SourceSide || report.Inputs[workspace.InTwin] != "" ||
		!strings.Contains(out.Stdout, report.SourceSide) || !strings.Contains(out.Stdout, approval) || len(report.Cases) != 1 {
		t.Fatal("missing production test provenance")
	}
	seen := map[string]bool{}
	for _, list := range [][]difftest.Observed{report.Cases[0].Source, report.Cases[0].Target} {
		if len(list) < 2 {
			t.Fatal("insufficient observations")
		}
		for _, o := range list {
			if o.Kind != "value" || o.Value != "" || o.Message != "" || len(o.ValueMAC) != 64 || seen[o.ValueMAC] {
				t.Fatal("missing per-observation protection")
			}
			seen[o.ValueMAC] = true
		}
	}
	return report.ResultHash
}

func TestReadonlySQLServerDM8(t *testing.T) {
	r := startReadonly(t)
	const object = readonlyObject
	answer := func() string { return "READ ONLY [dbo].[pure40]" }
	test := func(a testkit.Agent, code int, side string) testkit.Output {
		t.Helper()
		return r.command(t, a, code, "test", object, "--production-readonly", "--side", side)
	}
	r.command(t, r.operator, 2, "test", object) // no twin, no production by default
	test(r.operator, 2, "target")
	test(r.operator, 7, "both")
	test(r.operator, 7, "source")
	r.command(t, r.operator, 7, "readonly", "approve", object) // not a terminal
	r.command(t, r.operator, 2, "readonly", "approve", object, "--yes")
	r.approve(t, 7, answer) // still writable
	r.db.SQL(t, "ALTER DATABASE prog35 SET READ_ONLY")
	r.approve(t, 7, func() string { return "READ ONLY [dbo].[other40]" })
	var restore func()
	r.approve(t, 7, func() string {
		restore = appendTo(t, filepath.Join(r.path, "tests/basic.yaml"), "# changed during prompt\n")
		return answer()
	})
	if restore == nil {
		t.Fatal("did not reach approval prompt")
	}
	restore()
	if _, err := os.Stat(filepath.Join(r.path, workspace.ReadonlyApprovalFile)); !os.IsNotExist(err) {
		t.Fatal("unexpected approval")
	}
	approval := r.approve(t, 0, answer)
	for _, name := range []string{"dbo.other40", "dbo.read40", "dbo.write40"} {
		r.command(t, r.operator, 7, "test", name, "--production-readonly")
	}
	wrong := r.operator
	wrong.Env = []string{"KEY35=" + operatorKey(t), "SRC35=" + r.reader}
	test(wrong, 7, "source")
	test(r.a, 7, "both") // ordinary agents have no source or key
	one := r.operator
	one.Env = []string{"SRC35=" + r.reader, "KEY35=" + r.key, "BOX35="}
	if out := test(one, 0, "source"); !strings.Contains(out.Stdout, `"state":"compiled"`) || !strings.Contains(out.Stdout, approval) {
		t.Fatal("source diagnosis incorrectly promoted or unlabeled")
	}
	var diag difftest.Diagnosis
	if artifact.Decode(r.privateFile(t, workspace.DiagnosisFile("source")), &diag) != nil || !diag.Complete() || !diag.Withheld || diag.ReadonlyApproval != approval ||
		diag.SourceSide != difftest.ProductionReadonly || diag.Twin != "" || len(diag.Cases) != 1 || len(diag.Cases[0].Observed[0].ValueMAC) != 64 {
		t.Fatal("missing production diagnosis provenance")
	}
	hash := r.tested(t, approval)
	if len(hash) != 64 || r.tested(t, approval) != hash {
		t.Fatal("cannot reproduce protected result")
	}
	before := r.evidence(t, r.path)
	test(one, 0, "source")
	if r.evidence(t, r.path) != before {
		t.Fatal("diagnosis changed the evidence")
	}
	r.command(t, r.operator, 2, "test", object)
	restore = appendTo(t, filepath.Join(r.path, "tests/basic.yaml"), "# suite changed\n")
	test(r.operator, 7, "both")
	test(one, 7, "source")
	restore()
	restore = appendTo(t, filepath.Join(r.path, "target.sql"), "-- translation changed\n")
	test(r.operator, 7, "both")
	restore()
	r.replayChecks(t, approval, hash)
	r.db.SQL(t, "ALTER DATABASE prog35 SET READ_WRITE")
	test(r.operator, 7, "source")
	r.twinChecks(t)
	r.db.SQL(t, "ALTER DATABASE prog35 SET READ_WRITE\nGO\nUSE prog35\nGO\nSET QUOTED_IDENTIFIER ON\nSET ANSI_NULLS ON\nGO\nALTER FUNCTION dbo.pure40(@x int) RETURNS int AS BEGIN RETURN @x+2 END\nGO\nUSE master\nGO\nALTER DATABASE prog35 SET READ_ONLY")
	test(r.operator, 7, "both")
	if r.db.SQL(t, "SELECT COUNT(*) FROM prog35.dbo.canary40 WHERE id=51") != "1" || r.db.SQL(t, "SELECT COUNT(*) FROM prog35.dbo.canary40") != "1" {
		t.Fatal("source canary changed")
	}
}
