package catalog_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/source"
	"github.com/whynpc9/dbark/internal/structure"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestSQLServerStructure(t *testing.T) {
	db := testkit.StartDatabase(t, "sqlserver")
	db.SQL(t, `CREATE DATABASE dbark14
GO
USE dbark14
SET QUOTED_IDENTIFIER ON
SET ANSI_NULLS ON
GO
CREATE FUNCTION dbo.step14(@n int) RETURNS int AS BEGIN RETURN @n+1 END
GO
CREATE TABLE dbo.p(id int PRIMARY KEY, code int NULL UNIQUE, a int NOT NULL, b int, CONSTRAINT uq_ab UNIQUE(b,a))
CREATE TABLE dbo.d(id int PRIMARY KEY, ref int, a int, price int DEFAULT (15) NOT NULL, qty int,
 total AS price*qty, impl AS dbo.step14(price), i int CONSTRAINT df DEFAULT (dbo.step14(2)),
 tag varchar(30) DEFAULT 'NEVER_COPY_DEFAULT', CONSTRAINT ck CHECK (price>0 AND qty<=price*2),
 CONSTRAINT udfck CHECK (dbo.step14(price)>qty), CONSTRAINT fk FOREIGN KEY(ref,a)
 REFERENCES dbo.p(b,a) ON UPDATE SET NULL ON DELETE CASCADE)
CREATE UNIQUE INDEX ix ON dbo.d(price DESC,qty) INCLUDE(ref,a) WHERE qty IS NOT NULL
ALTER TABLE dbo.d WITH NOCHECK ADD CONSTRAINT old CHECK (price>1)
ALTER TABLE dbo.d NOCHECK CONSTRAINT ck`)
	dsn := strings.Replace(db.DSN("sa", db.Password), "database=master", "database=dbark14", 1)
	pool, err := source.Open(source.SQLServer, dsn, db.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	inspect := func() map[string]catalog.Object {
		t.Helper()
		got, err := catalog.InspectSQLServer(t.Context(), pool, []string{"dbo"}, nil)
		if err != nil || !got.Complete {
			t.Fatal("incomplete", err, got.Gaps)
		}
		raw, _ := json.Marshal(got)
		if strings.Contains(string(raw), "NEVER_COPY_DEFAULT") {
			t.Fatal("raw definition leaked")
		}
		objects := map[string]catalog.Object{}
		for _, o := range got.Objects {
			objects[o.Name] = o
		}
		return objects
	}
	o := inspect()
	ix := o["ix"].Rule
	if ix == nil || !ix.Unique || !ix.Filter || ix.Expression == nil || ix.Nulls != structure.NotDistinct || ix.Method != "NONCLUSTERED" ||
		!slices.Equal(ix.Include, []string{"a", "ref"}) || !slices.Equal(ix.Keys, []structure.Key{{Name: "price", Descending: true}, {Name: "qty"}}) {
		t.Fatal("index shape", ix)
	}
	fk := o["fk"].Rule
	if fk == nil || fk.Reference == nil || fk.Reference.Delete != "CASCADE" || fk.Reference.Update != "SET NULL" ||
		!slices.Equal(fk.Reference.Columns, []string{"b", "a"}) || !slices.Equal(fk.Keys, []structure.Key{{Name: "ref"}, {Name: "a"}}) {
		t.Fatal("reference", fk)
	}
	if !o["ck"].Rule.Disabled || !o["ck"].Rule.Untrusted || o["old"].Rule.Disabled || !o["old"].Rule.Untrusted {
		t.Fatal("disabled and untrusted conflated")
	}
	for _, name := range []string{"df", "udfck", "d"} {
		if !slices.ContainsFunc(o[name].Dependencies, func(d catalog.Dependency) bool { return d.ObjectID == o["step14"].StableID && d.ObjectID != "" }) {
			t.Fatal("missing dependency on function", name)
		}
	}
	if o["df"].Rule.Rejected == "" || o["udfck"].Rule.Rejected == "" || o["d"].Columns[6].Generated.Rejected == "" {
		t.Fatal("UDF should not render")
	}
	total := o["d"].Columns[5].Generated
	if total == nil || total.Expression == nil || total.Persisted || !total.Deterministic || !total.Precise {
		t.Fatal("generation", total)
	}
	var system string
	for _, v := range o {
		if v.Kind == structure.Unique && v.SystemNamed {
			system = v.Name
		}
	}
	if system == "" {
		t.Fatal("missing automatic name")
	}
	db.SQL(t, `USE dbark14
ALTER TABLE dbo.p DROP CONSTRAINT `+catalog.QuoteSQLServer(system)+`
ALTER TABLE dbo.p ADD CONSTRAINT named UNIQUE(code)
ALTER TABLE dbo.d DROP CONSTRAINT ck
ALTER TABLE dbo.d ADD CONSTRAINT ck CHECK (((price) > (0)) AND ((qty) <= ((price)*(2))))
ALTER TABLE dbo.d NOCHECK CONSTRAINT ck`)
	renamed := inspect()
	if o[system].Fingerprint != renamed["named"].Fingerprint || o["p"].Fingerprint != renamed["p"].Fingerprint ||
		o["ck"].Fingerprint != renamed["ck"].Fingerprint || o["d"].Fingerprint != renamed["d"].Fingerprint {
		t.Fatal("nonsemantic differences altered fingerprint")
	}
	db.SQL(t, `USE dbark14
ALTER TABLE dbo.d WITH CHECK CHECK CONSTRAINT ck`)
	enabled := inspect()
	if o["ck"].Fingerprint == enabled["ck"].Fingerprint || o["d"].Fingerprint == enabled["d"].Fingerprint {
		t.Fatal("constraint state not bound")
	}
}
