//go:build dm8

package main_test

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
	"github.com/whynpc9/dbark/internal/testkit/progbench"
)

// Only checked-in synthetic input enters the source database. The data
// operator defers these exact program definitions in the table-only plan.
// No program is approved, excluded or deployed during the benchmark.
func startDMBenchmark(t *testing.T, corpus progbench.Corpus) *diffRun {
	t.Helper()
	t.Parallel()
	var source strings.Builder
	source.WriteString("SET QUOTED_IDENTIFIER ON\nSET ANSI_NULLS ON\nGO\n")
	for _, task := range corpus.Tasks {
		for _, file := range []string{"schema.sql", "source.sql"} {
			if b := corpus.Files[task.ID+"/"+file]; len(b) > 0 {
				source.Write(b)
				source.WriteString("\nGO\n")
			}
		}
	}
	dm := testkit.StartDM8(t)
	dm.PreparePrograms(t)
	dsn, ca := dm.Gateway(t)
	box, witness := dm.ProgramURLs(dsn)
	p := startProgWith(t, testkit.BuildTagged(t, "dbark", "dm8"), dsn, ca, source.String(), twinAccount)
	d := &diffRun{dm: dm, progRun: p, src: strings.TrimPrefix(p.env[0], "SRC35=")}
	d.restore(t, "twin35")
	twin := strings.Replace(d.src, "database=prog35", "database=twin35", 1)
	p.env = append(p.env, "BOX35="+box, "WIT35="+witness, "TWIN35="+twin)
	p.private = []string{"database=", "10.5", "中文"}
	d.a = p.agent
	d.a.Env = []string{"BOX35=" + box, "TWIN35=" + twin, "SRC35=", "DST35=", "WIT35=", "KEY35="}

	// Reuse the two-pass data-phase approvals from the CLI fixture, without
	// the deployment fixture's unrelated programs, signing keys or commands.
	m := &migration{db: p.db, bin: p.bin, dir: p.dir, env: p.env, private: p.private}
	f := &programFixture{diffRun: d, data: m}
	f.approveDataPlan(t, 9, len(corpus.Tasks), false)
	if !dmDeferred(m.plan, corpus.Tasks) {
		t.Fatal("unverified benchmark hosts or data-phase scope")
	}
	d.run(t, 0, d.config("inspect")...)
	d.run(t, 0, "triage")
	d.run(t, 0, d.initArgs()...)
	d.run(t, 0, d.config("sandbox", "init")...)
	d.run(t, 0, d.config("twin", "init")...)
	return d
}

func dmDeferred(p plan.Plan, tasks []progbench.Task) bool {
	if !p.Executable || p.DeferredTriggers == nil || p.DeferredTriggers.FormatVersion != plan.DeferredTriggerVersion {
		return false
	}
	want := map[string]progbench.Task{}
	for _, task := range tasks {
		want[task.Object] = task
	}
	if len(want) != len(tasks) {
		return false
	}
	hosts := map[string]string{}
	for _, o := range p.Objects {
		if o.Kind == "table" {
			if o.Decision != plan.Auto || o.Exclusion != nil {
				return false
			}
			hosts[o.Schema+"."+o.Name] = o.StableID
		}
	}
	num := 0
	for _, o := range p.Objects {
		if o.Decision != plan.Excluded {
			continue
		}
		name := o.Schema + "." + o.Name
		task, ok := want[name]
		if !ok || o.Exclusion == nil || !o.Exclusion.Approved || o.Exclusion.ObjectID != o.StableID {
			return false
		}
		delete(want, name)
		if task.Kind == "trigger" {
			if o.Kind != "sql_trigger" || !p.TriggerDeferred(o.StableID, hosts[task.Table]) {
				return false
			}
			num++
		}
	}
	return len(want) == 0 && num == len(p.DeferredTriggers.Items)
}
