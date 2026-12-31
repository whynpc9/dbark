package sqlsyntax

import "testing"

func TestIdentityColumn(t *testing.T) {
	for _, tc := range []struct{ ddl, name string }{
		{`CREATE TABLE "s"."table" ("one" INT, "to""ken" BIGINT IDENTITY(7, 1) NOT NULL)`, `to"ken`},
		{`CREATE TABLE "s"."table" ("one" INT IDENTITY(1,1), "IDENTITY" INT)`, "one"},
		{`CREATE TABLE "IDENTITY" ("not an INT IDENTITY(1,1)" INT DEFAULT 'IDENTITY')`, ""},
		{`CREATE TABLE "t" (x INT IDENTITY(1,1))`, ""},
		{`CREATE TABLE "t" ("x" INT IDENTITY(1,1), "y" INT IDENTITY(1,1))`, ""},
		{`CREATE TABLE "t" ("x" INT IDENTITY(1,1), "`, ""},
	} {
		got, ok := IdentityColumn(tc.ddl)
		if got != tc.name || ok != (tc.name != "") {
			t.Fatal(tc.ddl, got, ok)
		}
	}
}
