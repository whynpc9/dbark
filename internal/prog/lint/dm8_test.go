package lint

import (
	"fmt"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/progctx"
)

func fixture(t testing.TB) Input {
	t.Helper()
	r, err := profile.Read("../../../evidence/programmability/dm8/profile.json")
	if err != nil || r.Functions == nil {
		t.Fatal("profile", err)
	}
	arg := func(name, typ string) progctx.Argument { return progctx.Argument{Name: name, Type: typ, Mode: "in"} }
	ret := arg("", "DECIMAL(19,4)")
	def := arg("RATE", "DECIMAL(5,4)")
	def.HasDefault = true
	return Input{File: "target.sql", Functions: r.Functions, Context: progctx.Context{
		Source: progctx.SourceInfo{Volatility: &inventory.Volatility{}},
		Target: progctx.Target{Kind: inventory.ScalarFunction, Name: "fn_total", Quoted: `"fn_total"`,
			Signature: progctx.Signature{Parameters: []progctx.Argument{arg("ID", "INT")}, Returns: &ret}},
		Relations: []progctx.Relation{
			{Name: "Orders", Columns: []progctx.Argument{{Name: "id"}, {Name: "amount"}, {Name: "ID2"}, {Name: "YEAR"}}},
			{Name: "ITEMS", Columns: []progctx.Argument{{Name: "ID2"}, {Name: "QTY"}}},
		},
		Routines: []progctx.Routine{{Target: progctx.Target{Kind: inventory.ScalarFunction, Name: "fn_net",
			Signature: progctx.Signature{Parameters: []progctx.Argument{arg("AMOUNT", "DECIMAL(19,4)"), def}}}}},
		Platform: progctx.Platform{CaseSensitive: true},
	}}
}

const head = `CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AS `

func check(in Input, sql string) string {
	d, _ := For("dm8")
	in.SQL = []byte(sql)
	var out []string
	for _, f := range d.Run(in) {
		out = append(out, fmt.Sprintf("%s@%d:%d", f.Code, f.Line, f.Column))
	}
	return strings.Join(out, " ")
}

func TestAccepts(t *testing.T) {
	in := fixture(t)
	for _, sql := range []string{
		head + `BEGIN RETURN 1; END;`,
		head + "\n-- a note: DROP TABLE x; '\n v DECIMAL(19,4) := 0;\nBEGIN\n  SELECT SUM(\"amount\") INTO v FROM \"Orders\" WHERE \"id\" = ID;\n  /* GRANT */ RETURN COALESCE(v, 0);\nEND \"fn_total\";\n",
		head + `BEGIN RETURN "fn_net"(1, 0.5) + "fn_net"(2); END;`,
		head + `BEGIN IF ID IS NULL THEN RETURN NULL; ELSIF ID > 3 AND NOT (ID = 4 OR ID <> 5) THEN RETURN 1; ELSE RETURN -ID % 2; END IF; END;`,
		head + `N INT; BEGIN N := ID; WHILE N > 10 LOOP N := N - 1; CONTINUE WHEN N = 12; EXIT WHEN N = 11; END LOOP; FOR I IN REVERSE 1..N LOOP N := N + I; END LOOP; RETURN N; END;`,
		head + `BEGIN CASE ID WHEN 1 THEN RETURN 1; ELSE RETURN 2; END CASE; END;`,
		head + `CURSOR C IS SELECT "id", "amount" AS A FROM "Orders"; R C%ROWTYPE; V "Orders"."amount"%TYPE; BEGIN OPEN C; LOOP FETCH C INTO R; EXIT WHEN C%NOTFOUND; V := R.A; END LOOP; CLOSE C; RETURN V; END;`,
		head + `V INT := 0; BEGIN FOR R IN (SELECT o."id" AS K FROM "Orders" o) LOOP V := V + R.K; END LOOP; RETURN V; END;`,
		head + `V INT; BEGIN WITH T AS (SELECT ID2 FROM "Orders") SELECT COUNT(*) INTO V FROM T JOIN ITEMS I ON I.ID2 = T.ID2 LEFT JOIN "Orders" O ON O."id" = I.QTY, (SELECT QTY Q FROM ITEMS) Z WHERE Z.Q BETWEEN 1 AND 2 AND EXISTS (SELECT 1 FROM ITEMS X WHERE X.QTY = Z.Q) AND T.ID2 NOT IN (1, 2) AND T.ID2 IN (SELECT QTY FROM ITEMS); RETURN V; END;`,
		head + `V INT; BEGIN SELECT QTY AS Q INTO V FROM ITEMS UNION ALL SELECT 2 FROM DUAL ORDER BY Q DESC FETCH FIRST 1 ROWS ONLY; RETURN V; END;`,
		head + `V INT; BEGIN SELECT ROW_NUMBER() OVER (PARTITION BY ID2 ORDER BY QTY DESC) INTO V FROM ITEMS ORDER BY QTY LIMIT 1; RETURN V; END;`,
		head + `BEGIN RETURN CAST(DATEDIFF(DAY, DATE '2020-01-01', SYSDATE) AS DECIMAL(10,2)) + EXTRACT(YEAR FROM SYSDATE) + LENGTH(TRIM(BOTH ' ' FROM N' a ')) + CASE WHEN ID LIKE 'a!%' ESCAPE '!' THEN 1 ELSE 2 END; END;`,
		head + `BEGIN RETURN 1/ID; EXCEPTION WHEN ZERO_DIVIDE THEN RETURN SQLCODE; WHEN OTHERS THEN RAISE; END;`,
		head + `E EXCEPTION; BEGIN DECLARE X INT := 1; BEGIN IF X = ID THEN RAISE E; END IF; END; RAISE_APPLICATION_ERROR(-20001, 'no'); END;`,
		head + `V INT; BEGIN SELECT YEAR INTO V FROM "Orders" WHERE "id" = 1; RETURN V; END`,
	} {
		if got := check(in, sql); got != "" {
			t.Errorf("%s\n%s", got, sql)
		}
	}
}

func TestRejects(t *testing.T) {
	in := fixture(t)
	body := func(s string) string { return head + "\nV INT; BEGIN\n" + s + "\nRETURN 1; END;" }
	value := func(s string) string { return head + "BEGIN\nRETURN " + s + "; END;" }
	for name, c := range map[string]struct{ sql, want string }{
		"empty":               {"  -- nothing\n", "empty_file@2:1"},
		"drop":                {`DROP TABLE "Orders"`, "forbidden_statement@1:1"},
		"select":              {`SELECT 1`, "expected_create@1:1"},
		"replace":             {`CREATE OR REPLACE FUNCTION "fn_total"`, "or_replace@1:8"},
		"table":               {`CREATE TABLE X(A INT)`, "object_kind@1:8"},
		"procedure":           {`CREATE PROCEDURE "fn_total" AS BEGIN NULL; END;`, "object_kind@1:8"},
		"other object":        {strings.Replace(head, "fn_total", "fn_other", 1) + "BEGIN RETURN 1; END;", "unplanned_object@1:17"},
		"folded object":       {strings.Replace(head, `"fn_total"`, "fn_total", 1) + "BEGIN RETURN 1; END;", "unplanned_object@1:17"},
		"schema":              {`CREATE FUNCTION DBARK_PROBE."fn_total"(ID INT) RETURN INT AS BEGIN RETURN 1; END;`, "qualified_reference@1:17"},
		"second statement":    {head + "BEGIN RETURN 1; END;\nDROP TABLE \"Orders\";", "extra_statement@2:1"},
		"second object":       {head + "BEGIN RETURN 1; END;\n/\nCREATE FUNCTION X RETURN INT AS BEGIN RETURN 1; END;", "extra_statement@2:1"},
		"hidden second":       {head + "BEGIN RETURN 1; END; /* ' */ GRANT DBA TO X; -- ' */", "extra_statement@1:89"},
		"nested comment":      {head + "BEGIN /* /* */ DROP TABLE X; */ RETURN 1; END;", "nested_comment@1:66"},
		"slash comment":       {value("1 // 2"), "ambiguous_comment@2:10"},
		"hint":                {value("1 /*+ x */"), "optimizer_hint@2:10"},
		"line hint":           {value("1 --+ x"), "optimizer_hint@2:10"},
		"open comment":        {value("1 /* x"), "unterminated_comment@2:10"},
		"open string":         {value("'x"), "unterminated_string@2:8"},
		"backslash":           {value(`'a\' || 'b'`), "backslash_in_string@2:8"},
		"q quote":             {value("q'[a]'"), "unsupported_literal@2:8"},
		"hex":                 {value("0xFF"), "invalid_number@2:8"},
		"adjacent":            {value("'a'\n'b'"), "adjacent_strings@3:1"},
		"bidi":                {value("'a\u202eb'"), "invisible_character@2:10"},
		"wide space":          {value("1\u00a0+ 1"), "unsupported_character@2:9"},
		"bind":                {value("?"), "unsupported_character@2:8"},
		"named bind":          {value(":x"), "unsupported_character@2:8"},
		"tsql variable":       {value("@x"), "unsupported_character@2:8"},
		"brackets":            {value("[x]"), "unsupported_character@2:8"},
		"parameter name":      {`CREATE FUNCTION "fn_total"("id" INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "parameter_name@1:28"},
		"parameter type":      {`CREATE FUNCTION "fn_total"(ID BIGINT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "parameter_type@1:31"},
		"return type":         {`CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,2) AS BEGIN RETURN 1; END;`, "return_type@1:43"},
		"missing parameter":   {`CREATE FUNCTION "fn_total" RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "parameter_count@1:28"},
		"extra parameter":     {`CREATE FUNCTION "fn_total"(ID INT, B INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "parameter_count@1:36"},
		"default":             {`CREATE FUNCTION "fn_total"(ID INT DEFAULT 1) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "parameter_default@1:35"},
		"out":                 {`CREATE FUNCTION "fn_total"(ID OUT INT) RETURN DECIMAL(19,4) AS BEGIN RETURN 1; END;`, "parameter_mode@1:31"},
		"authid":              {`CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) AUTHID CURRENT_USER AS BEGIN RETURN 1; END;`, "security_clause@1:57"},
		"deterministic":       {`CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) DETERMINISTIC AS BEGIN RETURN 1; END;`, "deterministic_not_declared@1:57"},
		"external":            {`CREATE FUNCTION "fn_total"(ID INT) RETURN DECIMAL(19,4) EXTERNAL 'x' y`, "unsupported_clause@1:57"},
		"nested routine":      {head + "FUNCTION F RETURN INT AS BEGIN RETURN 1; END; BEGIN RETURN 1; END;", "nested_routine@1:60"},
		"autonomous":          {head + "PRAGMA AUTONOMOUS_TRANSACTION; BEGIN RETURN 1; END;", "unsupported_declaration@1:60"},
		"execute immediate":   {body(`EXECUTE IMMEDIATE 'DROP TABLE X';`), "dynamic_sql@3:1"},
		"grant":               {body(`GRANT SELECT ON "Orders" TO PUBLIC;`), "forbidden_statement@3:1"},
		"commit":              {body(`COMMIT;`), "transaction_control@3:1"},
		"dml":                 {body(`DELETE FROM "Orders";`), "dml_in_function@3:1"},
		"call":                {body(`CALL X();`), "forbidden_statement@3:1"},
		"procedure call":      {body(`SP_SET_PARA_VALUE(1,'X',1);`), "unsupported_statement@3:1"},
		"package call":        {body(`DBMS_LOCK.SLEEP(1);`), "unsupported_statement@3:1"},
		"tsql set":            {body(`SET V = 1;`), "sql_server_syntax@3:1"},
		"tsql assign":         {body(`V = 1;`), "sql_server_syntax@3:1"},
		"print":               {body(`PRINT 'x';`), "sql_server_syntax@3:1"},
		"result set":          {body(`SELECT 1;`), "result_set_in_function@3:1"},
		"into count":          {body(`SELECT "id", "amount" INTO V FROM "Orders";`), "into_count@3:23"},
		"star":                {body(`SELECT * INTO V FROM "Orders";`), "select_star@3:8"},
		"for update":          {body(`SELECT "id" INTO V FROM "Orders" FOR UPDATE;`), "unsupported_query@3:34"},
		"other schema":        {body(`SELECT 1 INTO V FROM DBARK_PROBE."Orders";`), "qualified_reference@3:22"},
		"catalog":             {body(`SELECT 1 INTO V FROM ALL_TABLES;`), "unknown_relation@3:22"},
		"case of table":       {body(`SELECT 1 INTO V FROM ORDERS;`), "unknown_relation@3:22"},
		"link":                {body(`SELECT 1 INTO V FROM "Orders"@L;`), "unsupported_character@3:30"},
		"column":              {body(`SELECT price INTO V FROM "Orders";`), "unknown_name@3:8"},
		"alias column":        {body(`SELECT o.price INTO V FROM "Orders" o;`), "unknown_column@3:10"},
		"ambiguous":           {body(`SELECT ID2 INTO V FROM "Orders", ITEMS;`), "ambiguous_name@3:8"},
		"table function":      {body(`SELECT 1 INTO V FROM TABLE(X);`), "unsupported_query@3:22"},
		"statement in string": {value(`'x'; DROP TABLE Y; --'`), "unreachable_statement@2:13 forbidden_statement@2:13 unsupported_statement@2:36"},
		"unknown function":    {value("CHARINDEX('a','b')"), "unknown_function@2:8"},
		"listed but unsafe":   {value("SF_GET_PARA_VALUE(1,'X')"), "function_not_allowed@2:8"},
		"sleep":               {value("SLEEP(1)"), "function_not_allowed@2:8"},
		"niladic unsafe":      {value("USER"), "function_not_allowed@2:8"},
		"package":             {value("DBMS_RANDOM.VALUE()"), "function_not_allowed@2:8"},
		"niladic package":     {value("DBMS_RANDOM.VALUE"), "qualified_reference@2:8"},
		"sys package":         {value("SYS.DBMS_RANDOM.VALUE"), "qualified_reference@2:8"},
		"files":               {value("UTL_FILE.FOPEN('a','b','r')"), "function_not_allowed@2:8"},
		"quoted builtin":      {value(`"SLEEP"(1)`), "function_not_allowed@2:8"},
		"quoted safe builtin": {value(`"ABS"(1)`), "function_not_allowed@2:8"},
		"sequence":            {value("S.NEXTVAL"), "sequence_reference@2:8"},
		"argument count":      {value(`"fn_net"(1,2,3)`), "argument_count@2:8"},
		"recursion":           {value(`"fn_total"(1)`), "unknown_function@2:8"},
		"aggregate":           {value("SUM(ID)"), "aggregate_outside_query@2:8"},
		"unknown name":        {value("X"), "unknown_name@2:8"},
		"no return":           {head + "BEGIN NULL; END;", "missing_return@1:60"},
		"no else":             {head + "BEGIN IF ID = 1 THEN RETURN 1; END IF; END;", "missing_return@1:60"},
		"unreachable":         {head + "BEGIN RETURN 1; RETURN 2; END;", "unreachable_statement@1:76"},
		"hidden error":        {head + "BEGIN RETURN 1; EXCEPTION WHEN OTHERS THEN RETURN 0; END;", "hidden_error@1:98"},
		"shadow":              {head + "ID INT; BEGIN RETURN 1; END;", "shadowed_name@1:60"},
		"constant":            {head + "C CONSTANT INT := 1; BEGIN C := 2; RETURN 1; END;", "not_assignable@1:87"},
		"sqlcode":             {value("SQLCODE"), "outside_handler@2:8"},
		"exit":                {body("EXIT;"), "outside_loop@3:1 unreachable_statement@4:1"},
		"label":               {head + "BEGIN RETURN 1; END X;", "label_mismatch@1:80"},
		"goto label":          {body("<<A>> NULL;"), "unsupported_statement@3:1"},
	} {
		if got := check(in, c.sql); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := check(in, strings.Repeat("(", 10)); got == "" {
		t.Error("garbage accepted")
	}
	if got := check(in, value(strings.Repeat("(", 5000)+"1")); !strings.Contains(got, "nesting_limit") {
		t.Error("nesting", got)
	}
}

// No prefix of a correct file is correct, and no input may crash the parser.
func TestTruncatedInput(t *testing.T) {
	in := fixture(t)
	sql := head + `V INT; BEGIN SELECT SUM(o."amount") INTO V FROM "Orders" o WHERE o."id" IN (SELECT QTY FROM ITEMS); IF V > 1 THEN RETURN CASE WHEN ID = 1 THEN 'a''b' ELSE "fn_net"(1) END; END IF; RETURN V; END`
	if got := check(in, sql); got != "" {
		t.Fatal(got)
	}
	for i := range sql[:len(sql)-1] {
		if check(in, sql[:i]) == "" {
			t.Errorf("accepted the first %d bytes", i)
		}
	}
}

func FuzzDM8(f *testing.F) {
	in := fixture(f)
	f.Add(head + "BEGIN RETURN 1; END;")
	f.Add(head + "V INT; BEGIN SELECT 1 INTO V FROM DUAL; RETURN V; END;")
	f.Fuzz(func(t *testing.T, sql string) {
		if check(in, sql) != "" {
			return
		}
		// Whatever passes is one statement without a word that could start
		// another kind of statement.
		l := &lexer{s: sql}
		l.tokens()
		for i, tok := range l.out {
			if i > 0 && tok.is("CREATE", "DROP", "GRANT", "ALTER", "EXECUTE", "COMMIT", "INSERT", "UPDATE", "DELETE", "MERGE", "CALL") {
				t.Errorf("accepted %s in %q", tok.key, sql)
			}
		}
	})
}

func TestCuratedFunctionsExist(t *testing.T) {
	in := fixture(t)
	got := strings.Join(dm8Allowed(in.Functions), " ")
	for _, name := range strings.Fields("abs cast coalesce count dateadd datediff extract locate sum sysdate trim") {
		if !strings.Contains(" "+got+" ", " "+name+" ") {
			t.Errorf("%s is not exported", name)
		}
	}
	for _, name := range strings.Fields("sleep checkpoint user sf_set_system_para_value sp_execute_immediate rand newid") {
		if dm8Safe[name] {
			t.Errorf("%s must not be callable", name)
		}
	}
	t.Log(len(strings.Fields(got)), "of", len(dm8Safe))
}

// With QUOTED_IDENTIFIER OFF the source writes strings in double quotes. An
// agent that copies one must not get it back in ordinary output.
func TestFindingsDoNotRepeatQuotedText(t *testing.T) {
	d, _ := For("dm8")
	in := fixture(t)
	in.SQL = []byte(head + `BEGIN RETURN LENGTH("NEVER_LOG"); END;`)
	got := d.Run(in)
	if len(got) != 1 || got[0].Line != 1 || strings.Contains(fmt.Sprint(got), "NEVER_LOG") {
		t.Fatal(got)
	}
}

func TestReadsClock(t *testing.T) {
	for sql, want := range map[string]bool{
		"RETURN SYSDATE;": true, "RETURN sysdate();": true, "RETURN GETDATE();": true, "A := ADD_DAYS(CURRENT_DATE, 1);": true,
		"RETURN 1; -- SYSDATE": false, "RETURN 'SYSDATE';": false, `RETURN T."SYSDATE";`: false, "RETURN T.SYSDATE;": false, "NOW := 1;": false, "RETURN 'open": true,
	} {
		if got := dialects["dm8"].ReadsClock([]byte(sql)); got != want {
			t.Errorf("%s: %v", sql, got)
		}
	}
	for name := range dm8Clocks {
		if !dm8Safe[name] {
			t.Error(name)
		}
	}
}

func TestDM8ClockFor(t *testing.T) {
	in := fixture(t)
	d, _ := For("dm8")
	for _, tc := range []struct {
		body            string
		onNull, onValue bool
	}{
		{"RETURN YEAR(SYSDATE);", true, true},
		{"IF ID IS NULL THEN RETURN YEAR(SYSDATE); END IF; RETURN 2;", true, false},
		{"IF (ID IS NOT NULL) THEN RETURN YEAR(SYSDATE); ELSE RETURN 2; END IF;", false, true},
		{`IF "ID" IS NOT NULL THEN RETURN 2; ELSE RETURN YEAR(SYSDATE); END IF;`, true, false},
		{"IF ID IS NULL THEN IF ID > 1 THEN RETURN YEAR(SYSDATE); END IF; END IF; RETURN 2;", true, false},
		{"IF ID IS NULL THEN RETURN YEAR(SYSDATE); ELSE RETURN YEAR(CURRENT_DATE); END IF;", true, true},
		{"IF ID IS NULL THEN RETURN 2; END IF; RETURN YEAR(SYSDATE);", false, true},
		{"IF ID IS NOT NULL THEN RETURN 2; END IF; RETURN YEAR(SYSDATE);", true, false},
		{"IF ID IS NULL THEN RETURN 1; ELSIF ID = 7 THEN RETURN YEAR(SYSDATE); END IF; RETURN 2;", false, false},
		{"IF ID = 7 THEN RETURN YEAR(SYSDATE); ELSE RETURN 1; END IF;", true, false},
		{"IF ID <> 1 THEN RETURN YEAR(SYSDATE); END IF; RETURN 2;", true, false},
		{"IF ID = 1 THEN RETURN 2; END IF; RETURN YEAR(SYSDATE);", true, false},
		{"IF ID = 1 THEN NULL; END IF; RETURN YEAR(SYSDATE);", true, true},
		{"IF ID = 1 THEN RETURN 1; ELSIF YEAR(SYSDATE) > 1 THEN RETURN 2; END IF; RETURN 3;", true, false},
		{"IF ID > 0 THEN IF ID = 1 THEN RETURN 1; END IF; END IF; RETURN YEAR(SYSDATE);", true, true},
		{"IF ID IS NULL OR ID = 1 THEN RETURN YEAR(SYSDATE); END IF; RETURN 2;", true, true},
		{"IF ID IS NULL THEN RETURN YEAR(SYSDATE); END IF; RETURN YEAR(SYSDATE);", true, true},
		{"IF YEAR(SYSDATE) IS NULL THEN RETURN 1; END IF; RETURN 2;", true, true},
		{"ID := NULL; IF ID IS NULL THEN RETURN YEAR(SYSDATE); END IF; RETURN 2;", true, true},
	} {
		in.SQL = []byte(head + "BEGIN " + tc.body + " END;")
		if findings := d.Run(in); len(findings) != 0 || !d.ReadsClock(in.SQL) {
			t.Errorf("%s: expected a valid function with a clock, got %v", tc.body, findings)
			continue
		}
		reads := d.ClockFor(in)
		if reads([]any{nil}, []bool{false}) != tc.onNull || reads([]any{int64(1)}, []bool{false}) != tc.onValue ||
			!reads([]any{nil}, []bool{true}) || !reads(nil, nil) {
			t.Errorf("wrong clock paths: %s", tc.body)
		}
	}
	in.SQL = []byte("RETURN SYSDATE;")
	if !d.ClockFor(in)(nil, nil) {
		t.Error("a parse failure ruled out a clock")
	}
	in.SQL = []byte(head + "BEGIN IF ID = 7 THEN RETURN YEAR(SYSDATE); ELSE RETURN 1; END IF; END;")
	reads := d.ClockFor(in)
	if !reads([]any{int64(7)}, []bool{false}) || !reads([]any{"7"}, []bool{false}) {
		t.Error("a matching or unknown value ruled out a clock")
	}
}

func TestPrerequisiteDeterministicClause(t *testing.T) {
	in := fixture(t)
	in.SQL = []byte(strings.Replace(head, " AS ", " DETERMINISTIC AS ", 1) + "BEGIN RETURN ID; END;")
	in.Context.LintRules = DM8PrereqRules
	if _, ok := PrerequisiteDeclaration(in); ok {
		t.Fatal("unsubstantiated determinism")
	}
	in.Context.Source.Volatility.Deterministic = true
	for _, k := range []struct {
		clause string
		want   bool
	}{{"DETERMINISTIC", true}, {"determINistic", true}, {"/* DETERMINISTIC */", false}, {"", false}, {"DETERMINISTIC invalid", false}} {
		in.SQL = []byte(strings.Replace(head, " AS ", " "+k.clause+" AS ", 1) + "BEGIN RETURN ID; END; -- DETERMINISTIC")
		if d, ok := PrerequisiteDeclaration(in); (ok && d.Deterministic) != k.want {
			t.Fatal("wrong function header verdict", k.clause)
		}
	}
}

func TestPrerequisiteCalculate(t *testing.T) {
	in := fixture(t)
	in.Context.LintRules = DM8PrereqRules
	in.Context.Source.Volatility.Deterministic = true
	calc := strings.Replace(head, `"fn_total"`, `"fn_total" FOR CALCULATE `, 1)
	body := "BEGIN RETURN ID; END;"
	in.SQL = []byte(calc + body)
	d := DM8PrerequisiteDialect()
	if len(d.Run(in)) == 0 {
		t.Fatal("table dependency accepted")
	}
	in.Context.Relations = nil
	if check(in, calc+body) == "" {
		t.Fatal("legacy dialect changed")
	}
	for _, tc := range []struct {
		header string
		want   DM8Declaration
	}{
		{calc, DM8Declaration{ForCalculate: true}},
		{strings.Replace(calc, "FOR CALCULATE", "for /* approved */ calculate", 1), DM8Declaration{ForCalculate: true}},
		{strings.Replace(calc, " AS ", " DETERMINISTIC AS ", 1), DM8Declaration{ForCalculate: true, Deterministic: true}},
		{strings.Replace(calc, "FOR CALCULATE", "/* FOR CALCULATE */", 1), DM8Declaration{}},
	} {
		in.SQL = []byte(tc.header + body)
		got, ok := PrerequisiteDeclaration(in)
		if !ok || got != tc.want || len(d.Run(in)) != 0 {
			t.Fatal("incorrect modifiers", got, ok)
		}
	}
	for i, sql := range []string{
		strings.Replace(calc, "FOR CALCULATE", "FOR UPDATE", 1) + body,
		strings.Replace(head, " AS ", " FOR CALCULATE AS ", 1) + body,
		strings.Replace(calc, "CREATE", "CREATE OR REPLACE", 1) + body,
		calc + "V INT; BEGIN SELECT 1 INTO V FROM DUAL; RETURN V; END;",
		calc + "CURSOR C IS SELECT 1 FROM DUAL; BEGIN RETURN ID; END;",
		calc + "BEGIN IF ID = 6 THEN RETURN YEAR(SYSDATE); END IF; RETURN ID; END;",
		calc + "BEGIN UPDATE t SET i=1; RETURN ID; END;",
		calc + "BEGIN COMMIT; RETURN ID; END;",
		calc + "BEGIN EXECUTE IMMEDIATE 'no'; RETURN ID; END;",
	} {
		in.SQL = []byte(sql)
		if _, ok := PrerequisiteDeclaration(in); ok || len(d.Run(in)) == 0 {
			t.Fatal("accepted restricted calculation body", i)
		}
	}
	in.Context.Target.Parameters = nil
	for _, args := range []string{"", "()"} {
		in.SQL = []byte(strings.Replace(calc, "(ID INT)", args, 1) + "BEGIN RETURN 7; END;")
		if got, ok := PrerequisiteDeclaration(in); !ok || !got.ForCalculate {
			t.Fatal("missing empty signature support")
		}
	}
}
