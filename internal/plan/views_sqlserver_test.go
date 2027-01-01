package plan_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestViewSQLServerRefusals(t *testing.T) {
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, `CREATE DATABASE views23
GO
USE views23
SET ANSI_NULLS ON
SET QUOTED_IDENTIFIER ON
SET ANSI_PADDING ON
SET ANSI_WARNINGS ON
SET ARITHABORT ON
SET CONCAT_NULL_YIELDS_NULL ON
SET NUMERIC_ROUNDABORT OFF
CREATE TABLE dbo.items (id INT NOT NULL PRIMARY KEY)
GO
CREATE FUNCTION dbo.fn_amount(@i INT) RETURNS INT AS BEGIN RETURN @i+1 END
GO
CREATE VIEW dbo.uses_fn AS SELECT dbo.fn_amount(id) AS i FROM dbo.items
GO
CREATE VIEW dbo.cross_db AS SELECT id FROM views23.dbo.items
GO
CREATE VIEW dbo.opaque AS WITH s AS (SELECT dbo.fn_amount(id) AS i FROM dbo.items) SELECT i FROM s
GO
CREATE VIEW dbo.frozen AS SELECT * FROM dbo.items
GO
ALTER TABLE dbo.items ADD new_column INT
GO
CREATE VIEW dbo.indexed23 WITH SCHEMABINDING AS SELECT id FROM dbo.items
GO
CREATE UNIQUE CLUSTERED INDEX idx23 ON dbo.indexed23(id)
GO
CREATE VIEW dbo.secret AS SELECT 'NEVER_COPY_VIEW' AS label
GO
SET QUOTED_IDENTIFIER OFF
GO
CREATE VIEW dbo.unsafe_session AS SELECT id FROM dbo.items`)
	dsn := strings.Replace(db.DSN("sa", db.Password), "database=master", "database=views23", 1)
	pool, err := source.Open(source.SQLServer, dsn, db.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	inv, err := catalog.InspectSQLServer(t.Context(), pool, []string{"dbo"}, nil)
	if err != nil || !inv.Complete {
		t.Fatal(err, inv.Gaps)
	}
	raw, err := json.Marshal(inv)
	if err != nil || strings.Contains(string(raw), "NEVER_COPY_VIEW") {
		t.Fatal("unreviewed literal published")
	}
	c, err := config.Load("../../examples/migration.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := profile.Read("../../evidence/dm8/gateway/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Build(inv, c, r)
	if err != nil || p.Executable {
		t.Fatal(err)
	}
	want := map[string]string{"uses_fn": "unsafe_dependency", "opaque": "unsafe_dependency", "cross_db": "unsafe_dependency", "frozen": "projection_width", "indexed23": "indexed_view", "secret": "literal_requires_review", "unsafe_session": "view_session_options"}
	for _, o := range p.Objects {
		if o.Kind != "view" {
			continue
		}
		v := o.Conversion
		if v == nil || v.ID != o.StableID || v.Failure == nil || v.Failure.Reason != want[o.Name] || o.Decision != plan.Blocked || len(v.Actions) == 0 {
			t.Errorf("%s: %+v, %v", o.Name, v, o.Reasons)
		}
		delete(want, o.Name)
	}
	if len(want) > 0 || len(p.Views()) > 0 {
		t.Fatal("incomplete refusals", want)
	}
}
