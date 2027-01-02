//go:build dm8

package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Two agents share one prog directory and one sandbox. Without locks each
// compile would take the other's new object for a foreign one.
func TestProgQueueSQLServerDM8(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" || os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("requires SQL Server and DM8")
	}
	dm := testkit.StartDM8(t)
	dm.PreparePrograms(t)
	dsn, ca := dm.Gateway(t)
	box, witness := dm.ProgramURLs(dsn)
	p := startProg(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca)
	p.env = append(p.env, "BOX35="+box, "WIT35="+witness)
	extra := "USE prog35\nGO\n"
	for _, name := range []string{"fn_a", "fn_b"} {
		extra += "CREATE FUNCTION dbo." + name + "(@x int) RETURNS int AS BEGIN RETURN @x /* NEVER_LOG_35 */ END\nGO\n"
	}
	p.db.SQL(t, extra)
	for _, args := range [][]string{{"inspect", "--config", "migration.yaml", "--out", "inv2.json"}, {"plan", "--config", "migration.yaml", "--inventory", "inv2.json", "--out", "approved2"}} {
		p.bin.RunIn(t, p.dir, p.env, args...)
	}
	var approved plan.Plan
	if json.Unmarshal([]byte(readFile(t, filepath.Join(p.dir, "approved2/plan.json"))), &approved) != nil {
		t.Fatal("plan")
	}
	p.run(t, 0, "inspect", "--config", "migration.yaml")
	p.run(t, 0, "triage")
	// A procedure and scalar functions share the same registered fixtures.
	p.run(t, 0, "workspace", "init", "--config", "migration.yaml", "--plan", "approved2/plan.json", "--expected-plan-hash", approved.PlanHash)
	p.run(t, 0, "sandbox", "init", "--config", "migration.yaml")
	a := p.agent
	a.Env = []string{"BOX35=" + box}

	drafts := map[string]string{
		"[dbo].[fn_net]": goodNet, "[dbo].[fn_total]": goodTotal, "[dbo].[fn_a]": queueTarget("fn_a"), "[dbo].[fn_b]": queueTarget("fn_b"),
		"[dbo].[p_plain]": `CREATE PROCEDURE "p_plain" AS BEGIN SELECT "id" FROM "Orders"; END;`,
	}
	var mu sync.Mutex
	var finished []string
	holding := map[string]testkit.Agent{}
	waited := false
	var start, wg sync.WaitGroup
	start.Add(2)
	for _, name := range []string{"agent-1", "agent-2"} {
		wg.Go(func() {
			ready := sync.OnceFunc(start.Done)
			defer ready()
			deadline := time.Now().Add(3 * time.Minute)
			for time.Now().Before(deadline) {
				me, task, out := a.Next(t, name)
				switch out.Code {
				case 4: // the other agent holds what is left
					mu.Lock()
					all := len(finished) == len(drafts)
					mu.Unlock()
					if all {
						return
					}
					time.Sleep(100 * time.Millisecond)
					continue
				case 0:
				default:
					t.Errorf("next: %+v", out)
					return
				}
				me.Write(t, task.ID, "target.sql", drafts[task.Name])
				if out := me.Gate(t, "lint", task.ID); out.Code != 0 {
					t.Errorf("lint %s: %+v", task.Name, out)
					return
				}
				ready()
				start.Wait() // the first two compiles begin together
				c := me.Gate(t, "compile", task.ID, "--config", "migration.yaml")
				mu.Lock()
				finished = append(finished, task.Name)
				waited = waited || strings.Contains(c.Stderr, "waiting for another dbark command")
				mu.Unlock()
				if c.Code != 0 {
					t.Errorf("compile %s: %+v", task.Name, c)
					return
				}
				// There is no twin here. A released object would come back
				// for its test, which TestDifftestCorpus covers.
				mu.Lock()
				holding[task.ID] = me
				mu.Unlock()
			}
			t.Error("no end")
		})
	}
	wg.Wait()
	if len(finished) != len(drafts) || !slices.Contains(finished, "[dbo].[p_plain]") || slices.Index(finished, "[dbo].[fn_total]") < slices.Index(finished, "[dbo].[fn_net]") || !waited {
		t.Fatalf("finished %v, waited %v", finished, waited)
	}
	for id, me := range holding {
		if out := me.Gate(t, "release", id); out.Code != 0 {
			t.Fatalf("release: %+v", out)
		}
	}
	valid := `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_NAME IN ('fn_net','fn_total','fn_a','fn_b','Orders') AND STATUS='VALID' AND OBJECT_TYPE IN ('FUNCTION','TABLE'))=5`
	dm.AssertSQL(t, valid)
	dm.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_TYPE='PROCEDURE' AND OBJECT_NAME='p_plain' AND STATUS='VALID')=1`)
	dm.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_TYPE='TABLE' AND SUBSTR(OBJECT_NAME,1,9)='DBARK_TX_')=1`)
	dm.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_TYPE IN ('FUNCTION','TABLE','PROCEDURE'))=7`)

	// Kill a compile at several moments. Somebody else ends its claim and
	// finishes the object. No lock and no object may be in the way.
	for _, delay := range []time.Duration{0, 100 * time.Millisecond, 400 * time.Millisecond} {
		a.Write(t, "dbo.fn_a", "target.sql", queueTarget("fn_a")+"-- "+delay.String()+"\n")
		me, task, out := a.Next(t, "killed", "dbo.fn_a")
		if out.Code != 0 || task.Name != "[dbo].[fn_a]" || task.State != "drafting" {
			t.Fatalf("next: %+v", out)
		}
		cmd := exec.Command(string(p.bin), "prog", "compile", task.ID, "--config", "migration.yaml", "--claim", me.Claim)
		cmd.Dir, cmd.Env = p.dir, append(os.Environ(), a.Env...)
		pipe, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := pipe.Read(make([]byte, 1)); err != nil { // it reached the sandbox
			t.Fatal(err)
		}
		time.Sleep(delay)
		cmd.Process.Kill()
		cmd.Wait()

		var s struct {
			Claims []struct {
				ClaimID string `json:"claim_id"`
			}
		}
		if out := a.CLI(t, "status"); out.Code != 0 || json.Unmarshal([]byte(out.Stdout), &s) != nil || len(s.Claims) != 1 {
			t.Fatalf("status: %+v", out)
		}
		if out := a.CLI(t, "release", task.ID, "--force", s.Claims[0].ClaimID); out.Code != 0 {
			t.Fatalf("release: %+v", out)
		}
		if c := a.Gate(t, "compile", task.ID, "--config", "migration.yaml"); c.Code != 0 {
			t.Fatalf("killed after %s: %+v", delay, c)
		}
	}
	dm.AssertSQL(t, valid)
}
