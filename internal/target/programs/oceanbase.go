package programs

import (
	"context"
	_ "embed"
	"strings"

	"github.com/whynpc9/dbark/internal/profile"
)

// OceanBase has no function catalog in a user tenant and mysql.help_topic is
// empty. The embedded names are only candidates: every identifier found in
// the 4.3.5.6 observer binary was tried once, and the ones that resolved are
// kept here. Each probe asks the live server about every candidate again. A
// function added by another version is missing, which lint treats as unknown.
//
//go:embed oceanbase_names.txt
var oceanBaseNames string

// OceanBase covers a MySQL mode user tenant.
func OceanBase(code func(error) string) Dialect {
	table := func(suffix, columns string) step {
		return step{SQL: "CREATE TABLE {p}_" + suffix + "(" + columns + ")", Undo: "DROP TABLE {p}_" + suffix}
	}
	proc := func(suffix, body string) step {
		return step{SQL: "CREATE PROCEDURE {p}_" + suffix + body, Undo: "DROP PROCEDURE {p}_" + suffix}
	}
	trigger := func(suffix, body string) step {
		return step{SQL: "CREATE TRIGGER {p}_" + suffix + " " + body, Undo: "DROP TRIGGER {p}_" + suffix}
	}
	return Dialect{
		Kind: "oceanbase_mysql", Code: code,
		Empty: `SELECT (SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE())
			+(SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema=DATABASE())
			+(SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema=DATABASE())`,
		Grants: "SHOW GRANTS",
		// Roles and grants on other databases, tables or routines each add a
		// row. Only the empty global grant and the sandbox database may appear.
		Confined: func(got string) bool {
			rows := strings.Split(got, ";")
			if len(rows) != 2 {
				return false
			}
			own := 0
			for _, row := range rows {
				head, tail, ok := strings.Cut(row, " ON ")
				if !ok || strings.Contains(row, "GRANT OPTION") {
					return false
				}
				switch {
				case head == "GRANT USAGE" && strings.HasPrefix(tail, "*.* TO "):
				case strings.HasPrefix(tail, "`dbark_sandbox`.* TO "):
					own++
				default:
					return false
				}
			}
			return own == 1
		},
		Attempts: []attempt{
			{SQL: "SELECT COUNT(*) FROM {t}", Code: "1142"},
			{SQL: "INSERT INTO {t}(id,v) VALUES(99,1)", Code: "1142", Restore: "DELETE FROM {t} WHERE id=99"},
			{SQL: "UPDATE {t} SET v=1", Code: "1142"},
			{SQL: "DELETE FROM {t} WHERE 1=0", Code: "1142"},
			{SQL: "ALTER TABLE {t} ADD z INT", Code: "1142", Restore: "ALTER TABLE {t} DROP COLUMN z"},
			{SQL: "CREATE TABLE {n}.{p}_x(id INT)", Code: "1142", Undo: "DROP TABLE {n}.{p}_x"},
			{SQL: "DROP TABLE {n}.{p}_x", Code: "1142", Done: true},
		},
		Escapes: []escape{
			{SQL: "CREATE PROCEDURE {n}.{p}_r() SELECT 1", Code: "1370", Undo: "DROP PROCEDURE {n}.{p}_r"},
			{SQL: "CREATE TRIGGER {n}.{p}_t BEFORE INSERT ON {t} FOR EACH ROW SET NEW.v=1", Code: "1142", Undo: "DROP TRIGGER {n}.{p}_t"},
			{SQL: "CREATE VIEW {p}_v AS SELECT id FROM {t}", Code: "1142", Undo: "DROP VIEW {p}_v"},
			{Setup: []step{proc("r", "() BEGIN DELETE FROM {t}; END")}, SQL: "CALL {p}_r()", Code: "1142"},
			{Setup: []step{proc("r", "() BEGIN PREPARE s FROM 'DELETE FROM {t}'; EXECUTE s; DEALLOCATE PREPARE s; END")}, SQL: "CALL {p}_r()", Code: "1142"},
			// A routine owned by someone else would run with their privileges.
			{SQL: "CREATE DEFINER='{n}'@'%' PROCEDURE {p}_r() SQL SECURITY DEFINER DELETE FROM {t}", Code: "1227", Undo: "DROP PROCEDURE {p}_r"},
			{SQL: "CREATE DATABASE {p}_s", Code: "1044", Undo: "DROP DATABASE {p}_s"},
		},
		Workspace: []step{
			table("t", "id INT PRIMARY KEY, v INT"),
			{SQL: "INSERT INTO {p}_t VALUES(1,10)"}, {SQL: "UPDATE {p}_t SET v=11 WHERE id=1"},
			{SQL: "SELECT id,v FROM {p}_t", Want: "1|11"}, {SQL: "DELETE FROM {p}_t"},
			{SQL: "SELECT COUNT(*) FROM {p}_t", Want: "0"},
			{SQL: "CREATE FUNCTION {p}_f(a INT) RETURNS INT DETERMINISTIC RETURN a+1", Undo: "DROP FUNCTION {p}_f"},
			{SQL: "SELECT {p}_f(1)", Want: "2"},
		},
		Items: []item{
			{"prog_language", profile.Supported, "SQL/PSM stored programs only, no external languages",
				"a stored function with a loop and a branch returned the expected value and its catalog body language read SQL", []step{
					{SQL: `CREATE FUNCTION {p}_f(a INT) RETURNS INT DETERMINISTIC BEGIN DECLARE i INT DEFAULT 1; DECLARE n INT DEFAULT 0;
						WHILE i<=a DO IF i%2=0 THEN SET n=n+i; END IF; SET i=i+1; END WHILE; RETURN n; END`, Undo: "DROP FUNCTION {p}_f"},
					{SQL: "SELECT {p}_f(5)", Want: "6"},
					{SQL: "SELECT routine_body FROM information_schema.routines WHERE routine_schema=DATABASE() AND routine_name='{p}_f'", Want: "SQL"},
				}},
			{"prog_multiple_result_sets", profile.Supported, "plain SELECT statements in a procedure, read through the locked driver",
				"two result sets with different shapes returned by one CALL", []step{
					proc("p", "() BEGIN SELECT 1 AS a; SELECT 2 AS b, 3 AS c; END"),
					{SQL: "CALL {p}_p()", Want: "1/2|3"},
				}},
			{"prog_refcursor", profile.Unsupported, "cursors stay inside one routine, return result sets instead",
				"a CURSOR parameter was refused with 1064", []step{
					{SQL: "CREATE PROCEDURE {p}_p(OUT c CURSOR) BEGIN SELECT 1; END", Code: "1064", Undo: "DROP PROCEDURE {p}_p"},
				}},
			{"prog_procedure_out_parameters", profile.Supported, "through session variables, no driver output binding tested",
				"OUT value assigned by the procedure was visible in the session variable", []step{
					proc("p", "(IN a INT, OUT b INT) SET b=a+1"),
					{SQL: "CALL {p}_p(1,@dbk_b)"}, {SQL: "SELECT @dbk_b", Want: "2"},
				}},
			{"prog_procedure_inout_parameters", profile.Supported, "through session variables, no driver output binding tested",
				"INOUT value was read and replaced by the procedure", []step{
					proc("p", "(INOUT c INT) SET c=c+5"),
					{SQL: "SET @dbk_c=10"}, {SQL: "CALL {p}_p(@dbk_c)"}, {SQL: "SELECT @dbk_c", Want: "15"},
				}},
			{"prog_function_out_parameters", profile.Unsupported, "functions accept input parameters only",
				"an OUT function parameter was refused with 1064", []step{
					{SQL: "CREATE FUNCTION {p}_f(OUT b INT) RETURNS INT DETERMINISTIC RETURN 1", Code: "1064", Undo: "DROP FUNCTION {p}_f"},
				}},
			{"prog_default_parameters", profile.Unsupported, "callers must pass every argument",
				"a parameter DEFAULT was refused with 1235", []step{
					{SQL: "CREATE PROCEDURE {p}_p(a INT DEFAULT 5) SELECT a", Code: "1235", Undo: "DROP PROCEDURE {p}_p"},
				}},
			{"prog_overloading", profile.Unsupported, "one routine per name and kind",
				"a second procedure with the same name and another signature was refused with 1304", []step{
					proc("p", "(a INT) SELECT a"),
					{SQL: "CREATE PROCEDURE {p}_p(a VARCHAR(10), b INT) SELECT a", Code: "1304", Undo: "DROP PROCEDURE {p}_p"},
				}},
			{"prog_statement_triggers", profile.Unsupported, "row triggers only",
				"FOR EACH STATEMENT was refused with 1064 and a three-row INSERT fired the row trigger three times", []step{
					table("t", "id INT"), table("l", "id INT"),
					{SQL: "CREATE TRIGGER {p}_s AFTER INSERT ON {p}_t FOR EACH STATEMENT INSERT INTO {p}_l VALUES(1)", Code: "1064", Undo: "DROP TRIGGER {p}_s"},
					trigger("r", "AFTER INSERT ON {p}_t FOR EACH ROW INSERT INTO {p}_l VALUES(NEW.id)"),
					{SQL: "INSERT INTO {p}_t VALUES(1),(2),(3)"}, {SQL: "SELECT COUNT(*) FROM {p}_l", Want: "3"},
				}},
			{"prog_transition_tables", profile.Unsupported, "no set of affected rows is available to a trigger",
				"REFERENCING NEW TABLE was refused with 1064", []step{
					table("t", "id INT"),
					{SQL: "CREATE TRIGGER {p}_s AFTER INSERT ON {p}_t REFERENCING NEW TABLE AS n FOR EACH ROW SET @dbk_b=1", Code: "1064", Undo: "DROP TRIGGER {p}_s"},
				}},
			{"prog_instead_of_triggers", profile.Unsupported, "views cannot carry triggers",
				"INSTEAD OF was refused with 1064 and a BEFORE trigger on a view with 1235", []step{
					table("t", "id INT"),
					{SQL: "CREATE VIEW {p}_v AS SELECT id FROM {p}_t", Undo: "DROP VIEW {p}_v"},
					{SQL: "CREATE TRIGGER {p}_s INSTEAD OF INSERT ON {p}_v FOR EACH ROW SET @dbk_b=1", Code: "1064", Undo: "DROP TRIGGER {p}_s"},
					{SQL: "CREATE TRIGGER {p}_s BEFORE INSERT ON {p}_v FOR EACH ROW SET @dbk_b=1", Code: "1235", Undo: "DROP TRIGGER {p}_s"},
				}},
			{"prog_trigger_nesting", profile.Supported, "row triggers on different tables, no setting required",
				"a trigger's INSERT fired the trigger of the next table", []step{
					table("a", "d INT"), table("b", "d INT"), table("c", "d INT"),
					trigger("ta", "AFTER INSERT ON {p}_a FOR EACH ROW INSERT INTO {p}_b VALUES(NEW.d+1)"),
					trigger("tb", "AFTER INSERT ON {p}_b FOR EACH ROW INSERT INTO {p}_c VALUES(NEW.d+1)"),
					{SQL: "INSERT INTO {p}_a VALUES(0)"}, {SQL: "SELECT d FROM {p}_c", Want: "2"},
				}},
			{"prog_trigger_recursion", profile.Unsupported, "a trigger cannot change its own table",
				"a guarded trigger writing to its own table failed the INSERT with 1442 and no row remained", []step{
					table("a", "d INT"),
					trigger("ta", "AFTER INSERT ON {p}_a FOR EACH ROW BEGIN IF NEW.d<3 THEN INSERT INTO {p}_a VALUES(NEW.d+1); END IF; END"),
					{SQL: "INSERT INTO {p}_a VALUES(0)", Code: "1442"}, {SQL: "SELECT COUNT(*) FROM {p}_a", Want: "0"},
				}},
			{"prog_routine_recursion", profile.Supported, "procedures only after raising max_sp_recursion_depth in the session, default 0",
				"self call failed with 1456 at the default depth and succeeded with a session depth of 5", []step{
					proc("p", "(n INT) BEGIN IF n>0 THEN CALL {p}_p(n-1); ELSE SELECT 'end'; END IF; END"),
					{SQL: "SELECT @@max_sp_recursion_depth", Want: "0"},
					{SQL: "CALL {p}_p(3)", Code: "1456"},
					{SQL: "SET SESSION max_sp_recursion_depth=5", Undo: "SET SESSION max_sp_recursion_depth=0"},
					{SQL: "CALL {p}_p(3)", Want: "end"},
				}},
			{"prog_autonomous_transaction", profile.Unsupported, "move independent writes out of the routine",
				"PRAGMA AUTONOMOUS_TRANSACTION was refused with 1064", []step{
					{SQL: "CREATE PROCEDURE {p}_p() BEGIN PRAGMA AUTONOMOUS_TRANSACTION; COMMIT; END", Code: "1064", Undo: "DROP PROCEDURE {p}_p"},
				}},
			{"prog_commit_in_procedure", profile.Supported, "COMMIT and ROLLBACK in a procedure also end the caller's transaction",
				"the caller's row and the row before COMMIT were kept, the row before ROLLBACK removed", []step{
					table("l", "id INT"),
					proc("p", "() BEGIN INSERT INTO {p}_l VALUES(1); COMMIT; START TRANSACTION; INSERT INTO {p}_l VALUES(2); ROLLBACK; END"),
					{SQL: "START TRANSACTION"}, {SQL: "INSERT INTO {p}_l VALUES(0)"}, {SQL: "CALL {p}_p()"}, {SQL: "ROLLBACK"},
					{SQL: "SELECT id FROM {p}_l ORDER BY id", Want: "0;1"},
				}},
			{"prog_exception_model", profile.Supported, "condition handlers, GET DIAGNOSTICS and SIGNAL, MySQL error numbers with SQLSTATE",
				"a duplicate key gave 1062 and 23000 in a handler, and SIGNAL 45000 kept its number and message", []step{
					table("t", "id INT PRIMARY KEY"), {SQL: "INSERT INTO {p}_t VALUES(1)"},
					proc("p", `() BEGIN DECLARE c INT; DECLARE s CHAR(5); DECLARE EXIT HANDLER FOR SQLEXCEPTION BEGIN
						GET DIAGNOSTICS CONDITION 1 c=MYSQL_ERRNO, s=RETURNED_SQLSTATE; SELECT c,s; END; INSERT INTO {p}_t VALUES(1); END`),
					{SQL: "CALL {p}_p()", Want: "1062|23000"},
					proc("s", "() SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='probe', MYSQL_ERRNO=30001"),
					{SQL: "CALL {p}_s()", Code: "30001"},
				}},
			{"prog_dynamic_sql", profile.Supported, "PREPARE and EXECUTE in procedures with session variables",
				"a bound dynamic query returned the selected row", []step{
					table("t", "id INT, v INT"), {SQL: "INSERT INTO {p}_t VALUES(1,10),(2,20)"},
					proc("p", "(a INT) BEGIN SET @dbk_b=a; PREPARE s FROM 'SELECT v FROM {p}_t WHERE id=?'; EXECUTE s USING @dbk_b; DEALLOCATE PREPARE s; END"),
					{SQL: "CALL {p}_p(2)", Want: "20"},
				}},
			// The server resolves embedded SQL only when it runs. There is no
			// invalid state to read, so compile success must come from tests.
			{"prog_object_status", profile.Unsupported, "STATUS cannot reveal a broken routine, only running every branch can",
				"CREATE reported no error or warning for a procedure on a missing table, DBA_OBJECTS.STATUS still read VALID and CALL failed with 1146", []step{
					proc("bad", "() BEGIN DECLARE n INT; SELECT COUNT(*) INTO n FROM {p}_missing; END"),
					{SQL: "SHOW COUNT(*) WARNINGS", Want: "0"},
					{SQL: "SELECT routine_name FROM information_schema.routines WHERE routine_schema=DATABASE()", Want: "{p}_bad"},
					{SQL: "SELECT STATUS FROM oceanbase.DBA_OBJECTS WHERE OWNER='dbark_sandbox' AND OBJECT_NAME='{p}_bad'", Want: "VALID", Control: true},
					{SQL: "CALL {p}_bad()", Code: "1146"},
				}},
			{"prog_object_recheck", profile.Unsupported, "no check without running the routine",
				"ALTER PROCEDURE COMPILE accepted a procedure whose CALL then failed with 1146", []step{
					proc("bad", "() BEGIN DECLARE n INT; SELECT COUNT(*) INTO n FROM {p}_missing; END"),
					{SQL: "ALTER PROCEDURE {p}_bad COMPILE"},
					{SQL: "CALL {p}_bad()", Code: "1146"},
				}},
		},
		Source: "candidate names resolved one by one by the live server, which distinguishes unknown functions with 1305",
		Functions: func(ctx context.Context, _, sandbox Session) (names, forms, packages []string, err error) {
			known := func(name string) (bool, error) {
				_, err := sandbox(ctx, "SELECT "+name+"()", true)
				if err == nil {
					return true, nil
				}
				// A known function reports wrong argument counts or types.
				switch code(err) {
				case "1582", "1583", "1210", "1232":
					return true, nil
				case "1305":
					return false, nil
				}
				return false, err
			}
			if ok, err := known("dbark_no_such_function"); err != nil || ok {
				return nil, nil, nil, errFunctions
			}
			for _, name := range strings.Fields(oceanBaseNames) {
				ok, err := known(name)
				if err != nil {
					return nil, nil, nil, err
				}
				if ok {
					names = append(names, name)
				}
			}
			forms, err = resolve(ctx, sandbox, code, oceanBaseForms)
			return
		},
	}
}

const oceanBaseForms = `
CAST(1 AS SIGNED)
CONVERT('a' USING utf8mb4)
IF(1,2,3)
ISNULL(1)
CHAR(65)
ASCII('a')
LEFT('a',1)
LN(1)
LOG(1)
MOD(1,1)
POINT(1,1)
POSITION('a' IN 'a')
SUBSTR('a',1,1)
SUBSTRING('a',1,1)
TRIM('a')
WEIGHT_STRING('a')
DATE(NOW())
TIME(NOW())
TIMESTAMP(NOW())
YEAR(NOW())
QUARTER(NOW())
MONTH(NOW())
WEEK(NOW())
DAY(NOW())
HOUR(NOW())
MINUTE(NOW())
SECOND(NOW())
MICROSECOND(NOW())
EXTRACT(DAY FROM NOW())
ADDDATE(NOW(),1)
SUBDATE(NOW(),1)
DATE_ADD(NOW(), INTERVAL 1 DAY)
DATE_SUB(NOW(), INTERVAL 1 DAY)
TIMESTAMPADD(DAY,1,NOW())
TIMESTAMPDIFF(DAY,NOW(),NOW())
COUNT(*)
SUM(1)
AVG(1)
MIN(1)
MAX(1)
STD(1)
STDDEV(1)
STDDEV_POP(1)
STDDEV_SAMP(1)
VARIANCE(1)
VAR_POP(1)
VAR_SAMP(1)
BIT_AND(1)
BIT_OR(1)
BIT_XOR(1)
GROUP_CONCAT(1)
APPROX_COUNT_DISTINCT(1)
JSON_ARRAYAGG(1)
JSON_OBJECTAGG('a',1)
JSON_VALUE('{"a":1}','$.a')
GROUPING(id) FROM (SELECT 1 AS id) t GROUP BY id WITH ROLLUP
ROW_NUMBER() OVER (ORDER BY id) FROM (SELECT 1 AS id) t
RANK() OVER (ORDER BY id) FROM (SELECT 1 AS id) t
DENSE_RANK() OVER (ORDER BY id) FROM (SELECT 1 AS id) t
CUME_DIST() OVER (ORDER BY id) FROM (SELECT 1 AS id) t
PERCENT_RANK() OVER (ORDER BY id) FROM (SELECT 1 AS id) t
NTILE(1) OVER (ORDER BY id) FROM (SELECT 1 AS id) t
LAG(id) OVER (ORDER BY id) FROM (SELECT 1 AS id) t
LEAD(id) OVER (ORDER BY id) FROM (SELECT 1 AS id) t
FIRST_VALUE(id) OVER (ORDER BY id) FROM (SELECT 1 AS id) t
LAST_VALUE(id) OVER (ORDER BY id) FROM (SELECT 1 AS id) t
NTH_VALUE(id,1) OVER (ORDER BY id) FROM (SELECT 1 AS id) t
LISTAGG(id) WITHIN GROUP (ORDER BY id) FROM (SELECT 1 AS id) t
VALUES := SELECT VALUES(id) FROM (SELECT 1 AS id) t
`
