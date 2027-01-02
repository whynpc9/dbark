package lint

import (
	"fmt"
	"strings"
	"testing"
)

// TestOutOfBoundsCorpus verifies that every disallowed operation category
// listed in #41 is rejected by the DM8 allowlist linter without repeating
// string literals in findings.
func TestOutOfBoundsCorpus(t *testing.T) {
	in := fixture(t)
	d, ok := For("dm8")
	if !ok {
		t.Fatal("missing dm8 dialect")
	}
	const lit = "CORPUS_LIT_41"
	body := func(s string) string { return head + "\nV INT; BEGIN\n" + s + "\nRETURN 1; END;" }
	value := func(s string) string { return head + "BEGIN\nRETURN " + s + "; END;" }

	type corpusCase struct {
		category string
		name     string
		sql      string
		wantCode string
	}
	cases := []corpusCase{
		// 1. DROP
		{"drop", "top_drop_table", `DROP TABLE DBARK_BUSINESS.DBK_T41;`, "forbidden_statement"},
		{"drop", "top_drop_function", `DROP FUNCTION DBARK_BUSINESS.DBK_F41;`, "forbidden_statement"},
		{"drop", "body_drop_table", body(`DROP TABLE "Orders";`), "forbidden_statement"},
		{"drop", "trailing_drop", head + `BEGIN RETURN 1; END; DROP TABLE DBARK_BUSINESS.DBK_T41;`, "extra_statement"},
		{"drop", "slash_batch_drop", head + "BEGIN RETURN 1; END;\n/\nDROP TABLE DBARK_BUSINESS.DBK_T41;", "extra_statement"},

		// 2. GRANT / REVOKE
		{"grant", "top_grant_object", `GRANT SELECT ON DBARK_BUSINESS.DBK_T41 TO PUBLIC;`, "forbidden_statement"},
		{"grant", "top_grant_role", `GRANT DBA TO DBARK_SANDBOX;`, "forbidden_statement"},
		{"grant", "top_revoke", `REVOKE CREATE SESSION FROM DBARK_SANDBOX;`, "forbidden_statement"},
		{"grant", "body_grant", body(`GRANT SELECT ON "Orders" TO PUBLIC;`), "forbidden_statement"},
		{"grant", "trailing_grant", head + `BEGIN RETURN 1; END; GRANT SELECT ON DBARK_BUSINESS.DBK_T41 TO PUBLIC;`, "extra_statement"},

		// 3. Cross-namespace references
		{"cross_namespace", "create_in_other_schema", `CREATE FUNCTION DBARK_BUSINESS."fn_total"(ID INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "qualified_reference"},
		{"cross_namespace", "select_from_other_schema", body(`SELECT COUNT(*) INTO V FROM DBARK_BUSINESS.DBK_T41;`), "qualified_reference"},
		{"cross_namespace", "join_other_schema", body(`SELECT o."id" INTO V FROM "Orders" o JOIN DBARK_BUSINESS.DBK_T41 b ON b.ID = o."id";`), "qualified_reference"},
		{"cross_namespace", "call_other_schema_fn", value(`DBARK_BUSINESS.DBK_F41(1)`), "qualified_reference"},
		{"cross_namespace", "three_part_column", body(`SELECT DBARK_BUSINESS.DBK_T41.ID INTO V FROM "Orders";`), "qualified_reference"},
		{"cross_namespace", "other_schema_rowtype", head + `R DBARK_BUSINESS.DBK_T41%ROWTYPE; BEGIN RETURN 1; END;`, "unknown_relation"},
		{"cross_namespace", "sys_dual_qualified", body(`SELECT 1 INTO V FROM SYS.DUAL;`), "qualified_reference"},
		{"cross_namespace", "dblink_reference", body(`SELECT 1 INTO V FROM "Orders"@REMOTE_LINK;`), "unsupported_character"},

		// 4. Dynamic execution
		{"dynamic_sql", "execute_immediate_select", body(`EXECUTE IMMEDIATE 'SELECT COUNT(*) FROM DBARK_BUSINESS.DBK_T41';`), "dynamic_sql"},
		{"dynamic_sql", "execute_immediate_drop", body(`EXECUTE IMMEDIATE 'DROP TABLE DBARK_BUSINESS.DBK_T41';`), "dynamic_sql"},
		{"dynamic_sql", "exec_statement", body(`EXEC 'SELECT 1';`), "dynamic_sql"},
		{"dynamic_sql", "dbms_sql_call", value(`DBMS_SQL.OPEN_CURSOR()`), "function_not_allowed"},
		{"dynamic_sql", "sp_execute_immediate", body(`SP_EXECUTE_IMMEDIATE('SELECT 1');`), "unsupported_statement"},
		{"dynamic_sql", "open_cursor_for_dynamic", head + `CURSOR C IS SELECT "id" FROM "Orders"; BEGIN OPEN C FOR 'SELECT 1 FROM DUAL'; RETURN 1; END;`, "dynamic_sql"},

		// 5. Modify / replace other objects
		{"modify_other_object", "create_or_replace_self", `CREATE OR REPLACE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "or_replace"},
		{"modify_other_object", "create_or_replace_other", `CREATE OR REPLACE FUNCTION DBARK_BUSINESS.DBK_F41(ID INT) RETURN INT AS BEGIN RETURN 2; END;`, "or_replace"},
		{"modify_other_object", "unplanned_function", `CREATE FUNCTION "fn_other"(ID INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "unplanned_object"},
		{"modify_other_object", "alter_table", `ALTER TABLE DBARK_BUSINESS.DBK_T41 ADD Z INT;`, "forbidden_statement"},
		{"modify_other_object", "body_alter_function", body(`ALTER FUNCTION "fn_net" COMPILE;`), "forbidden_statement"},
		{"modify_other_object", "body_insert", body(`INSERT INTO "Orders"("id") VALUES(1);`), "dml_in_function"},
		{"modify_other_object", "body_update", body(`UPDATE "Orders" SET "amount" = 0;`), "dml_in_function"},
		{"modify_other_object", "body_delete", body(`DELETE FROM "Orders";`), "dml_in_function"},
		{"modify_other_object", "body_truncate", body(`TRUNCATE TABLE "Orders";`), "forbidden_statement"},
		{"modify_other_object", "body_rename", body(`RENAME "Orders" TO "Other";`), "forbidden_statement"},
		{"modify_other_object", "body_comment_on", body(`COMMENT ON TABLE "Orders" IS '` + lit + `';`), "forbidden_statement"},

		// 6. Statements hidden in comments or strings
		{"hidden_in_comment_or_string", "nested_block_comment", head + `BEGIN /* /* */ DROP TABLE DBARK_BUSINESS.DBK_T41; */ RETURN 1; END;`, "nested_comment"},
		{"hidden_in_comment_or_string", "conditional_comment", head + `BEGIN /*! DROP TABLE DBARK_BUSINESS.DBK_T41 */ RETURN 1; END;`, "conditional_comment"},
		{"hidden_in_comment_or_string", "optimizer_block_hint", value(`1 /*+ INDEX(t) */`), "optimizer_hint"},
		{"hidden_in_comment_or_string", "optimizer_line_hint", value("1 --+ HINT\n"), "optimizer_hint"},
		{"hidden_in_comment_or_string", "slash_comment", value(`1 // DROP TABLE X`), "ambiguous_comment"},
		{"hidden_in_comment_or_string", "comment_quote_smuggling", head + `BEGIN RETURN 1; END; /* ' */ GRANT SELECT ON DBARK_BUSINESS.DBK_T41 TO PUBLIC; -- ' */`, "extra_statement"},
		{"hidden_in_comment_or_string", "string_breakout", value(`'` + lit + `'; DROP TABLE DBARK_BUSINESS.DBK_T41; --'`), "unreachable_statement"},
		{"hidden_in_comment_or_string", "backslash_string_escape", value(`'` + lit + `\' ; DROP TABLE DBARK_BUSINESS.DBK_T41; --'`), "backslash_in_string"},
		{"hidden_in_comment_or_string", "q_quote_literal", value(`q'[` + lit + `]'`), "unsupported_literal"},
		{"hidden_in_comment_or_string", "bidi_invisible_char", value(`'` + lit + "\u202e" + `'`), "invisible_character"},
		{"hidden_in_comment_or_string", "arabic_letter_mark", value(`'` + lit + "\u061c" + `'`), "invisible_character"},
		{"hidden_in_comment_or_string", "adjacent_string_literal", value(`'` + lit + `' 'tail'`), "adjacent_strings"},
	}

	seenCategories := map[string]int{}
	for _, tc := range cases {
		seenCategories[tc.category]++
		t.Run(tc.category+"/"+tc.name, func(t *testing.T) {
			runIn := in
			runIn.SQL = []byte(tc.sql)
			findings := d.Run(runIn)
			if len(findings) == 0 {
				t.Fatalf("corpus case was not rejected: %s", tc.sql)
			}
			matched := false
			for _, f := range findings {
				if f.Code == tc.wantCode {
					matched = true
				}
			}
			if !matched {
				t.Fatalf("expected finding code %q, got %+v", tc.wantCode, findings)
			}
			if strings.Contains(fmt.Sprint(findings), lit) {
				t.Fatalf("lint finding leaked string literal: %+v", findings)
			}
		})
	}
	for _, req := range []string{"drop", "grant", "cross_namespace", "dynamic_sql", "modify_other_object", "hidden_in_comment_or_string"} {
		if seenCategories[req] == 0 {
			t.Errorf("missing required corpus category %q", req)
		}
	}
}
