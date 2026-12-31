package catalog_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestSQLServerGenerators(t *testing.T) {
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, `CREATE DATABASE gen15
GO
CREATE LOGIN reader15 WITH PASSWORD='`+db.Password+`'
GO
USE gen15
CREATE USER reader15 FOR LOGIN reader15
GRANT VIEW DEFINITION TO reader15
GRANT SELECT ON SCHEMA::dbo TO reader15
GRANT SELECT ON sys.sql_expression_dependencies TO reader15
GO
CREATE SCHEMA extra
GO
CREATE SEQUENCE dbo.s AS INT START WITH 8 INCREMENT BY 1 MINVALUE -4 MAXVALUE 999 CACHE 10
CREATE SEQUENCE dbo.large AS DECIMAL(38,0) START WITH 100000000000000000000 INCREMENT BY -5 CYCLE NO CACHE
CREATE TABLE dbo.t (id BIGINT IDENTITY(9007199254740993,1) PRIMARY KEY, n INT CONSTRAINT df DEFAULT NEXT VALUE FOR dbo.s)
CREATE TABLE extra.x (id INT PRIMARY KEY, other INT CONSTRAINT outside DEFAULT NEXT VALUE FOR dbo.s)`)
	dsn := strings.Replace(db.DSN("reader15", db.Password), "database=master", "database=gen15", 1)
	pool, err := source.Open(source.SQLServer, dsn, db.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	inspect := func() catalog.Inventory {
		t.Helper()
		i, err := catalog.InspectSQLServer(t.Context(), pool, []string{"dbo"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	i := inspect()
	if !i.Complete || len(i.Objects) != 4 {
		t.Fatalf("inventory %d gaps %v", len(i.Objects), i.Gaps)
	}
	var outside string
	for _, k := range i.Discovery.Database {
		if k.Name == "outside" {
			outside = k.ID(i.Source)
		}
	}
	for _, o := range i.Objects {
		g := o.Generator
		switch o.Name {
		case "s":
			if g == nil || g.Type != "int" || g.Increment != "1" || g.Minimum != "-4" || g.Maximum != "999" || g.Start != "8" || !g.Cached || g.CacheSize == nil || *g.CacheSize != 10 || g.Cycle || len(g.Uses) != 2 || outside == "" || !slices.Contains(g.Uses, outside) {
				t.Fatalf("missing sequence metadata %+v", g)
			}
		case "large":
			if g == nil || g.Start != "100000000000000000000" || g.Increment != "-5" || g.Cached || !g.Cycle {
				t.Fatalf("lost exact unsupported declaration %+v", g)
			}
		case "t":
			if g == nil || g.Column != 1 || g.Type != "bigint" || g.Start != "9007199254740993" || g.Increment != "1" {
				t.Fatalf("lost identity %+v", g)
			}
		case "df":
			if o.Rule == nil || o.Rule.Sequence == nil || o.Rule.Sequence.Name != "s" || o.Rule.Sequence.Schema != "dbo" || o.Rule.Expression != nil || o.Rule.Rejected != "" {
				t.Fatalf("default %+v", o.Rule)
			}
		}
	}
	if got := db.SQL(t, `USE gen15
	SELECT COUNT(*) FROM sys.sequences WHERE last_used_value IS NOT NULL`); !strings.HasSuffix(got, "\n0") {
		t.Fatal("inspection allocated a source value")
	}
	db.SQL(t, "USE gen15\nINSERT dbo.t DEFAULT VALUES")
	if after := inspect(); !after.Complete || after.InventoryHash != i.InventoryHash {
		t.Fatal("allocation changed the approved schema")
	}
	db.SQL(t, "USE gen15\nDENY SELECT ON sys.sequences TO reader15")
	if denied := inspect(); denied.Complete || len(denied.Gaps) == 0 {
		t.Fatal("accepted invisible sequence state")
	}
}
