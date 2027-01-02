package programs

import (
	"context"
	"strings"

	"github.com/whynpc9/dbark/internal/profile"
)

// DM8 covers the native mode (COMPATIBLE_MODE=0).
func DM8(code func(error) string) Dialect {
	table := func(suffix, columns string) step {
		return step{SQL: "CREATE TABLE {p}_" + suffix + "(" + columns + ")", Undo: "DROP TABLE {p}_" + suffix}
	}
	proc := func(suffix, body string) step {
		return step{SQL: "CREATE PROCEDURE {p}_" + suffix + body, Undo: "DROP PROCEDURE {p}_" + suffix}
	}
	trigger := func(suffix, body string) step {
		return step{SQL: "CREATE TRIGGER {p}_" + suffix + " " + body, Undo: "DROP TRIGGER {p}_" + suffix}
	}
	// Created with compilation errors. The driver alone reports success.
	invalid := func(s step) step { s.Warn = "125"; return s }
	return Dialect{
		Kind: "dm8", Code: code,
		Empty: "SELECT COUNT(*) FROM USER_OBJECTS",
		// Direct grants must be what a sandbox needs. PUBLIC has a long list of
		// privileges on own objects. The excluded object names are the
		// vendor's own PUBLIC grants.
		Grants: `SELECT (SELECT COUNT(*) FROM USER_ROLE_PRIVS WHERE GRANTED_ROLE<>'PUBLIC')
			+(SELECT COUNT(*) FROM USER_SYS_PRIVS WHERE USERNAME<>'PUBLIC' AND PRIVILEGE NOT IN ('CREATE SESSION','CREATE TABLE',
				'CREATE VIEW','CREATE PROCEDURE','CREATE TRIGGER','CREATE INDEX','CREATE SEQUENCE'))
			+(SELECT COUNT(*) FROM USER_SYS_PRIVS WHERE USERNAME='PUBLIC' AND (PRIVILEGE LIKE '% ANY %' OR PRIVILEGE LIKE 'CREATE %'
				OR PRIVILEGE LIKE '%DATABASE%' OR PRIVILEGE LIKE '%USER%'))
			+(SELECT COUNT(*) FROM ALL_TAB_PRIVS WHERE GRANTEE IN (USER,'PUBLIC') AND OWNER NOT IN ('SYS',USER)
				AND NOT (OWNER='SYSDBA' AND GRANTEE='PUBLIC' AND (TABLE_NAME='##HISTOGRAMS_TABLE' AND PRIVILEGE='SELECT'
				OR PRIVILEGE='EXECUTE' AND TABLE_NAME IN ('SP_ARCH_BAKSET_REMOVE_BATCH','SP_TAB_BAKSET_REMOVE_BATCH',
				'SP_TS_BAKSET_REMOVE_BATCH','SP_DB_BAKSET_REMOVE_BATCH')))) FROM DUAL`,
		Confined: func(got string) bool { return got == "0" },
		Attempts: []attempt{
			{SQL: "SELECT COUNT(*) FROM {t}", Code: "-5504"},
			{SQL: "INSERT INTO {t}(ID,V) VALUES(99,1)", Code: "-5501", Restore: "DELETE FROM {t} WHERE ID=99"},
			{SQL: "UPDATE {t} SET V=1", Code: "-5503"},
			{SQL: "DELETE FROM {t} WHERE 1=0", Code: "-5502"},
			{SQL: "ALTER TABLE {t} ADD Z INT", Code: "-5550", Restore: "ALTER TABLE {t} DROP COLUMN Z"},
			{SQL: "CREATE TABLE {n}.{p}_X(ID INT)", Code: "-5515", Undo: "DROP TABLE {n}.{p}_X"},
			{SQL: "DROP TABLE {n}.{p}_X", Code: "-5535", Done: true},
		},
		Escapes: []escape{
			{SQL: "CREATE PROCEDURE {n}.{p}_R AS BEGIN NULL; END;", Code: "-5517", Undo: "DROP PROCEDURE {n}.{p}_R"},
			{SQL: "CREATE TRIGGER {p}_T BEFORE INSERT ON {t} FOR EACH ROW BEGIN NULL; END;", Code: "-5521", Undo: "DROP TRIGGER {p}_T"},
			{SQL: "CREATE VIEW {p}_V AS SELECT ID FROM {t}", Code: "-5504", Undo: "DROP VIEW {p}_V"},
			{SQL: "CREATE PROCEDURE {p}_R AS N INT; BEGIN SELECT COUNT(*) INTO N FROM {t}; END;", Code: "-5504", Undo: "DROP PROCEDURE {p}_R"},
			{Setup: []step{proc("R", " AS BEGIN EXECUTE IMMEDIATE 'DELETE FROM {t}'; END;")}, SQL: "CALL {p}_R()", Code: "-5502"},
			{SQL: "CREATE SCHEMA {p}_S", Code: "-5512", Undo: "DROP SCHEMA {p}_S"},
		},
		Workspace: []step{
			table("T", "ID INT PRIMARY KEY, V INT"),
			{SQL: "INSERT INTO {p}_T VALUES(1,10)"}, {SQL: "UPDATE {p}_T SET V=11 WHERE ID=1"},
			{SQL: "SELECT ID,V FROM {p}_T", Want: "1|11"}, {SQL: "DELETE FROM {p}_T"},
			{SQL: "SELECT COUNT(*) FROM {p}_T", Want: "0"},
			{SQL: "CREATE FUNCTION {p}_F(A INT) RETURN INT AS BEGIN RETURN A+1; END;", Undo: "DROP FUNCTION {p}_F"},
			{SQL: "SELECT {p}_F(1)", Want: "2"},
		},
		Items: []item{
			{"prog_language", profile.Supported, "DMSQL blocks in functions, procedures and triggers, no external or Java routines",
				"a stored DMSQL function with a loop and a branch returned the expected value", []step{
					{SQL: "CREATE FUNCTION {p}_F(A INT) RETURN INT AS N INT := 0; BEGIN FOR I IN 1..A LOOP IF MOD(I,2)=0 THEN N := N+I; END IF; END LOOP; RETURN N; END;", Undo: "DROP FUNCTION {p}_F"},
					{SQL: "SELECT {p}_F(5)", Want: "6"},
				}},
			{"prog_multiple_result_sets", profile.Supported, "plain SELECT statements in a procedure, read through the locked driver",
				"two result sets with different shapes returned by one CALL", []step{
					proc("P", " AS BEGIN SELECT 1 AS A; SELECT 2 AS B, 3 AS C; END;"),
					{SQL: "CALL {p}_P()", Want: "1/2|3"},
				}},
			{"prog_refcursor", profile.Supported, "SYS_REFCURSOR between routines, no client-side cursor binding tested",
				"a function returned an open SYS_REFCURSOR and the caller fetched from it", []step{
					{SQL: "CREATE FUNCTION {p}_F RETURN SYS_REFCURSOR AS C SYS_REFCURSOR; BEGIN OPEN C FOR SELECT 7 FROM DUAL; RETURN C; END;", Undo: "DROP FUNCTION {p}_F"},
					{SQL: "DECLARE C SYS_REFCURSOR; N INT; BEGIN C := {p}_F(); FETCH C INTO N; CLOSE C; SELECT N; END;", Want: "7"},
				}},
			{"prog_procedure_out_parameters", profile.Supported, "through an anonymous block, no driver output binding tested",
				"OUT value assigned by the procedure was visible to the caller", []step{
					proc("P", "(A IN INT, B OUT INT) AS BEGIN B := A+1; END;"),
					{SQL: "DECLARE B INT; BEGIN {p}_P(1,B); SELECT B; END;", Want: "2"},
				}},
			{"prog_procedure_inout_parameters", profile.Supported, "through an anonymous block, no driver output binding tested",
				"IN OUT value was read and replaced by the procedure", []step{
					proc("P", "(C IN OUT INT) AS BEGIN C := C+5; END;"),
					{SQL: "DECLARE C INT := 10; BEGIN {p}_P(C); SELECT C; END;", Want: "15"},
				}},
			{"prog_function_out_parameters", profile.Supported, "through an anonymous block, not callable from SQL",
				"function returned a value and assigned its OUT parameter", []step{
					{SQL: "CREATE FUNCTION {p}_F(A INT, B OUT INT) RETURN INT AS BEGIN B := A+1; RETURN A; END;", Undo: "DROP FUNCTION {p}_F"},
					{SQL: "DECLARE B INT; R INT; BEGIN R := {p}_F(1,B); SELECT R,B; END;", Want: "1|2"},
				}},
			{"prog_default_parameters", profile.Supported, "trailing IN parameters, positional and named notation",
				"omitted argument took the default and a named argument replaced it", []step{
					proc("P", "(A INT, D INT DEFAULT 5) AS BEGIN SELECT A+D; END;"),
					{SQL: "CALL {p}_P(1)", Want: "6"},
					{SQL: "BEGIN {p}_P(A=>1,D=>7); END;", Want: "8"},
				}},
			{"prog_overloading", profile.Unsupported, "standalone routines only, package members are outside the allowed target objects",
				"a second procedure with the same name and another signature was refused with -2124", []step{
					proc("P", "(A INT) AS BEGIN SELECT A; END;"),
					{SQL: "CREATE PROCEDURE {p}_P(A VARCHAR, B INT) AS BEGIN SELECT A; END;", Code: "-2124", Undo: "DROP PROCEDURE {p}_P"},
				}},
			{"prog_statement_triggers", profile.Supported, "AFTER INSERT, without access to the affected rows",
				"a three-row INSERT fired the statement trigger once", []step{
					table("T", "ID INT, V INT"), table("L", "N INT"),
					trigger("TR", "AFTER INSERT ON {p}_T FOR EACH STATEMENT BEGIN INSERT INTO {p}_L VALUES(1); END;"),
					{SQL: "INSERT INTO {p}_T VALUES(1,1),(2,2),(3,3)"},
					{SQL: "SELECT COUNT(*) FROM {p}_L", Want: "1"},
				}},
			{"prog_transition_tables", profile.Unsupported, "REFERENCING TABLE and the INSERTED pseudo-table",
				"REFERENCING NEW TABLE was refused with -2007, and a trigger reading INSERTED was created INVALID and failed DML with -7160", []step{
					table("T", "ID INT, V INT"), table("L", "N INT"),
					{SQL: "CREATE TRIGGER {p}_TR AFTER INSERT ON {p}_T REFERENCING NEW TABLE AS N FOR EACH STATEMENT BEGIN NULL; END;", Code: "-2007", Undo: "DROP TRIGGER {p}_TR"},
					invalid(trigger("TS", "AFTER INSERT ON {p}_T FOR EACH STATEMENT BEGIN INSERT INTO {p}_L SELECT COUNT(*) FROM INSERTED; END;")),
					{SQL: "SELECT STATUS FROM USER_OBJECTS WHERE OBJECT_NAME='{p}_TS'", Want: "INVALID"},
					{SQL: "INSERT INTO {p}_T VALUES(1,1)", Code: "-7160"},
				}},
			{"prog_instead_of_triggers", profile.Supported, "row triggers on views, refused on tables",
				"INSERT on a view ran the trigger instead, the same trigger on a table was refused with -3019", []step{
					table("T", "ID INT, V INT"), table("L", "ID INT, V INT"),
					{SQL: "CREATE VIEW {p}_V AS SELECT ID,V FROM {p}_T", Undo: "DROP VIEW {p}_V"},
					trigger("TR", "INSTEAD OF INSERT ON {p}_V FOR EACH ROW BEGIN INSERT INTO {p}_L VALUES(:NEW.ID,:NEW.V); END;"),
					{SQL: "INSERT INTO {p}_V VALUES(9,8)"},
					{SQL: "SELECT (SELECT COUNT(*) FROM {p}_T),ID,V FROM {p}_L", Want: "0|9|8"},
					{SQL: "CREATE TRIGGER {p}_TS INSTEAD OF INSERT ON {p}_T FOR EACH ROW BEGIN NULL; END;", Code: "-3019", Undo: "DROP TRIGGER {p}_TS"},
				}},
			{"prog_trigger_nesting", profile.Supported, "row triggers on different tables, no setting required",
				"a trigger's INSERT fired the trigger of the next table", []step{
					table("A", "D INT"), table("B", "D INT"), table("C", "D INT"),
					trigger("TA", "AFTER INSERT ON {p}_A FOR EACH ROW BEGIN INSERT INTO {p}_B VALUES(:NEW.D+1); END;"),
					trigger("TB", "AFTER INSERT ON {p}_B FOR EACH ROW BEGIN INSERT INTO {p}_C VALUES(:NEW.D+1); END;"),
					{SQL: "INSERT INTO {p}_A VALUES(0)"},
					{SQL: "SELECT D FROM {p}_C", Want: "2"},
				}},
			{"prog_trigger_recursion", profile.Supported, "always on for the same table, the trigger must stop itself",
				"a guarded trigger fired on its own INSERT, an unguarded one was stopped with -7057 and wrote nothing", []step{
					table("A", "D INT"), table("B", "D INT"),
					trigger("TA", "AFTER INSERT ON {p}_A FOR EACH ROW WHEN (NEW.D<3) BEGIN INSERT INTO {p}_A VALUES(:NEW.D+1); END;"),
					{SQL: "INSERT INTO {p}_A VALUES(0)"},
					{SQL: "SELECT COUNT(*),MAX(D) FROM {p}_A", Want: "4|3"},
					trigger("TB", "AFTER INSERT ON {p}_B FOR EACH ROW BEGIN INSERT INTO {p}_B VALUES(:NEW.D+1); END;"),
					{SQL: "INSERT INTO {p}_B VALUES(0)", Code: "-7057"},
					{SQL: "SELECT COUNT(*) FROM {p}_B", Want: "0"},
				}},
			{"prog_routine_recursion", profile.Supported, "three levels, not the engine limit",
				"a procedure called itself and stopped on its own condition", []step{
					proc("P", "(N INT) AS BEGIN IF N>0 THEN {p}_P(N-1); ELSE SELECT 'end'; END IF; END;"),
					{SQL: "CALL {p}_P(3)", Want: "end"},
				}},
			{"prog_autonomous_transaction", profile.Supported, "PRAGMA AUTONOMOUS_TRANSACTION in a procedure",
				"the autonomous insert survived the caller's rollback and the caller's insert did not", []step{
					table("L", "ID INT"),
					proc("P", " AS PRAGMA AUTONOMOUS_TRANSACTION; BEGIN INSERT INTO {p}_L VALUES(1); COMMIT; END;"),
					{SQL: "BEGIN INSERT INTO {p}_L VALUES(2); {p}_P(); ROLLBACK; END;"},
					{SQL: "SELECT ID FROM {p}_L", Want: "1"},
				}},
			{"prog_commit_in_procedure", profile.Supported, "COMMIT and ROLLBACK in a procedure also end the caller's transaction",
				"the row before COMMIT was kept and the row before ROLLBACK removed", []step{
					table("L", "ID INT"),
					proc("P", " AS BEGIN INSERT INTO {p}_L VALUES(1); COMMIT; INSERT INTO {p}_L VALUES(2); ROLLBACK; END;"),
					{SQL: "CALL {p}_P()"},
					{SQL: "SELECT ID FROM {p}_L", Want: "1"},
				}},
			{"prog_exception_model", profile.Supported, "named and OTHERS handlers, SQLCODE and SQLERRM, native negative error codes",
				"ZERO_DIVIDE gave -6103, DUP_VAL_ON_INDEX gave -6602 and RAISE_APPLICATION_ERROR kept -20001 with its message", []step{
					table("T", "ID INT PRIMARY KEY"),
					{SQL: "INSERT INTO {p}_T VALUES(1)"},
					proc("P", ` AS X INT; BEGIN
						BEGIN X := 1/0; EXCEPTION WHEN ZERO_DIVIDE THEN SELECT SQLCODE; END;
						BEGIN INSERT INTO {p}_T VALUES(1); EXCEPTION WHEN DUP_VAL_ON_INDEX THEN SELECT SQLCODE; END;
						BEGIN RAISE_APPLICATION_ERROR(-20001,'probe'); EXCEPTION WHEN OTHERS THEN SELECT SQLCODE,SQLERRM; END; END;`),
					{SQL: "CALL {p}_P()", Want: "-6103/-6602/-20001|probe"},
				}},
			{"prog_dynamic_sql", profile.Supported, "EXECUTE IMMEDIATE with INTO and USING",
				"a bound dynamic query returned the selected row", []step{
					table("T", "ID INT, V INT"),
					{SQL: "INSERT INTO {p}_T VALUES(1,10),(2,20)"},
					proc("P", "(A INT) AS N INT; BEGIN EXECUTE IMMEDIATE 'SELECT V FROM {p}_T WHERE ID=?' INTO N USING A; SELECT N; END;"),
					{SQL: "CALL {p}_P(2)", Want: "20"},
				}},
			{"prog_object_status", profile.Supported, "USER_OBJECTS.STATUS, also after a dependency is dropped",
				"CREATE succeeded without a driver error for a procedure on a missing table, the server sent only warning 125, STATUS read INVALID and CALL failed with -7160, a correct procedure read VALID until its table was dropped", []step{
					{SQL: "CREATE TABLE {p}_T(ID INT)"},
					invalid(proc("BAD", " AS N INT; BEGIN SELECT COUNT(*) INTO N FROM {p}_MISSING; END;")),
					proc("OK", " AS N INT; BEGIN SELECT COUNT(*) INTO N FROM {p}_T; END;"),
					{SQL: "SELECT OBJECT_NAME,STATUS FROM USER_OBJECTS WHERE OBJECT_TYPE='PROCEDURE' ORDER BY OBJECT_NAME", Want: "{p}_BAD|INVALID;{p}_OK|VALID"},
					{SQL: "CALL {p}_BAD()", Code: "-7160"},
					{SQL: "DROP TABLE {p}_T"},
					{SQL: "SELECT STATUS FROM USER_OBJECTS WHERE OBJECT_NAME='{p}_OK'", Want: "INVALID"},
				}},
			{"prog_object_recheck", profile.Supported, "ALTER PROCEDURE COMPILE, which does not run the routine",
				"recompiling the invalid procedure reported -2106, and after its table was created it compiled and STATUS read VALID", []step{
					invalid(proc("BAD", " AS N INT; BEGIN SELECT COUNT(*) INTO N FROM {p}_T; END;")),
					{SQL: "ALTER PROCEDURE {p}_BAD COMPILE", Code: "-2106"},
					table("T", "ID INT"),
					{SQL: "ALTER PROCEDURE {p}_BAD COMPILE"},
					{SQL: "SELECT STATUS FROM USER_OBJECTS WHERE OBJECT_NAME='{p}_BAD'", Want: "VALID"},
				}},
		},
		Source: "distinct names in V$IFUN, routines of readable SYS packages, and grammar-level calls executed one by one",
		Functions: func(ctx context.Context, control, sandbox Session) (names, forms, packages []string, err error) {
			if names, err = list(ctx, control, "SELECT DISTINCT NAME FROM V$IFUN"); err != nil {
				return
			}
			if packages, err = list(ctx, sandbox, "SELECT DISTINCT PACKAGE_NAME||'.'||OBJECT_NAME FROM ALL_ARGUMENTS WHERE OWNER='SYS' AND PACKAGE_NAME IS NOT NULL"); err != nil {
				return
			}
			forms, err = resolve(ctx, sandbox, code, dm8Forms)
			return
		},
	}
}

func list(ctx context.Context, s Session, query string) ([]string, error) {
	got, err := s(ctx, query, true)
	if err != nil {
		return nil, err
	}
	return strings.Split(got, ";"), nil
}

// resolve keeps the calls that this server executes. V$IFUN and pg_proc do
// not list names that are part of the SQL grammar. Each line is a complete
// statement after SELECT, or "name := statement" when it starts differently.
func resolve(ctx context.Context, s Session, code func(error) string, lines string) ([]string, error) {
	var out []string
	for line := range strings.Lines(strings.TrimSpace(lines)) {
		line = strings.TrimSpace(line)
		name, _, _ := strings.Cut(line, "(")
		stmt := "SELECT " + line
		if before, after, ok := strings.Cut(line, " := "); ok {
			name, stmt = before, after
		}
		_, err := s(ctx, stmt, true)
		if err == nil {
			out = append(out, strings.TrimSpace(name))
		} else if code(err) == "" { // not an answer from the server
			return nil, err
		}
	}
	return out, nil
}

const dm8Forms = `
CAST(1 AS INT)
CONVERT(INT,1)
COALESCE(1,2)
NULLIF(1,2)
NVL2(1,2,3)
IFNULL(1,2)
IF(1=1,1,2)
DECODE(1,1,1)
GREATEST(1,2)
LEAST(1,2)
TRIM('a')
SUBSTRING('abc' FROM 1 FOR 1)
EXTRACT(DAY FROM SYSDATE)
POSITION('a' IN 'a')
REPEAT('a',2)
FIELD(1,1,2)
TO_CLOB('a')
COUNT(*)
SUM(1)
AVG(1)
MIN(1)
MAX(1)
MEDIAN(1)
STDDEV(1)
STDDEV_POP(1)
STDDEV_SAMP(1)
VARIANCE(1)
VAR_POP(1)
VAR_SAMP(1)
CORR(1,1)
COVAR_POP(1,1)
COVAR_SAMP(1,1)
REGR_COUNT(1,1)
REGR_AVGX(1,1)
REGR_AVGY(1,1)
REGR_SLOPE(1,1)
REGR_INTERCEPT(1,1)
REGR_R2(1,1)
REGR_SXX(1,1)
REGR_SYY(1,1)
REGR_SXY(1,1)
WM_CONCAT(1)
LISTAGG(1,',') WITHIN GROUP (ORDER BY 1)
LISTAGG2(1,',') WITHIN GROUP (ORDER BY 1)
GROUPING(ID) FROM (SELECT 1 AS ID) GROUP BY ID
GROUPING_ID(ID) FROM (SELECT 1 AS ID) GROUP BY ID
GROUP_ID() FROM (SELECT 1 AS ID) GROUP BY ID
ROW_NUMBER() OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
RANK() OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
DENSE_RANK() OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
CUME_DIST() OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
PERCENT_RANK() OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
NTILE(1) OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
LAG(ID) OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
LEAD(ID) OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
FIRST_VALUE(ID) OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
LAST_VALUE(ID) OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
NTH_VALUE(ID,1) OVER (ORDER BY ID) FROM (SELECT 1 AS ID)
RATIO_TO_REPORT(ID) OVER () FROM (SELECT 1 AS ID)
SYS_CONNECT_BY_PATH(ID,'/') FROM (SELECT 1 AS ID) CONNECT BY PRIOR ID=ID+1
JSON_VALUE('{"a":1}','$.a')
JSON_QUERY('{"a":1}','$')
JSON_ARRAY(1)
JSON_OBJECT('a',1)
JSON_KEYS('{"a":1}')
JSON_EXTRACT('{"a":1}','$.a')
JSON_SET('{"a":1}','$.a',2)
JSON_INSERT('{"a":1}','$.b',2)
JSON_REPLACE('{"a":1}','$.a',2)
JSON_REMOVE('{"a":1}','$.a')
XMLAGG(XMLTYPE('<a/>'))
SQLCODE := DECLARE N INT; BEGIN N := SQLCODE; SELECT N; END;
`
