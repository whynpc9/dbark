package plan_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
)

func TestApprovalGolden(t *testing.T) {
	// The fixture uses intentionally short IDs. The expected hash is
	// SHA256 of the hand-authored JSON, sorted by stable_id then compacted
	// with Python json.dumps(separators=(',', ':')) preserving field order.
	const want = "e5ca634dcc37938e097fc32414d13c7f3770522167c2469f78f8b6912ed8aafa"
	data, err := os.ReadFile("testdata/contract-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var c plan.Contract
	if err := artifact.Decode(data, &c); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Hash(); err != nil || got != want {
		t.Fatalf("wire contract hash %s, %v", got, err)
	}
	slices.Reverse(c.Objects)
	p := plan.Plan{Contract: c, PlanHash: want, Status: "blocked", CreatedAt: time.Now().UTC(), DisplayOrder: []string{"z", "a"}}
	dir := filepath.Join(t.TempDir(), "sealed")
	if err := p.Publish(dir); err != nil {
		t.Fatal(err)
	}
	if err := p.Publish(dir); err == nil {
		t.Fatal("reused directory")
	}
	path := filepath.Join(dir, "plan.json")
	if _, err := plan.Read(path, want); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Read(path, strings.Repeat("0", 64)); err == nil {
		t.Fatal("wrong approval accepted")
	}
	p.CreatedAt = time.Unix(1, 0).UTC()
	slices.Reverse(p.DisplayOrder)
	slices.Reverse(p.Objects)
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(string(b))
	if _, err := plan.Read(path, want); err != nil {
		t.Fatal("display metadata changed the digest")
	}
	for _, edit := range [][2]string{
		{`"decision":"blocked"`, `"decision":"auto"`},
		{`"stable_id":"z"`, `"stable_id":"a"`},
		{`"bucket_bits":8`, `"bucket_bits":9`},
		{`"target_rows":20000`, `"target_rows":20000.0`},
		{`"namespace":"DEST"`, `"namespace":"OTHER"`},
		{`"rules":"sqlserver_dm8_basic_v1"`, `"rules":"v2"`},
		{`"kind":"view"`, `"kind":"view","kind":"view"`},
		{`"schema":"dbo"`, `"schema":"dbo","truncate":true`},
		{`"ready_for_cutover":false`, `"ready_for_cutover":true`},
		{want, strings.Repeat("f", 64)},
	} {
		write(strings.Replace(string(b), edit[0], edit[1], 1))
		if _, err := plan.Read(path, want); err == nil {
			t.Errorf("accepted edit %s", edit[1])
		}
	}
	write(string(b))
	if err := os.WriteFile(filepath.Join(dir, "ddl.sql"), []byte("extra statement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Read(path, want); err == nil {
		t.Fatal("modified external DDL accepted")
	}
}

func basicTable(name string) catalog.Object {
	return catalog.Object{Schema: "dbo", Name: name, Kind: "table", Structure: catalog.Structure{
		Columns:    []catalog.Column{{Ordinal: 1, Name: "i", Type: "int", MaxBytes: 4, Precision: 10}},
		PrimaryKey: []string{"i"},
	}}
}

func build(t *testing.T, objects []catalog.Object, mutate func(*config.Config, *profile.Report)) plan.Plan {
	t.Helper()
	c, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(&c, &r)
	}
	inv, err := catalog.Seal(catalog.Snapshot{Source: catalog.Source{
		Kind: "sqlserver", ServerFingerprint: "source", Database: "db", ProductVersion: "16", Schemas: c.Source.Schemas,
	}, Objects: objects})
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Build(inv, c, r)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCapabilitiesAndHashScope(t *testing.T) {
	in := []catalog.Object{basicTable("a")}
	p := build(t, in, nil)
	if !p.Executable || p.Objects[0].Decision != plan.Auto {
		t.Fatal("measured route was blocked")
	}
	for _, name := range p.Target.Required {
		q := build(t, in, func(_ *config.Config, r *profile.Report) { delete(r.Evidence.Observations, name) })
		if q.Executable || q.Objects[0].Decision != plan.Unverified || !slices.Contains(q.Target.Missing, name) ||
			q.PlanHash == p.PlanHash {
			t.Errorf("missing %s evidence did not block", name)
		}
	}
	q := build(t, in, func(_ *config.Config, r *profile.Report) {
		c := r.Profile.Capabilities["exact_decimal"]
		c.Provenance = "documented"
		r.Profile.Capabilities["exact_decimal"] = c
	})
	if q.Executable {
		t.Error("documentation substituted for measurement")
	}
	q = build(t, in, func(_ *config.Config, r *profile.Report) { r.Profile.Environment.Driver.SHA256 = "unknown" })
	if q.Executable {
		t.Error("wrong driver accepted")
	}
	q = build(t, in, func(c *config.Config, _ *profile.Report) {
		c.Limits.Workers++
		c.Limits.BatchRows++
		c.Limits.BatchBytes++
		c.Limits.MemoryBudgetBytes++
		c.Limits.MaxValueBytes++
		c.Limits.MaxRowBytes++
		c.Limits.SortMemoryBytes++
		c.Source.Env = "REPLACED"
		c.Target.Env = "ALSO_REPLACED"
	})
	if q.PlanHash != p.PlanHash {
		t.Fatal("non-semantic runtime inputs changed approval")
	}
	for _, change := range []func(*config.Config, *profile.Report){
		func(c *config.Config, _ *profile.Report) { c.Limits.ChunkTargetRows++ },
		func(c *config.Config, _ *profile.Report) { c.Limits.ChunkMaxBytes++ },
		func(c *config.Config, _ *profile.Report) { c.Verification.BucketBits++ },
		func(c *config.Config, _ *profile.Report) { c.Policy.Consistency = "immutable_source" },
		func(c *config.Config, _ *profile.Report) { c.Target.Namespace = "other" },
		func(_ *config.Config, r *profile.Report) { r.Profile.ID = "new-profile" },
	} {
		if build(t, in, change).PlanHash == p.PlanHash {
			t.Error("changed semantics retained old approval")
		}
	}
	in[0].Columns[0].Type = "bigint"
	q = build(t, in, nil)
	if q.Objects[0].StableID != p.Objects[0].StableID || q.Objects[0].Fingerprint == p.Objects[0].Fingerprint || q.PlanHash == p.PlanHash {
		t.Fatal("shape and identity conflated")
	}
}

func TestScopeAndDDLRefusals(t *testing.T) {
	a, b := basicTable("orders"), basicTable("orders")
	b.Schema = "store"
	all := func(c *config.Config, _ *profile.Report) { c.Source.Schemas = nil }
	p := build(t, []catalog.Object{a, b}, all)
	if p.Executable || p.Objects[0].Decision != plan.Blocked || p.Objects[1].Decision != plan.Blocked {
		t.Fatal("merged conflicting names")
	}
	b.Name = "other"
	p = build(t, []catalog.Object{b, a}, all)
	if p.Executable || p.Objects[0].Decision != plan.OverrideRequired {
		t.Fatal("implicit cross-schema mapping")
	}
	a = basicTable("sample")
	a.Columns = append(a.Columns, catalog.Column{Ordinal: 2, Name: "price", Type: "decimal", Precision: 39})
	b = basicTable("no_integer_key")
	b.Columns[0].Type = "varchar"
	b.Columns[0].MaxBytes = 12
	p = build(t, []catalog.Object{a, b, basicTable("chunk_receipts"), basicTable("bad\nname")}, nil)
	ddl, err := p.DDL()
	if p.Executable || err != nil || len(ddl) != 0 {
		t.Fatal("unsafe DDL emitted")
	}
	for _, o := range p.Objects {
		if o.Decision != plan.Blocked {
			t.Errorf("expected refusal for %s", o.Name)
		}
	}
}

func TestPreparedInsertMustFitProfile(t *testing.T) {
	o := basicTable("t")
	for i, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		o.Columns = append(o.Columns, catalog.Column{Ordinal: i + 2, Name: name, Type: "datetime", Scale: 3})
	}
	p := build(t, []catalog.Object{o}, func(_ *config.Config, r *profile.Report) {
		c := r.Profile.Capabilities["max_statement_bytes"]
		c.VerifiedBytes = 350 // DDL fits, the timestamp conversion expressions do not.
		r.Profile.Capabilities["max_statement_bytes"] = c
	})
	if p.Executable || !slices.Contains(p.Objects[0].Reasons, "statement_limit") {
		t.Fatal("accepted a prepared INSERT larger than the tested statement ceiling", p.Objects[0].Reasons)
	}
}

func TestKeylessRequiresExplicitWholeTableRecovery(t *testing.T) {
	heap := basicTable("events")
	heap.PrimaryKey = nil
	heap.Columns[0].Nullable = true
	input := []catalog.Object{basicTable("orders"), heap}
	defaults := build(t, input, nil)
	if !defaults.Executable || !find(t, defaults, heap.Name).Spool || find(t, defaults, heap.Name).Direct != nil ||
		!slices.Contains(defaults.DAG, "seal_table_spools") || find(t, defaults, "orders").Spool {
		t.Fatal("silently switched a spool request to direct transfer")
	}
	direct := func(c *config.Config, _ *profile.Report) { c.Policy.NoStableKey = "table_generation" }
	p := build(t, input, direct)
	ddl, err := p.DDL()
	if err != nil || !p.Executable || p.PlanHash == defaults.PlanHash || strings.Count(string(ddl), "PRIMARY KEY") != 1 ||
		!strings.Contains(string(ddl), `"events" (`) || !slices.Contains(p.DAG, "publish_generations") {
		t.Fatal("missing independent staging strategy", p.Executable, p.DAG, string(ddl), err)
	}
	b, err := json.Marshal(p)
	if err != nil || strings.Count(string(b), "restart_whole_table") != 1 {
		t.Fatal("whole-table restart cost must be disclosed only on the heap")
	}
	dir := filepath.Join(t.TempDir(), "plan")
	if err := p.Publish(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Read(filepath.Join(dir, "plan.json"), p.PlanHash); err != nil {
		t.Fatal(err)
	}
	// This policy must never remove a primary key we cannot transfer by range.
	heap.PrimaryKey = []string{"i", "j"}
	heap.Columns = append(heap.Columns, catalog.Column{Ordinal: 2, Name: "j", Type: "int", MaxBytes: 4, Precision: 10})
	if build(t, []catalog.Object{heap}, direct).Executable {
		t.Fatal("dropped a composite primary key")
	}
}

func TestBatchRowsUsesExactStatementAndEvidence(t *testing.T) {
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	o := plan.Entry{Object: basicTable("t"), TargetName: `"NS"."t"`}
	o.Columns = append(o.Columns, catalog.Column{Ordinal: 2, Name: `名"?`, Type: "date"})
	q := `INSERT INTO "NS"."t" ("i","名""?") VALUES (?,CAST(? AS DATE))`
	if o.InsertSQL() != q {
		t.Fatal(o.InsertSQL())
	}
	caps := r.Profile.Capabilities
	set := func(binds, size int64) {
		b, s := caps["max_bind_parameters"], caps["max_statement_bytes"]
		b.VerifiedCount, s.VerifiedBytes = binds, size
		caps["max_bind_parameters"], caps["max_statement_bytes"] = b, s
	}
	n := int64(len(q))
	set(5, 4*n)
	if o.BatchRows(10, r) != 2 || o.BatchRows(1, r) != 1 {
		t.Fatal("row or bind limit")
	}
	set(20, 3*n-1)
	if o.BatchRows(10, r) != 2 {
		t.Fatal("statement bytes")
	}
	set(20, n)
	if o.BatchRows(10, r) != 1 {
		t.Fatal("exact fit")
	}
	o.Direct = &plan.Direct{}
	if o.BatchRows(10, r) != 0 {
		t.Fatal("private stage name ignored")
	}
	o.Direct = nil
	delete(r.Evidence.Observations, "max_bind_parameters")
	if o.BatchRows(10, r) != 0 {
		t.Fatal("missing capability evidence")
	}
}

func TestUnboundedLOBRejectedBeforeRead(t *testing.T) {
	for _, typ := range []string{"nvarchar", "varchar", "varbinary", "image", "text", "ntext", "xml"} {
		o := basicTable("unbounded")
		o.Columns = append(o.Columns, catalog.Column{Ordinal: 2, Name: "payload", Type: typ, MaxBytes: -1})
		p := build(t, []catalog.Object{o}, nil)
		if p.Executable || !slices.Contains(p.Objects[0].Reasons, "column_2_lob_whole_value_unbounded") {
			t.Error(typ, p.Objects[0].Reasons)
		}
	}
}
