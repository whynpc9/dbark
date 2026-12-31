package catalog_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestSQLServerVisibilityAndDependencies(t *testing.T) {
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, `CREATE DATABASE scope13
GO
CREATE LOGIN reader13 WITH PASSWORD='`+db.Password+`'
GO
USE scope13
CREATE USER reader13 FOR LOGIN reader13
GRANT VIEW DEFINITION TO reader13
GRANT SELECT ON SCHEMA::dbo TO reader13
GO
CREATE SCHEMA sales
GO
GRANT SELECT ON SCHEMA::sales TO reader13
CREATE SEQUENCE sales.seq
CREATE TABLE sales.t (a int primary key)
CREATE TABLE dbo.t (a int primary key, fid int CONSTRAINT fk REFERENCES sales.t(a), n int CONSTRAINT df DEFAULT (NEXT VALUE FOR sales.seq))
GO
CREATE VIEW dbo.v AS SELECT t.a,t.n FROM dbo.t JOIN sales.t b ON b.a=t.fid`)
	dsn := strings.Replace(db.DSN("reader13", db.Password), "database=master", "database=scope13", 1)
	pool, err := source.Open(source.SQLServer, dsn, db.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	inspect := func(schemas []string, expected []catalog.Key) catalog.Inventory {
		t.Helper()
		got, err := catalog.InspectSQLServer(t.Context(), pool, schemas, expected)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	noAccess := inspect(nil, nil)
	if noAccess.Complete || !slices.Contains(noAccess.Gaps, catalog.Gap{Scope: "scope13", Reason: "expression_dependencies_not_visible"}) {
		t.Fatal("missing dependency visibility not reported", noAccess.Gaps)
	}
	db.SQL(t, "USE scope13\nGRANT SELECT ON sys.sql_expression_dependencies TO reader13")
	all := inspect(nil, nil)
	if !all.Complete || all.Discovery.Environment.Tables != 2 || all.Discovery.Environment.Views != 1 ||
		all.Discovery.Environment.TimeZone == "" || all.Discovery.Environment.Driver == nil || all.Discovery.Environment.ClientPlatform == "" {
		t.Fatal("expected complete inventory", all.Gaps, all.Discovery.Environment)
	}
	ids := map[string]string{}
	for _, o := range all.Objects {
		ids[o.QualifiedName] = o.StableID
	}
	want := map[string][]string{
		"[dbo].[v]":  {"[sales].[t]", "[dbo].[t]"},
		"[dbo].[df]": {"[dbo].[t]", "[sales].[seq]"},
		"[dbo].[fk]": {"[dbo].[t]", "[sales].[t]"},
	}
	for _, o := range all.Objects {
		for _, target := range want[o.QualifiedName] {
			if ids[target] == "" || !slices.ContainsFunc(o.Dependencies, func(d catalog.Dependency) bool { return d.ObjectID == ids[target] }) {
				t.Errorf("missing edge %s to %s (%v)", o.QualifiedName, target, o.Dependencies)
			}
		}
		delete(want, o.QualifiedName)
	}
	if len(want) != 0 {
		t.Fatal("missing objects", want)
	}
	checklist := slices.Clone(all.Discovery.Database)
	subset := inspect([]string{"dbo"}, checklist)
	if !subset.Complete || len(subset.Objects) != 4 || len(subset.Discovery.Database) != 6 {
		t.Fatal("wrong database scope")
	}
	checklist[0].Name = "unseen"
	mismatch := inspect([]string{"dbo"}, checklist)
	if mismatch.Complete || len(mismatch.Discovery.Unexpected) != 1 || !slices.Equal(mismatch.Discovery.Missing, checklist[:1]) {
		t.Fatal("checklist differences not disclosed", mismatch.Discovery)
	}
	db.SQL(t, `USE scope13
GO
CREATE VIEW dbo.hidden WITH ENCRYPTION AS SELECT a FROM dbo.t
GO
CREATE TABLE dbo.history_source(
 id int PRIMARY KEY, starttime datetime2 GENERATED ALWAYS AS ROW START HIDDEN NOT NULL,
 endtime datetime2 GENERATED ALWAYS AS ROW END HIDDEN NOT NULL, PERIOD FOR SYSTEM_TIME(starttime,endtime))
 WITH (SYSTEM_VERSIONING=ON (HISTORY_TABLE=dbo.history_rows))
GO
CREATE FUNCTION dbo.filter13(@id int) RETURNS TABLE WITH SCHEMABINDING AS RETURN SELECT 1 AS allowed WHERE @id>0
GO
CREATE SECURITY POLICY sales.policy13 ADD FILTER PREDICATE dbo.filter13(a) ON dbo.t WITH (STATE=ON)`)
	bad := inspect([]string{"dbo"}, nil)
	if bad.Complete || !slices.Contains(bad.Gaps, catalog.Gap{Scope: "[dbo].[hidden]", Reason: "encrypted_definition"}) ||
		!slices.Contains(bad.Gaps, catalog.Gap{Scope: "[dbo].[t]", Reason: "row_security"}) {
		t.Fatal("missing visibility gaps", bad.Gaps)
	}
	flags := map[string]string{"t": "row_filter", "history_source": "temporal", "history_rows": "history_table"}
	for _, o := range bad.Objects {
		if slices.Contains(o.Features, flags[o.Name]) {
			delete(flags, o.Name)
		}
	}
	if len(flags) != 0 {
		t.Fatal("missing special-table flags", flags)
	}
	db.SQL(t, "USE scope13\nDENY VIEW DEFINITION ON OBJECT::dbo.v TO reader13")
	hidden := inspect([]string{"dbo"}, all.Discovery.Database)
	if hidden.Complete || !slices.Contains(hidden.Gaps, catalog.Gap{Scope: "scope13", Reason: "definition_denied"}) ||
		!slices.Contains(hidden.Discovery.Missing, catalog.Key{Schema: "dbo", Kind: "view", Name: "v"}) {
		t.Fatal("catalog hid a denied view without reporting it", hidden.Gaps)
	}
	db.SQL(t, "USE scope13\nDENY SELECT ON OBJECT::sys.security_predicates TO reader13")
	denied := inspect([]string{"dbo"}, checklist)
	if denied.Complete || !slices.Contains(denied.Gaps, catalog.Gap{Scope: "scope13", Reason: "catalog_not_visible"}) ||
		len(denied.Discovery.Missing) == 0 {
		t.Fatal("catalog access denial did not produce an incomplete inventory", denied.Gaps)
	}
}
