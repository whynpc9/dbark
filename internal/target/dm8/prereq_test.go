//go:build dm8

package dm8

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/prog/bundle"
	"github.com/whynpc9/dbark/internal/prog/deploy"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestPrerequisiteViewDependency(t *testing.T) {
	var p plan.Plan
	o := plan.Entry{Object: catalog.Object{StableID: "id", Name: "f"}, Names: &plan.NameMap{Name: "prefix_f"}}
	check := func(kind, target string) {
		t.Helper()
		o.Kind = kind
		got, ok := viewDependencyKey(p, o)
		if ok != (target != "") || ok && got != (objectKey{target, "prefix_f"}) {
			t.Fatal("wrong physical dependency", kind, got)
		}
	}
	check("table", "TABLE")
	check("view", "VIEW")
	check("sql_scalar_function", "")
	const kind = "sql_scalar_function"
	u := bundle.Function{StableID: o.StableID, Kind: inventory.ScalarFunction, Name: o.PhysicalName()}
	p.Prerequisites = &bundle.Prerequisites{}
	p.Prerequisites.Units = []bundle.Function{u}
	check(kind, "FUNCTION")
	check(inventory.ScalarFunction, "")
	for _, change := range []func(*bundle.Function){
		func(f *bundle.Function) { f.StableID = "other" },
		func(f *bundle.Function) { f.Name = o.Name },
		func(f *bundle.Function) { f.Kind = inventory.Procedure },
	} {
		p.Prerequisites.Units[0] = u
		change(&p.Prerequisites.Units[0])
		check(kind, "")
	}
}

func TestPrerequisiteJournal(t *testing.T) {
	step := func(id, name string) initialStep {
		c := creation{kind: "FUNCTION", id: artifact.SHA256([]byte(id)), name: name, hash: artifact.SHA256([]byte(name))}
		return initialStep{creation: c, function: &deploy.Unit{}}
	}
	steps := []initialStep{step("first", "f"), step("second", "g")}
	j := newPrerequisiteJournal(steps)
	valid := func(want, controls bool) {
		t.Helper()
		if j.valid(steps, controls) != want {
			t.Fatal("wrong prefix verdict", j)
		}
	}
	valid(true, false)
	valid(false, true)
	j.Steps[1].State = "INTENT"
	valid(false, false)
	j.Steps[1].State = "PENDING"
	j.Steps[0].State = "INTENT"
	valid(true, false)
	j.Steps[0].Physical = 10
	valid(false, false)
	j.Steps[0].State = "EXPECTED"
	valid(true, false)
	valid(false, true)
	j.Steps[1].State = "EXPECTED"
	valid(false, false)
	j.Steps[1].Physical = 10
	valid(false, true)
	j.Steps[1].Physical = 20
	valid(true, true)
	slices.Reverse(j.Steps)
	valid(false, true)
	slices.Reverse(j.Steps)
	j.Steps[0].Hash = steps[1].hash
	valid(false, false)
	j.Steps[0].Hash = steps[0].hash
	j.Version++
	valid(false, true)
	if (*prerequisiteJournal)(nil).valid(steps, false) || !(*prerequisiteJournal)(nil).valid(nil, true) {
		t.Fatal("legacy bootstrap mismatch")
	}

	for i := range steps {
		steps[i].physical = int64((i + 1) * 10)
		steps[i].published = true
	}
	objects := func() map[objectKey]int64 { return map[objectKey]int64{{"FUNCTION", "f"}: 10, {"FUNCTION", "g"}: 20} }
	if _, err := matchPrefix(objects(), steps, true, false); err != nil {
		t.Fatal("fresh ledger cannot enroll confirmed prefix")
	}
	if _, err := matchPrefix(objects(), steps, false, true); err != nil {
		t.Fatal("confirmed prefix mismatch")
	}
	replaced := objects()
	replaced[objectKey{"FUNCTION", "g"}] = 21
	if _, err := matchPrefix(replaced, steps, false, true); err == nil {
		t.Fatal("adopted replacement")
	}
	extra := objects()
	extra[objectKey{"TABLE", "f"}] = 22
	if _, err := matchPrefix(extra, steps, true, false); err == nil {
		t.Fatal("extra namespace object")
	}
}

func TestPrerequisiteBootstrapBound(t *testing.T) {
	dir := t.TempDir()
	id := load.Identity{RunID: "journal"}
	j, err := readBootstrap(dir, id)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cannot initialize journal")
	}
	path := filepath.Join(dir, "bootstrap.json")
	save := func() {
		t.Helper()
		j.Hash = j.digest()
		if err := artifact.ReplaceJSON(path, j); err != nil {
			t.Fatal(err)
		}
	}
	save()
	raw, err := os.ReadFile(path)
	if err != nil || os.WriteFile(path, append(raw, bytes.Repeat([]byte(" "), 1<<16)...), 0600) != nil {
		t.Fatal("cannot pad journal")
	}
	if _, err := readBootstrap(dir, id); err == nil {
		t.Fatal("oversized legacy journal accepted")
	}

	var steps []initialStep
	for i := range 512 {
		s := fmt.Sprintf("%064x", i)
		steps = append(steps, initialStep{creation: creation{id: s, hash: artifact.SHA256([]byte(s))}})
	}
	j.Prerequisites = newPrerequisiteJournal(steps)
	save()
	if got, err := readBootstrap(dir, id); err != nil || !got.Prerequisites.valid(steps, false) {
		t.Fatal("valid extended journal refused")
	}
	j.Steps[0].PhysicalID = 3
	save()
	if _, err := readBootstrap(dir, id); err == nil {
		t.Fatal("control created before function publication")
	}
	for i := range j.Prerequisites.Steps {
		j.Prerequisites.Steps[i].Physical = int64(10 + i)
		j.Prerequisites.Steps[i].State = "EXPECTED"
	}
	save()
	if _, err := readBootstrap(dir, id); err != nil {
		t.Fatal("completed prefix refused")
	}
	original := j.Prerequisites.Steps[0]
	for _, change := range []func(*functionProof){
		func(p *functionProof) { p.ID = "" },
		func(p *functionProof) { p.Hash = "not a digest" },
		func(p *functionProof) { p.ID = j.Prerequisites.Steps[1].ID },
		func(p *functionProof) { p.Physical = j.Prerequisites.Steps[1].Physical },
	} {
		change(&j.Prerequisites.Steps[0])
		save()
		if _, err := readBootstrap(dir, id); err == nil {
			t.Fatal("malformed or duplicate step accepted without decrypted plan")
		}
		j.Prerequisites.Steps[0] = original
	}
	j.Prerequisites.Version++
	save()
	if _, err := readBootstrap(dir, id); err == nil {
		t.Fatal("unknown journal version accepted")
	}
}

// Check what DM8 actually permits in DEFAULT and what the catalog proves.
// DETERMINISTIC is independent from FOR CALCULATE.
func TestPrereqDM8DefaultCapability(t *testing.T) {
	if os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("run make integration-prog-prereq")
	}
	dm := testkit.StartDM8(t)
	dm.Admin(t, "GRANT CREATE PROCEDURE TO DBARK_PROBE;")
	dsn, ca := dm.Gateway(t)
	e, err := parse(dsn, ca)
	if err != nil {
		t.Fatal("fixture route unavailable")
	}
	db := e.pool()
	defer db.Close()
	ctx := t.Context()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal("cannot open test connection")
	}
	defer conn.Close()
	for _, stmt := range []string{
		`CREATE FUNCTION "f0"() RETURN INT DETERMINISTIC AS BEGIN RETURN 1; END;`,
		`CREATE FUNCTION "f1"(X INT) RETURN INT DETERMINISTIC AS BEGIN RETURN X; END;`,
		`CREATE TABLE "builtin" (n INT DEFAULT ABS(-1))`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal("capability control failed", code(err))
		}
	}
	for i, exp := range []string{`"DBARK_PROBE"."f0"()`, `"DBARK_PROBE"."f1"(1)`, `"f1"(1)`} {
		if _, err := conn.ExecContext(ctx, `CREATE TABLE "unsupported" (n INT DEFAULT `+exp+")"); code(err) != -2670 {
			t.Fatal("unmeasured DEFAULT capability", i, code(err))
		}
	}
	t.Log("built-in accepted, three ordinary UDF defaults refused with DM8 -2670")
	for _, tc := range []struct{ name, params, result, argument string }{
		{"calc0", " RETURN INT", "17", ""},
		{"calc1", "() RETURN INT DETERMINISTIC", "17", ""},
		{"calc2", "(X INT) RETURN INT", "X+1", "16"},
		{"calc3", "(X INT) RETURN INT DETERMINISTIC", "X+1", "16"},
		{"calc4", "(X INT) RETURN INT DETERMINISTIC", `"calc3"(X)`, "16"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			create := `CREATE FUNCTION "` + tc.name + `" /*dbark_prog_test*/ FOR CALCULATE` + tc.params + ` AS BEGIN RETURN ` + tc.result + `; END;`
			exp := `"DBARK_PROBE"."` + tc.name + `"(` + tc.argument + ")"
			table := ident("use_" + tc.name)
			for i, stmt := range []string{create, `CREATE TABLE ` + table + ` (ID INT, N INT DEFAULT (` + exp + "))",
				`INSERT INTO ` + table + ` (ID) VALUES(1)`, `INSERT INTO ` + table + ` VALUES(2,DEFAULT)`, `INSERT INTO ` + table + ` VALUES(3,NULL)`} {
				if _, err := conn.ExecContext(ctx, stmt); err != nil {
					t.Fatal("calculation function control failed", i, code(err))
				}
			}
			var stored, actual string
			var count int
			if conn.QueryRowContext(ctx, "SELECT TEXT FROM USER_SOURCE WHERE NAME=?", tc.name).Scan(&stored) != nil || afterRoutine(stored, "function") != afterRoutine(create, "function") {
				t.Fatal("stored modifiers differ")
			}
			if err := conn.QueryRowContext(ctx, `SELECT DATA_DEFAULT FROM USER_TAB_COLS WHERE TABLE_NAME=? AND COLUMN_NAME='N'`, "use_"+tc.name).Scan(&actual); err != nil {
				t.Fatal("default readback failed", code(err))
			}
			e, reason := structure.ParseCalls(structure.Default, actual)
			if canonical, err := e.SQL(); reason != "" || err != nil || canonical != exp {
				t.Fatal("qualified expression differs", reason)
			}
			if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE (ID IN (1,2) AND N=17) OR (ID=3 AND N IS NULL)`).Scan(&count); err != nil || count != 3 {
				t.Fatal("DEFAULT or NULL semantics differ")
			}
		})
	}
	var count int
	if conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM USER_DEPENDENCIES WHERE NAME='calc4' AND TYPE='FUNCTION' AND REFERENCED_OWNER=USER AND REFERENCED_TYPE='FUNCTION' AND REFERENCED_NAME='calc3'`).Scan(&count) != nil || count != 1 {
		t.Fatal("missing nested calculation dependency")
	}
}
