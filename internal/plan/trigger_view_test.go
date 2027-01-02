package plan_test

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
)

func TestTriggerViewBoundToSandbox(t *testing.T) {
	a := basicTable("orders")
	b := viewObject("projected", "SELECT i FROM dbo.orders", a)
	v := viewObject("nested", "SELECT i FROM dbo.projected", b)
	p := build(t, []catalog.Object{v, a, b}, measuredViews)
	if !p.Executable || len(p.Views()) != 2 {
		t.Fatal("missing planned views")
	}
	good, nested := p.Views()[0], p.Views()[1]
	ddl, err := p.SandboxTriggerView(good, "BOX")
	if err != nil || !strings.HasPrefix(ddl, `CREATE VIEW "BOX"."projected" ("i") AS `) || !strings.Contains(ddl, `FROM "orders" T0`) || strings.Contains(ddl, p.Target.Namespace) {
		t.Error("sandbox did not rebind every relation", err)
	}
	if _, err := p.SandboxTriggerView(nested, "BOX"); err == nil {
		t.Error("untracked view dependency")
	}
	if _, err := p.SandboxTriggerView(good, p.Target.Namespace); err == nil {
		t.Error("writable migration schema")
	}
	copy := *good.Conversion
	good.Conversion = &copy
	copy.Dependencies = nil
	if _, err := p.SandboxTriggerView(good, "BOX"); err == nil {
		t.Error("lost dependency")
	}
}
