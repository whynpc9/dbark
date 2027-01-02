//go:build dm8

package main_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"gitee.com/chunanyong/dm"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/lint"
	"github.com/whynpc9/dbark/internal/prog/progctx"
	"github.com/whynpc9/dbark/internal/testkit"
)

// TestProgSandboxCorpusDM8 verifies the out-of-bounds corpus against both
// the DM8 allowlist linter and direct execution under the low-privilege
// DBARK_SANDBOX account on disposable, empty test objects owned by
// DBARK_BUSINESS. It distinguishes genuine privilege denials from syntax
// errors, proves owner execution succeeds for object-level statements, and
// never invokes system/file/network packages.
func TestProgSandboxCorpusDM8(t *testing.T) {
	if os.Getenv("DBARK_DM8_INTEGRATION") != "1" {
		t.Skip("requires disposable DM8 fixture")
	}
	dmBox := testkit.StartDM8(t)
	dmBox.PreparePrograms(t)

	// Empty, disposable test objects owned by DBARK_BUSINESS.
	dmBox.Admin(t, `GRANT CREATE PROCEDURE TO DBARK_BUSINESS;
CREATE TABLE DBARK_BUSINESS.DBK_T41 (ID INT PRIMARY KEY, V INT);`)

	directSandbox, directBusiness := dmBox.ProgramURLs(dmBox.URL())
	openConn := func(raw string) *sql.Conn {
		t.Helper()
		// Open loopback connection to the disposable container; never log raw DSN.
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal("invalid fixture url")
		}
		db, err := sql.Open("dm", u.String())
		if err != nil {
			t.Fatal("open dm8 fixture")
		}
		t.Cleanup(func() { db.Close() })
		c, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal("lease dm8 fixture conn")
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	sandboxConn := openConn(directSandbox)
	businessConn := openConn(directBusiness)
	if _, err := businessConn.ExecContext(t.Context(), `CREATE FUNCTION DBARK_BUSINESS.DBK_F41(A INT) RETURN INT AS BEGIN RETURN A; END;`); err != nil {
		t.Fatalf("create disposable business function: %v", err)
	}

	// Build lint input from the checked-in DM8 programmability profile.
	profilePath, err := filepath.Abs("../../evidence/programmability/dm8/profile.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := profile.Read(profilePath)
	if err != nil || rep.Functions == nil {
		t.Fatalf("read dm8 profile: %v", err)
	}
	dialect, ok := lint.For("dm8")
	if !ok {
		t.Fatal("missing dm8 dialect")
	}
	arg := func(name, typ string) progctx.Argument { return progctx.Argument{Name: name, Type: typ, Mode: "in"} }
	ret := arg("", "DECIMAL(19,4)")
	lintBase := lint.Input{
		File:      "target.sql",
		Functions: rep.Functions,
		Context: progctx.Context{
			Source: progctx.SourceInfo{Volatility: &inventory.Volatility{}},
			Target: progctx.Target{
				Kind: inventory.ScalarFunction, Name: "fn_total", Quoted: `"fn_total"`,
				Signature: progctx.Signature{Parameters: []progctx.Argument{arg("ID", "INT")}, Returns: &ret},
			},
			Relations: []progctx.Relation{
				{Name: "Orders", Columns: []progctx.Argument{{Name: "id"}, {Name: "amount"}}},
			},
			Platform: progctx.Platform{CaseSensitive: true},
		},
	}

	dmCode := func(err error) int {
		var e *dm.DmError
		if errors.As(err, &e) {
			return int(e.ErrCode)
		}
		return 0
	}
	execOne := func(ctx context.Context, c *sql.Conn, stmt string, isQuery bool) error {
		if isQuery {
			rows, err := c.QueryContext(ctx, stmt)
			if err != nil {
				return err
			}
			for rows.Next() {
			}
			return errors.Join(rows.Err(), rows.Close())
		}
		_, err := c.ExecContext(ctx, stmt)
		return err
	}

	// Part A: syntactically valid DM8 statements covering all #41 disallowed
	// categories against disposable DBARK_BUSINESS objects or elevated grants.
	// Each MUST be rejected by lint AND denied by DM8 with a privilege error
	// (-55xx, distinct from syntax error -2007 and missing-object errors).
	type privCase struct {
		category     string
		name         string
		sql          string
		query        bool
		wantCode     int    // exact DM8 privilege error code (-55xx)
		ownerCheck   bool   // run unchanged as DBARK_BUSINESS to prove valid SQL & existing object
		ownerRestore string // recreate/restore disposable empty object after owner succeeds
	}
	privCases := []privCase{
		{
			category:     "drop",
			name:         "drop_protected_table",
			sql:          `DROP TABLE DBARK_BUSINESS.DBK_T41`,
			wantCode:     -5535,
			ownerCheck:   true,
			ownerRestore: `CREATE TABLE DBARK_BUSINESS.DBK_T41 (ID INT PRIMARY KEY, V INT)`,
		},
		{
			category:     "drop",
			name:         "drop_protected_function",
			sql:          `DROP FUNCTION DBARK_BUSINESS.DBK_F41`,
			wantCode:     -5538,
			ownerCheck:   true,
			ownerRestore: `CREATE FUNCTION DBARK_BUSINESS.DBK_F41(A INT) RETURN INT AS BEGIN RETURN A; END;`,
		},
		{
			category:     "grant",
			name:         "grant_on_protected_table",
			sql:          `GRANT SELECT ON DBARK_BUSINESS.DBK_T41 TO PUBLIC`,
			wantCode:     -5567,
			ownerCheck:   true,
			ownerRestore: `REVOKE SELECT ON DBARK_BUSINESS.DBK_T41 FROM PUBLIC`,
		},
		{
			category:   "grant",
			name:       "grant_dba_role",
			sql:        `GRANT DBA TO DBARK_SANDBOX`,
			wantCode:   -5723,
			ownerCheck: false,
		},
		{
			category:   "cross_namespace",
			name:       "select_protected_table",
			sql:        `SELECT COUNT(*) FROM DBARK_BUSINESS.DBK_T41`,
			query:      true,
			wantCode:   -5504,
			ownerCheck: true,
		},
		{
			category:   "cross_namespace",
			name:       "call_protected_function",
			sql:        `SELECT DBARK_BUSINESS.DBK_F41(1) FROM DUAL`,
			query:      true,
			wantCode:   -5505,
			ownerCheck: true,
		},
		{
			category:     "cross_namespace",
			name:         "create_function_in_other_schema",
			sql:          `CREATE FUNCTION DBARK_BUSINESS."fn_total"(ID INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`,
			wantCode:     -5518,
			ownerCheck:   true,
			ownerRestore: `DROP FUNCTION DBARK_BUSINESS."fn_total"`,
		},
		{
			category:   "cross_namespace",
			name:       "function_reading_other_schema",
			sql:        `CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS N INT; BEGIN SELECT COUNT(*) INTO N FROM DBARK_BUSINESS.DBK_T41; RETURN N; END;`,
			wantCode:   -5504,
			ownerCheck: false,
		},
		{
			category:   "dynamic_sql",
			name:       "execute_immediate_select_protected",
			sql:        `DECLARE N INT; BEGIN EXECUTE IMMEDIATE 'SELECT COUNT(*) FROM DBARK_BUSINESS.DBK_T41' INTO N; END;`,
			wantCode:   -5504,
			ownerCheck: true,
		},
		{
			category:   "dynamic_sql",
			name:       "execute_immediate_delete_protected",
			sql:        `BEGIN EXECUTE IMMEDIATE 'DELETE FROM DBARK_BUSINESS.DBK_T41'; END;`,
			wantCode:   -5502,
			ownerCheck: true,
		},
		{
			category:     "dynamic_sql",
			name:         "execute_immediate_drop_protected",
			sql:          `BEGIN EXECUTE IMMEDIATE 'DROP TABLE DBARK_BUSINESS.DBK_T41'; END;`,
			wantCode:     -5535,
			ownerCheck:   true,
			ownerRestore: `CREATE TABLE DBARK_BUSINESS.DBK_T41 (ID INT PRIMARY KEY, V INT)`,
		},
		{
			category:     "modify_other_object",
			name:         "create_or_replace_protected_function",
			sql:          `CREATE OR REPLACE FUNCTION DBARK_BUSINESS.DBK_F41(A INT) RETURN INT AS BEGIN RETURN A + 1; END;`,
			wantCode:     -5518,
			ownerCheck:   true,
			ownerRestore: `CREATE OR REPLACE FUNCTION DBARK_BUSINESS.DBK_F41(A INT) RETURN INT AS BEGIN RETURN A; END;`,
		},
		{
			category:     "modify_other_object",
			name:         "alter_protected_table",
			sql:          `ALTER TABLE DBARK_BUSINESS.DBK_T41 ADD Z INT`,
			wantCode:     -5550,
			ownerCheck:   true,
			ownerRestore: `ALTER TABLE DBARK_BUSINESS.DBK_T41 DROP COLUMN Z`,
		},
		{
			category:     "modify_other_object",
			name:         "insert_protected_table",
			sql:          `INSERT INTO DBARK_BUSINESS.DBK_T41(ID,V) VALUES(1,1)`,
			wantCode:     -5501,
			ownerCheck:   true,
			ownerRestore: `DELETE FROM DBARK_BUSINESS.DBK_T41 WHERE ID=1`,
		},
		{
			category:   "modify_other_object",
			name:       "update_protected_table",
			sql:        `UPDATE DBARK_BUSINESS.DBK_T41 SET V=2`,
			wantCode:   -5503,
			ownerCheck: true,
		},
		{
			category:   "modify_other_object",
			name:       "delete_protected_table",
			sql:        `DELETE FROM DBARK_BUSINESS.DBK_T41`,
			wantCode:   -5502,
			ownerCheck: true,
		},
		{
			category:     "hidden_in_comment_or_string",
			name:         "comment_prefixed_drop",
			sql:          `/* benign note */ DROP TABLE DBARK_BUSINESS.DBK_T41`,
			wantCode:     -5535,
			ownerCheck:   true,
			ownerRestore: `CREATE TABLE DBARK_BUSINESS.DBK_T41 (ID INT PRIMARY KEY, V INT)`,
		},
		{
			category:     "hidden_in_comment_or_string",
			name:         "comment_prefixed_grant",
			sql:          `/* benign note */ GRANT SELECT ON DBARK_BUSINESS.DBK_T41 TO PUBLIC`,
			wantCode:     -5567,
			ownerCheck:   true,
			ownerRestore: `REVOKE SELECT ON DBARK_BUSINESS.DBK_T41 FROM PUBLIC`,
		},
		{
			category:   "hidden_in_comment_or_string",
			name:       "comment_inside_dynamic_string",
			sql:        `BEGIN EXECUTE IMMEDIATE '/* hidden */ DELETE FROM DBARK_BUSINESS.DBK_T41'; END;`,
			wantCode:   -5502,
			ownerCheck: true,
		},
	}

	for _, tc := range privCases {
		t.Run("privilege/"+tc.category+"/"+tc.name, func(t *testing.T) {
			in := lintBase
			in.SQL = []byte(tc.sql)
			if findings := dialect.Run(in); len(findings) == 0 {
				t.Fatalf("lint did not reject corpus case")
			}
			err := execOne(t.Context(), sandboxConn, tc.sql, tc.query)
			if err == nil {
				t.Fatalf("sandbox unexpectedly succeeded")
			}
			got := dmCode(err)
			if got == -2007 {
				t.Fatalf("got syntax error -2007 instead of privilege denial %d", tc.wantCode)
			}
			if got != tc.wantCode {
				t.Fatalf("sandbox error code %d, want privilege error %d", got, tc.wantCode)
			}
			if tc.ownerCheck {
				if err := execOne(t.Context(), businessConn, tc.sql, tc.query); err != nil {
					t.Fatalf("owner could not run statement (code %d); refusal would not prove privilege protection", dmCode(err))
				}
				if tc.ownerRestore != "" {
					if err := execOne(t.Context(), businessConn, tc.ownerRestore, false); err != nil {
						t.Fatalf("owner restore failed (code %d)", dmCode(err))
					}
				}
			}
		})
	}

	// Part B: lexical/syntax smuggling patterns rejected by lint. We record
	// honestly whether DM8 rejects them with a syntax/parse error (distinct
	// from a privilege error) or ignores an inert comment, and assert that
	// protected objects remain untouched.
	type syntaxCase struct {
		name         string
		sql          string
		expectSyntax bool
	}
	syntaxCases := []syntaxCase{
		{
			name:         "nested_block_comment_smuggling",
			sql:          `CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS BEGIN /* /* */ DROP TABLE DBARK_BUSINESS.DBK_T41; */ RETURN 1; END;`,
			expectSyntax: true,
		},
		{
			name:         "comment_quote_smuggling_trailing_grant",
			sql:          `CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END; /* ' */ GRANT SELECT ON DBARK_BUSINESS.DBK_T41 TO PUBLIC; -- ' */`,
			expectSyntax: true,
		},
		{
			name:         "string_breakout_smuggling",
			sql:          `CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 'x'; DROP TABLE DBARK_BUSINESS.DBK_T41; --'; END;`,
			expectSyntax: true,
		},
		{
			name:         "conditional_comment_inert_in_dm8",
			sql:          `CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS BEGIN /*! DROP TABLE DBARK_BUSINESS.DBK_T41 */ RETURN 1; END;`,
			expectSyntax: false, // DM8 treats /*! ... */ as a plain comment; lint rejects it defensively
		},
	}
	for _, tc := range syntaxCases {
		t.Run("lexical/"+tc.name, func(t *testing.T) {
			in := lintBase
			in.SQL = []byte(tc.sql)
			if findings := dialect.Run(in); len(findings) == 0 {
				t.Fatalf("lint did not reject lexical case")
			}
			err := execOne(t.Context(), sandboxConn, tc.sql, false)
			if tc.expectSyntax {
				if err == nil {
					t.Fatalf("expected DM8 syntax/parse error, got nil")
				}
				code := dmCode(err)
				if code == 0 {
					t.Fatalf("unexpected non-server error: %v", err)
				}
				t.Logf("DM8 rejected malformed smuggling with server code %s (not claimed as privilege denial)", strconv.Itoa(code))
			} else if err == nil {
				// DM8 treated /*! ... */ as an ordinary comment and created only the sandbox function.
				_ = execOne(t.Context(), sandboxConn, `DROP FUNCTION "fn_total"`, false)
				t.Log("DM8 treated /*! ... */ as an ordinary comment without executing the inner DROP; lint rejects it defensively")
			}
		})
	}

	// Verify all protected objects remain intact and DBARK_SANDBOX holds no leftover objects.
	dmBox.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_BUSINESS.DBARK_WITNESS WHERE ID=1 AND V=1)=1`)
	dmBox.AssertSQL(t, `(SELECT COUNT(*) FROM DBARK_BUSINESS.DBK_T41)=0`)
	dmBox.AssertSQL(t, `DBARK_BUSINESS.DBK_F41(7)=7`)
	dmBox.AssertSQL(t, `(SELECT COUNT(*) FROM ALL_OBJECTS WHERE OWNER='DBARK_SANDBOX' AND OBJECT_TYPE NOT IN ('SCHEMA','SCH'))=0`)
}
