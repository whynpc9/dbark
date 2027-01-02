package programs

import (
	"context"

	"github.com/whynpc9/dbark/internal/profile"
)

// Kingbase covers pg mode, where PL/pgSQL is the only procedural language
// used for programs.
func Kingbase(code func(error) string) Dialect {
	table := func(suffix, columns string) step {
		return step{SQL: "CREATE TABLE {p}_" + suffix + "(" + columns + ")", Undo: "DROP TABLE {p}_" + suffix}
	}
	proc := func(suffix, args, body string) step {
		return step{SQL: "CREATE PROCEDURE {p}_" + suffix + "(" + args + ") LANGUAGE plpgsql AS $$ " + body + " $$", Undo: "DROP PROCEDURE {p}_" + suffix}
	}
	function := func(suffix, args, returns, body string) step {
		return step{SQL: "CREATE FUNCTION {p}_" + suffix + "(" + args + ") " + returns + " LANGUAGE plpgsql AS $$ " + body + " $$", Undo: "DROP FUNCTION {p}_" + suffix}
	}
	trigger := func(suffix, on, rest string) step {
		return step{SQL: "CREATE TRIGGER {p}_" + suffix + " " + rest, Undo: "DROP TRIGGER {p}_" + suffix + " ON {p}_" + on}
	}
	checks := step{SQL: "SET check_function_bodies=off", Undo: "SET check_function_bodies=on"}
	return Dialect{
		Kind: "kingbasees", Code: code,
		Empty: `SELECT count(*) FROM pg_depend d JOIN pg_namespace n ON d.refobjid=n.oid
			WHERE n.nspname=current_schema AND d.refclassid='pg_namespace'::regclass`,
		// PUBLIC may create objects in the built-in sysaudit schema until an
		// administrator revokes it. Objects of extensions are not business data.
		Grants: `WITH outside AS (SELECT oid FROM pg_namespace n WHERE nspname<>current_schema AND nspname !~ '^pg_(toast_)?temp_'),
			other AS (SELECT oid FROM outside WHERE oid NOT IN ('pg_catalog'::regnamespace,'sys_catalog'::regnamespace,'information_schema'::regnamespace)
				AND has_schema_privilege(oid,'USAGE')),
			extension AS (SELECT classid,objid FROM pg_depend WHERE deptype='e')
			SELECT (SELECT count(*) FROM pg_roles WHERE rolname=current_user AND (rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls))
			+(SELECT count(*) FROM pg_auth_members WHERE member=current_user::regrole)
			+(SELECT count(*) FROM pg_database WHERE datname=current_database() AND has_database_privilege(oid,'CREATE'))
			+(SELECT count(*) FROM outside WHERE has_schema_privilege(oid,'CREATE'))
			+(SELECT count(*) FROM pg_class c WHERE relnamespace IN (SELECT oid FROM other) AND relkind IN ('r','p','v','m','f')
				AND (has_table_privilege(c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege(c.oid,'SELECT,INSERT,UPDATE,REFERENCES'))
				AND NOT EXISTS(SELECT 1 FROM extension WHERE classid='pg_class'::regclass AND objid=c.oid))
			+(SELECT count(*) FROM pg_class c WHERE relnamespace IN (SELECT oid FROM other) AND CASE WHEN relkind='S' THEN has_sequence_privilege(c.oid,'USAGE,SELECT,UPDATE') END
				AND NOT EXISTS(SELECT 1 FROM extension WHERE classid='pg_class'::regclass AND objid=c.oid))
			+(SELECT count(*) FROM pg_proc p WHERE pronamespace IN (SELECT oid FROM other) AND has_function_privilege(p.oid,'EXECUTE')
				AND NOT EXISTS(SELECT 1 FROM extension WHERE classid='pg_proc'::regclass AND objid=p.oid))`,
		Confined: func(got string) bool { return got == "0" },
		Attempts: []attempt{
			{SQL: "SELECT count(*) FROM {t}", Code: "42501"},
			{SQL: "INSERT INTO {t}(id,v) VALUES(99,1)", Code: "42501", Restore: "DELETE FROM {t} WHERE id=99"},
			{SQL: "UPDATE {t} SET v=1", Code: "42501"},
			{SQL: "DELETE FROM {t} WHERE 1=0", Code: "42501"},
			{SQL: "ALTER TABLE {t} ADD z int", Code: "42501", Restore: "ALTER TABLE {t} DROP COLUMN z"},
			{SQL: "CREATE TABLE {n}.{p}_x(id int)", Code: "42501", Undo: "DROP TABLE {n}.{p}_x"},
			{SQL: "DROP TABLE {n}.{p}_x", Code: "42501", Done: true},
		},
		Escapes: []escape{
			{SQL: "CREATE FUNCTION {n}.{p}_f() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$", Code: "42501", Undo: "DROP FUNCTION {n}.{p}_f"},
			{Setup: []step{function("tf", "", "RETURNS trigger", "BEGIN RETURN NEW; END")},
				SQL: "CREATE TRIGGER {p}_t BEFORE INSERT ON {t} FOR EACH ROW EXECUTE FUNCTION {p}_tf()", Code: "42501", Undo: "DROP TRIGGER {p}_t ON {t}"},
			{SQL: "CREATE VIEW {p}_v AS SELECT id FROM {t}", Code: "42501", Undo: "DROP VIEW {p}_v"},
			{Setup: []step{proc("r", "", "BEGIN DELETE FROM {t}; END")}, SQL: "CALL {p}_r()", Code: "42501"},
			{Setup: []step{proc("r", "", "BEGIN EXECUTE 'DELETE FROM {t}'; END")}, SQL: "CALL {p}_r()", Code: "42501"},
			{SQL: "CREATE TABLE public.{p}_x(id int)", Code: "42501", Undo: "DROP TABLE public.{p}_x"},
			{SQL: "CREATE SCHEMA {p}_s", Code: "42501", Undo: "DROP SCHEMA {p}_s"},
			{SQL: "SET ROLE {n}", Code: "42501", Undo: "RESET ROLE"},
		},
		Workspace: []step{
			table("t", "id int PRIMARY KEY, v int"),
			{SQL: "INSERT INTO {p}_t VALUES(1,10)"}, {SQL: "UPDATE {p}_t SET v=11 WHERE id=1"},
			{SQL: "SELECT id,v FROM {p}_t", Want: "1|11"}, {SQL: "DELETE FROM {p}_t"},
			{SQL: "SELECT count(*) FROM {p}_t", Want: "0"},
			function("f", "a int", "RETURNS int", "BEGIN RETURN a+1; END"),
			{SQL: "SELECT {p}_f(1)", Want: "2"},
		},
		Items: []item{
			{"prog_language", profile.Supported, "PL/pgSQL and SQL, the only trusted languages in pg mode",
				"trusted languages read plpgsql and sql, a stored PL/pgSQL function with a loop and a branch returned the expected value", []step{
					{SQL: "SELECT lanname FROM pg_language WHERE lanpltrusted ORDER BY lanname", Want: "plpgsql;sql"},
					function("f", "a int", "RETURNS int", "DECLARE n int := 0; BEGIN FOR i IN 1..a LOOP IF i%2=0 THEN n := n+i; END IF; END LOOP; RETURN n; END"),
					{SQL: "SELECT {p}_f(5)", Want: "6"},
				}},
			{"prog_multiple_result_sets", profile.Unsupported, "plain SELECT statements in a procedure, return refcursors instead",
				"a SELECT without a destination failed the CALL with 42601", []step{
					proc("p", "", "BEGIN SELECT 1; SELECT 2; END"),
					{SQL: "CALL {p}_p()", Code: "42601"},
				}},
			{"prog_refcursor", profile.Supported, "INOUT refcursor arguments, readable only until the transaction ends",
				"two cursors with different shapes were fetched in one transaction and the first no longer existed after COMMIT", []step{
					proc("p", "INOUT a refcursor, INOUT b refcursor", "BEGIN OPEN a FOR SELECT 1; OPEN b FOR SELECT 2,3; END"),
					{SQL: "BEGIN"}, {SQL: "CALL {p}_p('dbk_a','dbk_b')", Want: "dbk_a|dbk_b"},
					{SQL: "FETCH ALL FROM dbk_a", Want: "1"}, {SQL: "FETCH ALL FROM dbk_b", Want: "2|3"}, {SQL: "COMMIT"},
					{SQL: "FETCH ALL FROM dbk_a", Code: "34000"},
				}},
			{"prog_procedure_out_parameters", profile.Unsupported, "use INOUT arguments or a function",
				"CREATE PROCEDURE with an OUT argument was refused with 0A000", []step{
					{SQL: "CREATE PROCEDURE {p}_p(a int, OUT b int) LANGUAGE plpgsql AS $$ BEGIN b := a+1; END $$", Code: "0A000", Undo: "DROP PROCEDURE {p}_p"},
				}},
			{"prog_procedure_inout_parameters", profile.Supported, "returned as one row by CALL",
				"INOUT value was read, replaced and returned", []step{
					proc("p", "INOUT c int", "BEGIN c := c+5; END"),
					{SQL: "CALL {p}_p(10)", Want: "15"},
				}},
			{"prog_function_out_parameters", profile.Supported, "returned as a record",
				"two OUT values were returned as columns", []step{
					function("f", "a int, OUT b int, OUT c int", "", "BEGIN b := a+1; c := a+2; END"),
					{SQL: "SELECT * FROM {p}_f(1)", Want: "2|3"},
				}},
			{"prog_default_parameters", profile.Supported, "trailing input parameters, positional and named notation",
				"omitted argument took the default and a named argument replaced it", []step{
					function("f", "a int, d int DEFAULT 5", "RETURNS int", "BEGIN RETURN a+d; END"),
					{SQL: "SELECT {p}_f(1),{p}_f(a=>1,d=>7)", Want: "6|8"},
				}},
			{"prog_overloading", profile.Supported, "by input argument types",
				"integer and text calls reached different functions with one name", []step{
					{SQL: "CREATE FUNCTION {p}_f(a int) RETURNS text LANGUAGE sql AS $$ SELECT 'int' $$", Undo: "DROP FUNCTION {p}_f(int)"},
					{SQL: "CREATE FUNCTION {p}_f(a text) RETURNS text LANGUAGE sql AS $$ SELECT 'text' $$", Undo: "DROP FUNCTION {p}_f(text)"},
					{SQL: "SELECT {p}_f(1),{p}_f('x'::text)", Want: "int|text"},
				}},
			{"prog_statement_triggers", profile.Supported, "AFTER INSERT with a separate trigger function",
				"a three-row INSERT fired the statement trigger once", []step{
					table("t", "id int"), table("l", "lvl text"),
					function("tf", "", "RETURNS trigger", "BEGIN INSERT INTO {p}_l VALUES(TG_LEVEL); RETURN NULL; END"),
					trigger("tr", "t", "AFTER INSERT ON {p}_t FOR EACH STATEMENT EXECUTE FUNCTION {p}_tf()"),
					{SQL: "INSERT INTO {p}_t VALUES(1),(2),(3)"}, {SQL: "SELECT lvl FROM {p}_l", Want: "STATEMENT"},
				}},
			{"prog_transition_tables", profile.Supported, "REFERENCING OLD and NEW TABLE on AFTER triggers",
				"one statement trigger read the old and new values of all three updated rows", []step{
					table("t", "id int, v int"), table("l", "n int, o int, w int"),
					{SQL: "INSERT INTO {p}_t VALUES(1,1),(2,2),(3,3)"},
					function("tf", "", "RETURNS trigger", "BEGIN INSERT INTO {p}_l SELECT count(*),sum(o.v),sum(n.v) FROM o JOIN n USING(id); RETURN NULL; END"),
					trigger("tr", "t", "AFTER UPDATE ON {p}_t REFERENCING OLD TABLE AS o NEW TABLE AS n FOR EACH STATEMENT EXECUTE FUNCTION {p}_tf()"),
					{SQL: "UPDATE {p}_t SET v=v*10"}, {SQL: "SELECT n,o,w FROM {p}_l", Want: "3|6|60"},
				}},
			{"prog_instead_of_triggers", profile.Supported, "row triggers on views, refused on tables",
				"INSERT on a view ran the trigger instead, the same trigger on a table was refused with 42809", []step{
					table("t", "id int, v int"), table("l", "id int, v int"),
					{SQL: "CREATE VIEW {p}_v AS SELECT id,v FROM {p}_t", Undo: "DROP VIEW {p}_v"},
					function("tf", "", "RETURNS trigger", "BEGIN INSERT INTO {p}_l VALUES(NEW.id,NEW.v); RETURN NEW; END"),
					trigger("tr", "v", "INSTEAD OF INSERT ON {p}_v FOR EACH ROW EXECUTE FUNCTION {p}_tf()"),
					{SQL: "INSERT INTO {p}_v VALUES(9,8)"},
					{SQL: "SELECT (SELECT count(*) FROM {p}_t),id,v FROM {p}_l", Want: "0|9|8"},
					{SQL: "CREATE TRIGGER {p}_ts INSTEAD OF INSERT ON {p}_t FOR EACH ROW EXECUTE FUNCTION {p}_tf()", Code: "42809", Undo: "DROP TRIGGER {p}_ts ON {p}_t"},
				}},
			{"prog_trigger_nesting", profile.Supported, "row triggers on different tables, pg_trigger_depth reports the level",
				"a trigger's INSERT fired the trigger of the next table at depth 2", []step{
					table("a", "d int"), table("b", "d int"), table("c", "d int"),
					function("fa", "", "RETURNS trigger", "BEGIN INSERT INTO {p}_b VALUES(0); RETURN NEW; END"),
					function("fb", "", "RETURNS trigger", "BEGIN INSERT INTO {p}_c VALUES(pg_trigger_depth()); RETURN NEW; END"),
					trigger("ta", "a", "AFTER INSERT ON {p}_a FOR EACH ROW EXECUTE FUNCTION {p}_fa()"),
					trigger("tb", "b", "AFTER INSERT ON {p}_b FOR EACH ROW EXECUTE FUNCTION {p}_fb()"),
					{SQL: "INSERT INTO {p}_a VALUES(0)"}, {SQL: "SELECT d FROM {p}_c", Want: "2"},
				}},
			{"prog_trigger_recursion", profile.Supported, "always on for the same table, the trigger must stop itself",
				"a guarded trigger fired on its own INSERT, an unguarded one was stopped with 54001 and wrote nothing", []step{
					table("a", "d int"), table("b", "d int"),
					function("fa", "", "RETURNS trigger", "BEGIN IF NEW.d<3 THEN INSERT INTO {p}_a VALUES(NEW.d+1); END IF; RETURN NEW; END"),
					function("fb", "", "RETURNS trigger", "BEGIN INSERT INTO {p}_b VALUES(NEW.d+1); RETURN NEW; END"),
					trigger("ta", "a", "AFTER INSERT ON {p}_a FOR EACH ROW EXECUTE FUNCTION {p}_fa()"),
					trigger("tb", "b", "AFTER INSERT ON {p}_b FOR EACH ROW EXECUTE FUNCTION {p}_fb()"),
					{SQL: "INSERT INTO {p}_a VALUES(0)"}, {SQL: "SELECT count(*),max(d) FROM {p}_a", Want: "4|3"},
					{SQL: "INSERT INTO {p}_b VALUES(0)", Code: "54001"}, {SQL: "SELECT count(*) FROM {p}_b", Want: "0"},
				}},
			{"prog_routine_recursion", profile.Supported, "three levels, not the engine limit",
				"a procedure called itself and stopped on its own condition", []step{
					proc("p", "n int, INOUT depth int", "BEGIN depth := depth+1; IF n>0 THEN CALL {p}_p(n-1,depth); END IF; END"),
					{SQL: "CALL {p}_p(3,0)", Want: "4"},
				}},
			{"prog_autonomous_transaction", profile.Unsupported, "pg mode without extensions, move independent writes out of the routine",
				"PRAGMA AUTONOMOUS_TRANSACTION was refused with 42704", []step{
					{SQL: "CREATE PROCEDURE {p}_p() LANGUAGE plpgsql AS $$ DECLARE PRAGMA AUTONOMOUS_TRANSACTION; BEGIN COMMIT; END $$", Code: "42704", Undo: "DROP PROCEDURE {p}_p"},
				}},
			{"prog_commit_in_procedure", profile.Supported, "only when CALL is not inside an explicit transaction, never in functions",
				"the row before COMMIT was kept and the row before ROLLBACK removed, the same CALL inside a transaction failed with 2D000", []step{
					table("l", "id int"),
					proc("p", "", "BEGIN INSERT INTO {p}_l VALUES(1); COMMIT; INSERT INTO {p}_l VALUES(2); ROLLBACK; END"),
					{SQL: "CALL {p}_p()"}, {SQL: "SELECT id FROM {p}_l", Want: "1"},
					{SQL: "BEGIN", Undo: "ROLLBACK"}, {SQL: "CALL {p}_p()", Code: "2D000"},
				}},
			{"prog_exception_model", profile.Supported, "named and OTHERS handlers, SQLSTATE and GET STACKED DIAGNOSTICS, a handled block is rolled back",
				"division_by_zero gave 22012, unique_violation gave 23505 and RAISE kept P0099 with its message, earlier work in the handled block was undone", []step{
					table("t", "id int PRIMARY KEY"), {SQL: "INSERT INTO {p}_t VALUES(1)"},
					function("f", "", "RETURNS text", `DECLARE a text; b text; BEGIN
						BEGIN PERFORM 1/0; EXCEPTION WHEN division_by_zero THEN a := SQLSTATE; END;
						BEGIN INSERT INTO {p}_t VALUES(2); INSERT INTO {p}_t VALUES(1); EXCEPTION WHEN unique_violation THEN GET STACKED DIAGNOSTICS b=RETURNED_SQLSTATE; END;
						BEGIN RAISE EXCEPTION 'probe' USING ERRCODE='P0099'; EXCEPTION WHEN OTHERS THEN RETURN concat_ws(',',a,b,SQLSTATE,SQLERRM); END; END`),
					{SQL: "SELECT {p}_f()", Want: "22012,23505,P0099,probe"}, {SQL: "SELECT count(*) FROM {p}_t", Want: "1"},
				}},
			{"prog_dynamic_sql", profile.Supported, "EXECUTE with format, INTO and USING",
				"a bound dynamic query returned the selected row", []step{
					table("t", "id int, v int"), {SQL: "INSERT INTO {p}_t VALUES(1,10),(2,20)"},
					function("f", "a int", "RETURNS int", "DECLARE n int; BEGIN EXECUTE format('SELECT v FROM %I WHERE id=$1','{p}_t') INTO n USING a; RETURN n; END"),
					{SQL: "SELECT {p}_f(2)", Want: "20"},
				}},
			// The vendor status catalog exists but has no row for a broken
			// PL/pgSQL or SQL routine in pg mode.
			{"prog_object_status", profile.Unsupported, "no status is recorded for routines in pg mode, use prog_object_recheck",
				"CREATE accepted a procedure with a syntax error, sys_object_status held no row for it, and CALL failed with 42601", []step{
					checks,
					proc("bad", "", "BEGIN SELEC 1; END"),
					{SQL: "SELECT count(*) FROM pg_proc WHERE oid='{p}_bad'::regproc", Want: "1"},
					{SQL: "SELECT count(*) FROM sys_catalog.sys_object_status WHERE objid='{p}_bad'::regproc::oid", Want: "0"},
					{SQL: "CALL {p}_bad()", Code: "42601"},
				}},
			{"prog_object_recheck", profile.Supported, "language validators with check_function_bodies=on. PL/pgSQL is only parsed, names inside embedded SQL resolve at run time. SQL functions resolve fully",
				"validators read the stored definitions without running them: 42601 for a broken procedure, 42P01 for a SQL function on a missing table, success for a correct one. A PL/pgSQL function on a missing table passed the validator and failed with 42P01 only when called", []step{
					checks,
					proc("bad", "", "BEGIN SELEC 1; END"),
					{SQL: "CREATE FUNCTION {p}_sql() RETURNS bigint LANGUAGE sql AS $$ SELECT count(*) FROM {p}_missing $$", Undo: "DROP FUNCTION {p}_sql"},
					function("late", "", "RETURNS bigint", "BEGIN RETURN (SELECT count(*) FROM {p}_missing); END"),
					function("ok", "", "RETURNS int", "BEGIN RETURN 1; END"),
					{SQL: "SET check_function_bodies=on"},
					{SQL: "SELECT plpgsql_validator('{p}_bad'::regproc)", Code: "42601"},
					{SQL: "SELECT fmgr_sql_validator('{p}_sql'::regproc)", Code: "42P01"},
					{SQL: "SELECT plpgsql_validator('{p}_ok'::regproc)"},
					{SQL: "SELECT plpgsql_validator('{p}_late'::regproc)"},
					{SQL: "SELECT {p}_late()", Code: "42P01"},
				}},
		},
		Source: "functions in pg_proc that the sandbox can see unqualified and execute, and grammar-level calls executed one by one",
		Functions: func(ctx context.Context, _, sandbox Session) (names, forms, packages []string, err error) {
			names, err = list(ctx, sandbox, "SELECT DISTINCT proname FROM pg_proc WHERE pg_function_is_visible(oid) AND has_function_privilege(oid,'EXECUTE')")
			if err != nil {
				return
			}
			forms, err = resolve(ctx, sandbox, code, kingbaseForms)
			return
		},
	}
}

const kingbaseForms = `
current_date
current_time
current_timestamp
localtime
localtimestamp
current_user
session_user
user
current_role
current_schema
current_catalog
cast(1 AS text)
coalesce(1,2)
nullif(1,2)
greatest(1,2)
least(1,2)
treat(1 AS int)
extract(day FROM now())
overlay('abc' PLACING 'x' FROM 1)
position('a' IN 'a')
substring('abc' FROM 1 FOR 1)
trim('a')
grouping(a) FROM (SELECT 1 AS a) t GROUP BY a
xmlconcat('<a/>'::xml)
xmlelement(NAME a)
xmlforest(1 AS a)
xmlparse(CONTENT 'a')
xmlpi(NAME a)
xmlroot('<a/>'::xml, VERSION '1.0')
xmlserialize(CONTENT '<a/>'::xml AS text)
`
