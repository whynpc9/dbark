//go:build dm8

package plan_test

import (
	"testing"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/testkit"
)

// Only the independent test fixture executes the generated script.
func TestDDLOnDM8(t *testing.T) {
	db := testkit.StartDM8(t)
	obj := catalog.Object{Name: `order"lines`, Kind: "table", Structure: catalog.Structure{
		PrimaryKey: []string{"id"}, Columns: []catalog.Column{
			{Name: "id", Type: "bigint"},
			{Name: "seq", Type: "tinyint"},
			{Name: "x", Type: "int"},
			{Name: "y", Type: "smallint"},
			{Name: "amount", Type: "numeric", Precision: 38, Scale: 8},
			{Name: "desc", Type: "nvarchar", MaxBytes: 16, Nullable: true},
			{Name: "fixed", Type: "char", MaxBytes: 4},
		},
	}}
	c := plan.Contract{Target: plan.Target{Namespace: "DBARK_PROBE"}, Objects: []plan.Entry{{Object: obj, TargetName: `"DBARK_PROBE"."order""lines"`, Decision: plan.Auto}}}
	ddl, err := c.DDL()
	if err != nil {
		t.Fatal(err)
	}
	db.Admin(t, string(ddl)+`
INSERT INTO "DBARK_PROBE"."order""lines" VALUES
    (-9223372036854775808,255,-2147483648,-32768,123456789012345678901234567890.12345678,'中文😀  ','Ab  ');
INSERT INTO "DBARK_PROBE"."order""lines" VALUES (2,0,0,0,0,'','    ');
INSERT INTO "DBARK_PROBE"."order""lines" VALUES (3,0,0,0,0,NULL,'    ');
COMMIT;`)
	db.AssertSQL(t, `EXISTS (SELECT 1 FROM "DBARK_PROBE"."order""lines"
        WHERE "id"=-9223372036854775808 AND "seq"=255 AND "x"=-2147483648 AND "y"=-32768
        AND TO_CHAR("amount")='123456789012345678901234567890.12345678'
        AND "desc"='中文😀  ' AND LENGTHB("desc")=12 AND LENGTHB("fixed")=4)
        AND EXISTS (SELECT 1 FROM "DBARK_PROBE"."order""lines" WHERE "id"=2 AND "desc" IS NOT NULL)
        AND EXISTS (SELECT 1 FROM "DBARK_PROBE"."order""lines" WHERE "id"=3 AND "desc" IS NULL)
        AND EXISTS (SELECT 1 FROM DBA_CONSTRAINTS WHERE OWNER='DBARK_PROBE' AND TABLE_NAME='order"lines' AND CONSTRAINT_TYPE='P')`)
}
