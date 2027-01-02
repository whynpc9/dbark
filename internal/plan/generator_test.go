package plan_test

import (
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/structure"
)

func testSequence() catalog.Object {
	return catalog.Object{Kind: "sequence", Schema: "dbo", Name: `s"q`, Structure: catalog.Structure{Generator: &catalog.Generator{
		Type: "int", Start: "1", Minimum: "-2147483648", Maximum: "2147483647", Increment: "1"}}}
}

func TestGeneratorGates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(*catalog.Generator)
		reason string
	}{
		{"descending", func(g *catalog.Generator) { g.Increment = "-1" }, "generator_increment_unverified"},
		{"non-unit", func(g *catalog.Generator) { g.Increment = "2" }, "generator_increment_unverified"},
		{"wrap", func(g *catalog.Generator) { g.Cycle = true }, "cyclic_sequence_unverified"},
		{"consumer outside selected schema", func(g *catalog.Generator) { g.Uses = []string{"outside"} }, "unverified_sequence_consumer"},
		{"shared", func(g *catalog.Generator) { g.Uses = []string{"a", "b"} }, "shared_sequence_unverified"},
		{"type", func(g *catalog.Generator) { g.Type = "decimal" }, "generator_type_unverified"},
		{"range", func(g *catalog.Generator) { g.Maximum = "2147483648" }, "unsupported_sequence_domain"},
		{"inverted", func(g *catalog.Generator) { g.Minimum = "100"; g.Maximum = "1" }, "unsupported_sequence_domain"},
		{"injected", func(g *catalog.Generator) { g.Start = "1; DROP TABLE t" }, "unsupported_generator_start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := testSequence()
			tc.edit(o.Generator)
			p := build(t, []catalog.Object{basicTable("t"), o}, nil)
			sql, err := p.DDL()
			if err != nil || p.Executable || !slices.Contains(find(t, p, o.Name).Reasons, tc.reason) || strings.Contains(string(sql), "CREATE SEQUENCE") {
				t.Fatal("unsafe sequence", err, find(t, p, o.Name).Reasons)
			}
		})
	}
	o := testSequence()
	p := build(t, []catalog.Object{basicTable("t"), o}, nil)
	sql, err := p.DDL()
	if !p.Executable || err != nil || !strings.HasPrefix(string(sql), `CREATE SEQUENCE "MIGRATION_TARGET"."s""q"`) || !strings.Contains(string(sql), "NOCYCLE NOCACHE;") {
		t.Fatalf("bad DDL %s %v", sql, err)
	}
	if build(t, []catalog.Object{basicTable("t"), o}, func(_ *config.Config, r *profile.Report) { delete(r.Evidence.Observations, "sequence_reseed") }).Executable {
		t.Fatal("accepted untested reseed")
	}
}

func TestIdentityApprovalAndTemplate(t *testing.T) {
	o := basicTable("t")
	o.Columns[0].Features = []string{"identity"}
	o.Generator = &catalog.Generator{Type: "int", Column: 1, Start: "1", Increment: "1"}
	req := config.StructureApproval{Column: 1, Action: "reseed_identity", Approval: config.Approval{Ref: "APP-15"}}
	unapproved := build(t, []catalog.Object{o}, nil)
	if unapproved.Executable || find(t, unapproved, "t").Decision != plan.OverrideRequired {
		t.Fatal("undisclosed restart semantics")
	}
	req.ObjectID = unapproved.Objects[0].StableID
	grant := func(c *config.Config, _ *profile.Report) {
		c.Policy.StructureApprovals = []config.StructureApproval{req}
	}
	draft := build(t, []catalog.Object{o}, grant)
	req.Hash = draft.Objects[0].Changes[0].Hash
	p := build(t, []catalog.Object{o}, grant)
	dir := filepath.Join(t.TempDir(), "approval")
	if !p.Executable || p.Publish(dir) != nil {
		t.Fatal("approved identity not executable")
	}
	p, err := plan.Read(filepath.Join(dir, "plan.json"), p.PlanHash)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := p.CreateSeededTable(p.Objects[0], math.MaxInt32)
	if err != nil || !strings.Contains(ddl, "IDENTITY(2147483647,1)") {
		t.Fatal("approved seed missing")
	}
	ddl, err = p.CreateSeededTable(p.Objects[0], -5)
	if err != nil || !strings.Contains(ddl, "IDENTITY(-5,1)") {
		t.Fatal("reseed below declared start was lost")
	}
	// Fixtures state every identity value, so a sandbox takes any valid seed.
	if ddl, err = p.SandboxTable(p.Objects[0], "BOX"); err != nil || !strings.Contains(ddl, "IDENTITY(1,1)") {
		t.Fatal("sandbox table without a seed", ddl, err)
	}
	for _, bad := range []int64{math.MinInt32 - 1, math.MaxInt32 + 1} {
		if _, err := p.CreateSeededTable(p.Objects[0], bad); err == nil {
			t.Fatal("outside domain")
		}
	}
	if q := build(t, []catalog.Object{o}, func(c *config.Config, r *profile.Report) {
		grant(c, r)
		delete(r.Evidence.Observations, "identity_explicit_insert")
	}); q.Executable || !slices.Contains(q.Target.Missing, "identity_explicit_insert") {
		t.Fatal("approval cannot stand in for evidence")
	}
	o.Generator.Start = "2"
	if build(t, []catalog.Object{o}, grant).Executable {
		t.Fatal("stale seed approval")
	}
	o.Generator.Increment = "-2"
	if find(t, build(t, []catalog.Object{o}, nil), "t").Decision != plan.Blocked {
		t.Fatal("negative identity")
	}
}

func TestSequenceDefaultIsEntireBoundExpression(t *testing.T) {
	d := structure.Rule{Kind: structure.Default}
	for _, text := range []string{"(NEXT VALUE FOR dbo.s)+1", "NEXT VALUE FOR dbo.s; DROP TABLE a", "'NEXT VALUE FOR dbo.s'", "NEXT VALUE FOR s", "NEXT VALUE FOR other.dbo.s"} {
		if d.SequenceDefault(text) {
			t.Fatal("ambiguous default accepted", text)
		}
	}
	if !d.SequenceDefault(`(NEXT VALUE FOR [dbo].[s"q])`) || d.Sequence.Name != `s"q` {
		t.Fatal("quoted sequence name lost")
	}
}
