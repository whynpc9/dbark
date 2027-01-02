package outline_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

var update = flag.Bool("update", false, "rewrite testdata/branches.json after a BranchIDVersion change")

// sample is a hand-written expectation. It is read off the SQL, not copied
// from output, and also serves as the reference for the candidate parsers.
type sample struct {
	File, Kind                         string
	Branches                           map[string]int
	Writes, Calls, Dynamic, Unresolved []string
}

func corpus(t testing.TB) []sample {
	t.Helper()
	data, err := os.ReadFile("testdata/corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var out []sample
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("testdata/*ql*/*.sql")
	if len(files) != len(out) {
		t.Fatalf("%d files, %d expectations", len(files), len(out))
	}
	return out
}

func source(t testing.TB, file string) outline.Source {
	t.Helper()
	data, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	d := sqlsyntax.SQLServer
	if strings.Contains(file, "postgresql") {
		d = sqlsyntax.PostgreSQL
	}
	return outline.Source{Dialect: d, SQL: strings.TrimSpace(string(data))}
}

func build(t testing.TB, d sqlsyntax.Dialect, sql string) *outline.Outline {
	t.Helper()
	o := outline.Build(outline.Source{Dialect: d, SQL: sql})
	check(t, o, sql)
	return o
}

// check holds for every input, however broken.
func check(t testing.TB, o *outline.Outline, sql string) {
	t.Helper()
	data, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	again, err := outline.Decode(data)
	if err != nil || !reflect.DeepEqual(o, again) {
		t.Fatalf("outline does not survive its own format: %v", err)
	}
	at := func(a outline.At) {
		if a.Start < 0 || a.End < a.Start || a.End > len(sql) || a.Line < 1 || a.Column < 1 {
			t.Fatalf("bad location %+v", a)
		}
	}
	for _, s := range o.Statements {
		at(s.At)
	}
	for _, b := range o.Branches {
		at(b.At)
	}
	for _, a := range o.Accesses {
		at(a.At)
		if (a.Kind == "unresolved") != (a.Reason != "") || a.Kind != "unresolved" && len(a.Name) == 0 {
			t.Fatalf("unmarked access %+v", a)
		}
	}
	for _, c := range o.Calls {
		at(c.At)
		if (c.Resolution == outline.Unresolved) != (c.Reason != "") || len(c.Name) == 0 {
			t.Fatalf("unmarked call %+v", c)
		}
	}
	for _, d := range o.Dynamic {
		at(d.At)
	}
	for _, p := range o.Problems {
		at(p.At)
	}
}

func writes(o *outline.Outline) []string {
	out := []string{}
	for _, a := range o.Accesses {
		if a.Mode == "write" {
			out = append(out, strings.TrimSpace(a.Op+" "+strings.Join(a.Name, ".")))
		}
	}
	return out
}

func TestCorpus(t *testing.T) {
	golden := map[string][]string{}
	for _, s := range corpus(t) {
		src := source(t, s.File)
		o := build(t, src.Dialect, src.SQL)
		t.Run(s.File, func(t *testing.T) {
			if o.Status != outline.Complete {
				t.Fatalf("problems: %+v", o.Problems)
			}
			if o.Object.Kind != s.Kind || len(o.Object.Name) == 0 {
				t.Errorf("object %+v", o.Object)
			}
			got := map[string]int{}
			for _, b := range o.Branches {
				got[b.Kind+"."+b.Role]++
				golden[s.File] = append(golden[s.File], b.ID)
			}
			if !maps.Equal(got, s.Branches) {
				t.Errorf("branches %v, want %v", got, s.Branches)
			}
			calls, unresolved, dynamic := []string{}, []string{}, []string{}
			for _, c := range o.Calls {
				switch c.Resolution {
				case outline.Unresolved:
					unresolved = append(unresolved, c.Reason)
				case outline.Qualified, outline.Unqualified:
					calls = append(calls, strings.Join(c.Name, "."))
				}
			}
			for _, d := range o.Dynamic {
				if d.Constant {
					d.Kind += " constant"
				}
				dynamic = append(dynamic, d.Kind)
			}
			for _, x := range []struct {
				what      string
				got, want []string
			}{{"writes", writes(o), s.Writes}, {"calls", calls, s.Calls}, {"dynamic", dynamic, s.Dynamic}, {"unresolved", unresolved, s.Unresolved}} {
				if !slices.Equal(x.got, x.want) {
					t.Errorf("%s %q, want %q", x.what, x.got, x.want)
				}
			}
			for _, st := range o.Statements {
				if st.Kind == "unknown" {
					t.Errorf("unknown statement at %d", st.At.Line)
				}
			}
		})
	}
	// Ids are referenced by test suites. A change here needs a new
	// BranchIDVersion, never just a new golden file.
	const file = "testdata/branches.json"
	want := struct {
		Version  int                 `json:"branch_id_version"`
		Branches map[string][]string `json:"branches"`
	}{}
	data, _ := os.ReadFile(file)
	_ = json.Unmarshal(data, &want)
	if *update {
		want.Version, want.Branches = outline.BranchIDVersion, golden
		data, _ = json.MarshalIndent(want, "", " ")
		if err := os.WriteFile(file, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want.Version != outline.BranchIDVersion || !reflect.DeepEqual(want.Branches, golden) {
		t.Error("branch ids changed")
	}
}

// reformat rebuilds the source from its tokens with new whitespace, comments
// and letter case. Literals and delimited identifiers keep their text.
func reformat(src outline.Source, r *rand.Rand) string {
	gaps := []string{" ", "\n", "\t ", "\r\n", " /* ELSE 'x' /* END */ */ ", " -- IF ' \" BEGIN\n"}
	var b strings.Builder
	prev := ""
	for i, t := range sqlsyntax.Tokens(src.Dialect, src.SQL, sqlsyntax.Modes{}) {
		text := src.SQL[t.Start:t.End]
		switch t.Kind {
		case sqlsyntax.TokenWord:
			if prev == "." && src.Dialect == sqlsyntax.SQLServer {
				break // XML methods such as value() are lower case only
			}
			switch r.IntN(3) {
			case 0:
				text = strings.ToUpper(text)
			case 1:
				text = strings.ToLower(text)
			}
		case sqlsyntax.TokenDollar:
			if prev == "AS" && len(t.Text) > 1 {
				tag := text[:(len(text)-len(t.Text))/2]
				text = tag + reformat(outline.Source{Dialect: src.Dialect, SQL: t.Text}, r) + tag
			}
		}
		if prev = strings.ToUpper(text); i > 0 {
			b.WriteString(gaps[r.IntN(len(gaps))])
		}
		b.WriteString(text)
	}
	return b.String()
}

// shape is the outline without anything that describes layout or spelling.
func shape(o *outline.Outline) *outline.Outline {
	c := *o
	c.SourceSHA256, c.Object = "", outline.Object{}
	c.Statements, c.Branches, c.Dynamic = slices.Clone(o.Statements), slices.Clone(o.Branches), slices.Clone(o.Dynamic)
	c.Accesses, c.Calls = slices.Clone(o.Accesses), slices.Clone(o.Calls)
	for i := range c.Statements {
		c.Statements[i].At, c.Statements[i].Label = outline.At{}, strings.ToLower(c.Statements[i].Label)
	}
	for i := range c.Branches {
		c.Branches[i].At = outline.At{}
	}
	lower := func(names []string) []string {
		return strings.Split(strings.ToLower(strings.Join(names, "\x00")), "\x00")
	}
	for i := range c.Accesses {
		c.Accesses[i].At, c.Accesses[i].Name = outline.At{}, lower(c.Accesses[i].Name)
	}
	for i := range c.Calls {
		c.Calls[i].At, c.Calls[i].Name = outline.At{}, lower(c.Calls[i].Name)
	}
	for i := range c.Dynamic {
		c.Dynamic[i].At, c.Dynamic[i].Name = outline.At{}, lower(c.Dynamic[i].Name)
	}
	return &c
}

func TestStableUnderReformatting(t *testing.T) {
	r := rand.New(rand.NewPCG(34, 1))
	for _, s := range corpus(t) {
		src := source(t, s.File)
		want := shape(build(t, src.Dialect, src.SQL))
		for range 40 {
			sql := reformat(src, r)
			if got := shape(build(t, src.Dialect, sql)); !reflect.DeepEqual(got, want) {
				t.Errorf("%s changed when reformatted as\n%s", s.File, sql)
				break
			}
		}
	}
}

func ids(o *outline.Outline) []string {
	out := []string{}
	for _, b := range o.Branches {
		out = append(out, b.ID)
	}
	return out
}

// Every edit lists the branches that keep their id, by index.
func TestBranchIdentity(t *testing.T) {
	const ms, pg = sqlsyntax.SQLServer, sqlsyntax.PostgreSQL
	head := map[sqlsyntax.Dialect]string{ms: "CREATE PROC p AS ", pg: "CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$ BEGIN "}
	tail := map[sqlsyntax.Dialect]string{pg: " END $$"}
	for _, tt := range []struct {
		name          string
		d             sqlsyntax.Dialect
		before, after string
		kept          map[int]int // index before to index after
	}{
		{"edited body", ms, "IF @a = 1 SELECT 1", "IF @a = 1 BEGIN SELECT 2; SELECT 3 END", map[int]int{0: 0, 1: 1}},
		{"edited predicate", ms, "IF @a = 1 SELECT 1 IF @b = 1 SELECT 1", "IF @a < 1 SELECT 1 IF @b = 1 SELECT 1", map[int]int{2: 2, 3: 3}},
		{"edited literal case", ms, "IF @a = 'x' SELECT 1", "IF @a = 'X' SELECT 1", nil},
		{"quoting style", ms, "IF [a] = 1 SELECT 1", `IF "a" = 1 SELECT 1`, map[int]int{0: 0, 1: 1}},
		{"added else", ms, "IF @a = 1 SELECT 1", "IF @a = 1 SELECT 1 ELSE SELECT 2", map[int]int{0: 0, 1: 1}},
		{"inserted sibling", ms, "IF @b = 1 SELECT 1", "IF @a = 1 SELECT 1 IF @b = 1 SELECT 1", map[int]int{0: 2, 1: 3}},
		{"reordered siblings", ms, "IF @a = 1 SELECT 1 IF @b = 1 SELECT 1", "IF @b = 1 SELECT 1 IF @a = 1 SELECT 1", map[int]int{0: 2, 1: 3, 2: 0, 3: 1}},
		{"moved into a branch", ms, "IF @a = 1 SELECT 1 IF @b = 1 SELECT 1", "IF @a = 1 BEGIN SELECT 1 IF @b = 1 SELECT 1 END", map[int]int{0: 0, 1: 1}},
		{"outer predicate edited", ms, "IF @a = 1 IF @b = 1 SELECT 1", "IF @a = 2 IF @b = 1 SELECT 1", nil},
		{"earlier arm edited", ms, "IF @a = 1 SELECT 1 ELSE IF @b = 1 SELECT 1 ELSE SELECT 2", "IF @a = 2 SELECT 1 ELSE IF @b = 1 SELECT 1 ELSE SELECT 2", nil},
		{"later arm edited", ms, "IF @a = 1 SELECT 1 ELSE IF @b = 1 SELECT 1", "IF @a = 1 SELECT 1 ELSE IF @b = 2 SELECT 1", map[int]int{0: 0}},
		{"swapped twins keep their text", ms, "IF @a = 1 SELECT 1 IF @a = 1 SELECT 2", "IF @a = 1 SELECT 2 IF @a = 1 SELECT 1", map[int]int{0: 2, 1: 3, 2: 0, 3: 1}},
		{"new twin is not adopted", ms, "IF @a = 1 SELECT 1", "IF @a = 1 SELECT 1 IF @a = 1 SELECT 1", nil},
		{"new different twin is not adopted", ms, "IF @a = 1 SELECT 1", "IF @a = 1 SELECT 2 IF @a = 1 SELECT 1", nil},
		{"removed twin is not adopted", ms, "IF @a = 1 SELECT 1 IF @a = 1 SELECT 1", "IF @a = 1 SELECT 1", nil},
		{"plain block", ms, "IF @a = 1 SELECT 1", "BEGIN IF @a = 1 SELECT 1 END", map[int]int{0: 0, 1: 1}},
		{"try around", ms, "IF @a = 1 SELECT 1", "BEGIN TRY IF @a = 1 SELECT 1 END TRY BEGIN CATCH THROW END CATCH", nil},
		{"elsif spelling", pg, "IF a THEN NULL; ELSIF b THEN NULL; END IF;", "IF a THEN NULL; ELSEIF b THEN NULL; END IF;", map[int]int{0: 0, 1: 1, 2: 2}},
		{"identifier folding", pg, "IF Abc = 1 THEN NULL; END IF;", "IF aBC = 1 THEN NULL; END IF;", map[int]int{0: 0, 1: 1}},
		{"delimited identifier", pg, `IF "abc" = 1 THEN NULL; END IF;`, `IF "Abc" = 1 THEN NULL; END IF;`, nil},
		{"into a bare loop", pg, "IF a THEN NULL; END IF;", "LOOP IF a THEN NULL; END IF; END LOOP;", nil},
		{"handler added in front", pg, "BEGIN NULL; EXCEPTION WHEN no_data_found THEN NULL; WHEN others THEN NULL; END;",
			"BEGIN NULL; EXCEPTION WHEN too_many_rows THEN NULL; WHEN no_data_found THEN NULL; WHEN others THEN NULL; END;", map[int]int{0: 0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := build(t, tt.d, head[tt.d]+tt.before+tail[tt.d])
			b := build(t, tt.d, head[tt.d]+tt.after+tail[tt.d])
			if a.Status != outline.Complete || b.Status != outline.Complete {
				t.Fatal(a.Problems, b.Problems)
			}
			kept := map[int]int{}
			for i, id := range ids(a) {
				if j := slices.Index(ids(b), id); j >= 0 {
					kept[i] = j
				}
			}
			if !maps.Equal(kept, tt.kept) {
				t.Errorf("kept %v, want %v\n%v\n%v", kept, tt.kept, ids(a), ids(b))
			}
		})
	}
}

// Unparsed text is located, and the rest of the object stays usable.
func TestPartial(t *testing.T) {
	for _, tt := range []struct {
		file, reason, at string
		branches         []string
		writes           []string
	}{
		{"missing_end.sqlserver.sql", "unclosed_block", "BEGIN\n    IF", []string{"if.then", "if.else"}, []string{"delete dbo.orders"}},
		{"unknown_statement.sqlserver.sql", "unrecognized_statement", "FROBNICATE", []string{"if.then", "if.else", "if.then", "if.else"}, []string{"update dbo.orders"}},
		{"open_string.sqlserver.sql", "unterminated_quote", "'never", []string{"if.then", "if.else"}, []string{"delete dbo.orders"}},
		{"lost_parenthesis.sqlserver.sql", "unbalanced_parenthesis", "((@a)", []string{"loop.body", "loop.zero"}, []string{}},
		{"clr.sqlserver.sql", "external_body", "EXTERNAL", nil, []string{}},
		{"missing_end_if.postgresql.sql", "unclosed_if", "IF i = 2", []string{"loop.body", "loop.zero", "if.then", "if.else"}, []string{"delete orders"}},
		{"unknown_statement.postgresql.sql", "unrecognized_statement", "frobnicate", []string{"if.then", "if.else", "if.then", "if.else"}, []string{}},
		{"missing_then.postgresql.sql", "expected_then", "a = 1 RETURN", []string{"if.then", "if.else"}, []string{"delete orders"}},
		{"python.postgresql.sql", "unsupported_language", "plpython3u", nil, []string{}},
	} {
		t.Run(tt.file, func(t *testing.T) {
			src := source(t, "broken/"+tt.file)
			o := build(t, src.Dialect, src.SQL)
			if o.Status != outline.Partial {
				t.Fatal("reported as complete")
			}
			found := slices.ContainsFunc(o.Problems, func(p outline.Problem) bool {
				return p.Reason == tt.reason && strings.HasPrefix(src.SQL[p.At.Start:], tt.at)
			})
			if !found {
				t.Errorf("no %s at %q: %+v", tt.reason, tt.at, o.Problems)
			}
			var got []string
			for _, b := range o.Branches {
				got = append(got, b.Kind+"."+b.Role)
			}
			if !slices.Equal(got, tt.branches) || !slices.Equal(writes(o), tt.writes) {
				t.Errorf("kept %q and %q", got, writes(o))
			}
		})
	}
	// Dynamic SQL and calls inside a region without a parse are still listed.
	src := source(t, "broken/unknown_statement.sqlserver.sql")
	if o := build(t, src.Dialect, src.SQL); len(o.Calls) != 1 || o.Calls[0].Name[1] != "fn_hidden" || len(o.Dynamic) != 1 {
		t.Errorf("lost calls %+v or dynamic points %+v", o.Calls, o.Dynamic)
	}
}

func TestLimits(t *testing.T) {
	for name, tt := range map[string]struct{ sql, reason string }{
		"statements":  {"CREATE PROC p AS " + strings.Repeat("IF 1=1 ", 5000) + "SELECT 1", "depth_limit"},
		"blocks":      {"CREATE PROC p AS " + strings.Repeat("BEGIN ", 5000), "depth_limit"},
		"parentheses": {"CREATE PROC p AS SELECT " + strings.Repeat("(", 5000) + "dbo.f(1)" + strings.Repeat(")", 5000), "depth_limit"},
		"cases":       {"CREATE PROC p AS SELECT " + strings.Repeat("CASE WHEN 1=1 THEN ", 5000) + "1" + strings.Repeat(" END", 5000), "depth_limit"},
		"bytes":       {"CREATE PROC p AS SELECT 1" + strings.Repeat(" ", sqlsyntax.MaxBytes), "byte_limit"},
		"joins":       {"CREATE PROC p AS SELECT 1 FROM " + strings.Repeat("(", 30000) + "t" + strings.Repeat(" CROSS JOIN u)", 30000), "depth_limit"},
		"open cases":  {"CREATE PROC p AS SELECT " + strings.Repeat("CASE ", 1<<17), "unclosed_case"},
		"stray":       {"CREATE PROC p AS SELECT 1 " + strings.Repeat(") ", 1<<18), "unbalanced_parenthesis"},
		"encoding":    {"CREATE PROC p AS SELECT '\xff'", "encoding"},
		"nul":         {"CREATE PROC p AS SELECT 1 /* \x00 */", "encoding"},
		"no header":   {"DELETE FROM t", "object_kind"},
		"empty":       {"", "object_kind"},
	} {
		t.Run(name, func(t *testing.T) {
			o := build(t, sqlsyntax.SQLServer, tt.sql)
			if o.Status != outline.Partial || !slices.ContainsFunc(o.Problems, func(p outline.Problem) bool { return p.Reason == tt.reason }) {
				t.Fatalf("want %s, got %+v", tt.reason, o.Problems)
			}
		})
	}
	joins := strings.Repeat("(", 20) + "t" + strings.Repeat(" CROSS JOIN u)", 20)
	if o := build(t, sqlsyntax.SQLServer, "CREATE PROC p AS SELECT 1 FROM "+joins); o.Status != outline.Complete || len(o.Accesses) != 21 {
		t.Fatal("ordinary nested joins", o.Status, len(o.Accesses))
	}
	// Long but flat definitions are fine.
	o := build(t, sqlsyntax.SQLServer, "CREATE PROC p AS "+strings.Repeat("IF @a = 1 SELECT 1 ELSE IF @a = 2 EXEC(@s)\n", 20000))
	if o.Status != outline.Complete || len(o.Branches) != 60000 || len(o.Dynamic) != 20000 {
		t.Fatal(o.Status, len(o.Branches), len(o.Dynamic))
	}
	if o := build(t, "mysql", "CREATE PROC p AS SELECT 1"); o.Status != outline.Partial || o.Problems[0].Reason != "dialect" {
		t.Fatal("unknown dialect")
	}
}

// Each access reads "mode op kind name" or "mode op unresolved reason".
func TestAccesses(t *testing.T) {
	for _, tt := range []struct {
		d    sqlsyntax.Dialect
		sql  string
		want []string
	}{
		{sqlsyntax.SQLServer, "UPDATE x SET a = 1 FROM dbo.t AS X", []string{"write update relation dbo.t", "read select relation dbo.t"}},
		{sqlsyntax.SQLServer, "UPDATE x SET a = 1 FROM (SELECT 1 a) x", []string{"write update unresolved derived_table"}},
		{sqlsyntax.SQLServer, "DELETE TOP (5) FROM dbo.t OUTPUT deleted.id INTO #d WHERE EXISTS (SELECT 1 FROM t2)", []string{"write delete relation dbo.t", "write output_into temp_table #d", "read select relation t2"}},
		{sqlsyntax.SQLServer, "DELETE OPENQUERY(s, 'select 1')", []string{"write delete unresolved remote_query"}},
		{sqlsyntax.SQLServer, "INSERT INTO a SELECT 1 FROM (DELETE FROM b OUTPUT deleted.x) AS d WHERE 1 = 1", []string{"write insert relation a", "write delete relation b"}},
		{sqlsyntax.SQLServer, "WITH t AS (SELECT 1 a FROM u UNION ALL SELECT a FROM t) SELECT * INTO db..n FROM t", []string{"read select relation u", "read select cte t", "write select_into relation db..n", "read select cte t"}},
		{sqlsyntax.SQLServer, "SELECT NEXT VALUE FOR dbo.seq, x.a FROM @v x JOIN (a CROSS JOIN b) ON 1 = 1, c", []string{"sequence next_value relation dbo.seq", "read select table_variable @v", "read select relation a", "read select relation b", "read select relation c"}},
		{sqlsyntax.SQLServer, "SELECT * FROM CONTAINSTABLE(docs, *, 'x') k JOIN h FOR SYSTEM_TIME AS OF @d AS q ON 1 = 1, i", []string{"read containstable relation docs", "read select relation h", "read select relation i"}},
		{sqlsyntax.SQLServer, "BULK INSERT dbo.t FROM 'f' WITH (TABLOCK)", []string{"write bulk_insert relation dbo.t"}},
		{sqlsyntax.SQLServer, "GET CONVERSATION GROUP @g FROM dbo.q;", []string{"read get_conversation_group relation dbo.q"}},
		{sqlsyntax.SQLServer, "WAITFOR (GET CONVERSATION GROUP @g FROM [db].[dbo].[Inbox]), TIMEOUT 10;", []string{"read get_conversation_group relation db.dbo.Inbox"}},
		{sqlsyntax.SQLServer, "SELECT get FROM dbo.t WHERE [get] = 3;", []string{"read select relation dbo.t"}},
		{sqlsyntax.PostgreSQL, "WITH t AS (SELECT * FROM t) SELECT * FROM t;", []string{"read select relation t", "read select cte t"}},
		{sqlsyntax.PostgreSQL, "WITH RECURSIVE t AS (SELECT 1 UNION SELECT * FROM t) SELECT * FROM T;", []string{"read select cte t", "read select cte t"}},
		{sqlsyntax.PostgreSQL, `SELECT substring(a FROM 2), trim(both FROM b) INTO v FROM "T" AS x(c), ONLY s.u;`, []string{"read select relation T", "read select relation s.u"}},
		{sqlsyntax.PostgreSQL, "DELETE FROM a USING b JOIN c USING (id) WHERE a.id = b.id;", []string{"write delete relation a", "read select relation b", "read select relation c"}},
		{sqlsyntax.PostgreSQL, `UPDATE ONLY (public.t) AS x SET a = (SELECT 1 FROM u) FROM v WHERE x.id = v.id; UPDATE ONLY ("T") SET a = 1; UPDATE ONLY public.t SET a = 1;`,
			[]string{"write update relation public.t", "read select relation u", "read select relation v", "write update relation T", "write update relation public.t"}},
		{sqlsyntax.PostgreSQL, "DELETE FROM ONLY (public.t) USING b WHERE t.id = b.id; WITH c AS (DELETE FROM ONLY (s.d) RETURNING id) SELECT id FROM c;",
			[]string{"write delete relation public.t", "read select relation b", "write delete relation s.d", "read select cte c"}},
		{sqlsyntax.PostgreSQL, "COPY t (a) FROM '/x'; COPY t TO '/x'; COPY (SELECT 1 FROM u) TO '/x';", []string{"write copy relation t", "read copy relation t", "read select relation u"}},
		{sqlsyntax.PostgreSQL, "n := count(*) FROM t WHERE a IS NOT DISTINCT FROM b;", []string{"read select relation t"}},
		{sqlsyntax.PostgreSQL, "DROP TABLE IF EXISTS a, s.b; CREATE TABLE c AS TABLE d;", []string{"ddl drop relation a", "ddl drop relation s.b", "ddl create relation c", "read select relation d"}},
		{sqlsyntax.PostgreSQL, "INSERT INTO a (x) TABLE b UNION ALL TABLE c; RETURN QUERY TABLE d;", []string{"write insert relation a", "read select relation b", "read select relation c", "read select relation d"}},
	} {
		sql := "CREATE PROC p AS " + tt.sql
		if tt.d == sqlsyntax.PostgreSQL {
			sql = "CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$ BEGIN " + tt.sql + " END $$"
		}
		o := build(t, tt.d, sql)
		var got []string
		for _, a := range o.Accesses {
			got = append(got, strings.Join([]string{a.Mode, a.Op, a.Kind, strings.Join(a.Name, ".") + a.Reason}, " "))
		}
		if o.Status != outline.Complete || !slices.Equal(got, tt.want) {
			t.Errorf("%s\n got %q %v\nwant %q", tt.sql, got, o.Problems, tt.want)
		}
	}
}

func TestStatementKinds(t *testing.T) {
	for _, tt := range []struct {
		d    sqlsyntax.Dialect
		sql  string
		want string
	}{
		{sqlsyntax.SQLServer, "SELECT a FROM t SELECT TOP (1) @a = a FROM t SELECT @a += 1 SELECT a INTO #t FROM t WITH c AS (SELECT 1 a) SELECT a FROM c",
			"select select_assign select_assign select_into select"},
		{sqlsyntax.SQLServer, "DECLARE @h uniqueidentifier; BEGIN DIALOG CONVERSATION @h FROM SERVICE a TO SERVICE 'b' WITH ENCRYPTION = OFF; SEND ON CONVERSATION @h (@b); WAITFOR (RECEIVE TOP (1) @b = message_body FROM dbo.q), TIMEOUT 10; END CONVERSATION @h; UPDATE STATISTICS dbo.t",
			"declare service_broker service_broker waitfor service_broker other"},
		{sqlsyntax.SQLServer, "SET @c = CURSOR FOR WITH x AS (SELECT 1 a) SELECT a FROM x FETCH NEXT FROM @c INTO @a UPDATE t SET a = 1 WHERE CURRENT OF @c SET @x.modify('delete /a') SET ROWCOUNT 0 COMMIT",
			"assign cursor update assign set_option transaction"},
		{sqlsyntax.SQLServer, "INSERT INTO t DEFAULT VALUES SELECT 1 INSERT t EXEC p INSERT t WITH (TABLOCK) (a) SELECT 1 EXCEPT SELECT 2 EXEC p WITH RESULT SETS ((a int)) ALTER TABLE t ALTER COLUMN a int DROP INDEX i ON t",
			"insert select insert insert exec ddl ddl"},
		{sqlsyntax.PostgreSQL, "PERFORM 1; CALL p(); SET LOCAL x = 1; NOTIFY a; (SELECT 1) UNION SELECT 2; WITH a AS (SELECT 1) UPDATE t SET b = 1; CREATE FUNCTION g() RETURNS int BEGIN ATOMIC SELECT 1; SELECT 2; END; RAISE;",
			"block perform call set_option other select update ddl raise"},
	} {
		sql := "CREATE PROC p AS " + tt.sql
		if tt.d == sqlsyntax.PostgreSQL {
			sql = "CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$ BEGIN " + tt.sql + " END $$"
		}
		o := build(t, tt.d, sql)
		var got []string
		for _, s := range o.Statements {
			got = append(got, s.Kind)
		}
		if o.Status != outline.Complete || strings.Join(got, " ") != tt.want {
			t.Errorf("got  %v %+v\nwant %s", got, o.Problems, tt.want)
		}
	}
}

// With QUOTED_IDENTIFIER OFF the same text has another meaning.
func TestQuotedIdentifierOff(t *testing.T) {
	src := outline.Source{Dialect: sqlsyntax.SQLServer, SQL: `CREATE PROC p AS EXEC ("DELETE FROM t")`, QuotedIdentifierOff: true}
	if o := outline.Build(src); o.Status != outline.Complete || len(o.Dynamic) != 1 || !o.Dynamic[0].Constant {
		t.Fatalf("%+v", o)
	}
}

// A body in plain quotes keeps its offsets, including those of doubled quotes.
func TestQuotedBody(t *testing.T) {
	const sql = "CREATE FUNCTION f() RETURNS int AS 'BEGIN\n  RAISE NOTICE ''é''; PERFORM s.g(); RETURN 1; END' LANGUAGE plpgsql"
	o := build(t, sqlsyntax.PostgreSQL, sql)
	if o.Status != outline.Complete || len(o.Calls) != 1 {
		t.Fatalf("%+v", o.Problems)
	}
	if at := o.Calls[0].At; sql[at.Start:at.End] != "s.g()" || at.Line != 2 || at.Column != 31 {
		t.Fatalf("%+v", at)
	}
	if o := build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f() RETURNS int AS E'BEGIN END' LANGUAGE plpgsql"); o.Status != outline.Partial {
		t.Fatal("guessed an escaped body")
	}
}

func TestDecodeRejects(t *testing.T) {
	o := build(t, sqlsyntax.SQLServer, "CREATE PROC p AS IF @a = 1 EXEC(@b)")
	good, _ := json.Marshal(o)
	id := o.Branches[0].ID
	for name, edit := range map[string][2]string{
		"format":         {`"format_version":1`, `"format_version":2`},
		"ids":            {`"branch_id_version":1`, `"branch_id_version":2`},
		"status":         {`"status":"complete"`, `"status":"outline_partial"`},
		"renamed branch": {`"id":"` + id + `"`, `"id":"if.then.0"`},
		"unknown field":  {`"dialect":`, `"extra":1,"dialect":`},
		"parent":         {`"parent":0`, `"parent":7`},
	} {
		data := strings.Replace(string(good), edit[0], edit[1], 1)
		if data == string(good) {
			t.Fatal("no edit for", name)
		}
		if _, err := outline.Decode([]byte(data)); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

// The outline may name objects, but must not repeat literals or predicates.
func TestNoLiterals(t *testing.T) {
	for _, s := range corpus(t) {
		src := source(t, s.File)
		data, _ := json.Marshal(build(t, src.Dialect, src.SQL))
		for _, secret := range []string{"not enough stock", "no customer", "positive", "9.99", "SELECT id", "dir", "amount >"} {
			if strings.Contains(src.SQL, secret) && strings.Contains(string(data), secret) {
				t.Errorf("%s leaks %q", s.File, secret)
			}
		}
	}
}

func FuzzBuild(f *testing.F) {
	files, _ := filepath.Glob("testdata/*/*.sql")
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(string(data))
	}
	f.Add("CREATE PROC p AS BEGIN TRY IF 1=1 EXEC(@a) ELSE END TRY BEGIN CATCH")
	f.Add("CREATE FUNCTION f() RETURNS int AS 'BEGIN IF a THEN PERFORM g(''x''); END IF; END' LANGUAGE plpgsql")
	f.Add("CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$ BEGIN ELSE AS; (SELECT 1); ELSE EXPLAIN (a) DELETE FROM t WITH; (b); END $$")
	f.Add("CREATE PROC p AS BEGIN ELSE INSERT INTO t OUTPUT a INTO b; (SELECT 1) OPTION; (c) END")
	f.Fuzz(func(t *testing.T, sql string) {
		if len(sql) > 8192 {
			t.Skip()
		}
		for _, src := range []outline.Source{{Dialect: sqlsyntax.SQLServer, SQL: sql}, {Dialect: sqlsyntax.PostgreSQL, SQL: sql},
			{Dialect: sqlsyntax.SQLServer, SQL: sql, QuotedIdentifierOff: true}} {
			o := outline.Build(src)
			check(t, o, sql)
			if !reflect.DeepEqual(o, outline.Build(src)) {
				t.Fatal("not deterministic")
			}
			if src.QuotedIdentifierOff || o.Status != outline.Complete {
				continue
			}
			// Nothing that looks like dynamic SQL may vanish from a complete outline.
			if n := executes(src); n > len(o.Dynamic)+len(o.Calls) {
				t.Fatalf("%d EXEC tokens, %d reported", n, len(o.Dynamic)+len(o.Calls))
			}
			spaced := reformat(src, rand.New(rand.NewPCG(1, uint64(len(sql)))))
			if again := outline.Build(outline.Source{Dialect: src.Dialect, SQL: spaced}); !slices.Equal(ids(o), ids(again)) {
				t.Fatalf("ids changed for %q", spaced)
			}
		}
	})
}

// executes counts T-SQL statements EXEC (...), which need no grammar to spot.
func executes(src outline.Source) (n int) {
	if src.Dialect != sqlsyntax.SQLServer {
		return 0
	}
	toks := sqlsyntax.Tokens(src.Dialect, src.SQL, sqlsyntax.Modes{})
	for i := 1; i+1 < len(toks); i++ {
		if (toks[i].Key == "EXEC" || toks[i].Key == "EXECUTE") && toks[i+1].Key == "(" && toks[i-1].Key == ";" {
			n++
		}
	}
	return n
}

func ExampleBuild() {
	o := outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE PROC dbo.p @a int AS IF @a > 0 DELETE FROM dbo.t"})
	for _, b := range o.Branches {
		fmt.Println(b.Kind, b.Role, b.Implicit)
	}
	fmt.Println(o.Status, o.Accesses[0].Op, o.Accesses[0].Name, o.Accesses[0].Branch == o.Branches[0].ID)
	// Output:
	// if then false
	// if else true
	// complete delete [dbo t] true
}

// The SQL text is not always the first argument. A value known only at run
// time must never be reported as constant.
func TestConstantText(t *testing.T) {
	pg := func(s string) string {
		return "CREATE FUNCTION f(q text) RETURNS void LANGUAGE plpgsql AS $$BEGIN " + s + " END$$"
	}
	for _, tt := range []struct {
		dialect  sqlsyntax.Dialect
		sql      string
		constant bool
	}{
		{sqlsyntax.PostgreSQL, pg("PERFORM dblink_exec('dbname=test', q);"), false},
		{sqlsyntax.PostgreSQL, pg("PERFORM dblink_exec('dbname=test', 'DELETE FROM t');"), true},
		{sqlsyntax.PostgreSQL, pg("PERFORM crosstab('SELECT 1', q);"), false},
		{sqlsyntax.PostgreSQL, pg("PERFORM query_to_xml(q, true, false, '');"), false},
		{sqlsyntax.PostgreSQL, pg("PERFORM query_to_xml('SELECT 1', true, false, '');"), true},
		{sqlsyntax.SQLServer, "CREATE PROC p @q nvarchar(9) AS EXEC msdb.dbo.sp_send_dbmail @recipients='a', @query=@q", false},
		{sqlsyntax.SQLServer, "CREATE PROC p @q nvarchar(9) AS EXEC sp_executesql @params=N'@a int', @stmt=@q", false},
		{sqlsyntax.SQLServer, "CREATE PROC p @q nvarchar(9) AS EXEC sp_executesql @q, N'@a int', 1", false},
		{sqlsyntax.SQLServer, "CREATE PROC p @x int AS EXEC sp_executesql N'SELECT @a', N'@a int', @x", true},
		{sqlsyntax.SQLServer, "CREATE PROC p @x int AS EXEC sp_executesql @stmt=N'SELECT @a', @params=N'@a int', @a=@x", true},
	} {
		o := build(t, tt.dialect, tt.sql)
		if len(o.Dynamic) != 1 || o.Dynamic[0].Constant != tt.constant {
			t.Errorf("%s: %+v", tt.sql, o.Dynamic)
		}
	}
}

// EXPLAIN ANALYZE runs the command it wraps.
func TestWrappedCommands(t *testing.T) {
	for sql, want := range map[string]string{
		"EXPLAIN ANALYZE INSERT INTO t VALUES (1);":                               "insert",
		"EXPLAIN (ANALYZE, BUFFERS) UPDATE t SET a = 1;":                          "update",
		"EXPLAIN ANALYZE VERBOSE DELETE FROM t;":                                  "delete",
		"EXPLAIN ANALYZE MERGE INTO t USING u ON a = b WHEN MATCHED THEN DELETE;": "merge",
		"EXPLAIN ANALYZE CREATE TABLE t AS SELECT 1;":                             "create",
		"EXPLAIN (ANALYZE) WITH d AS (DELETE FROM t RETURNING 1) SELECT 1;":       "delete",
		"PREPARE p (int) AS DELETE FROM t WHERE a = $1;":                          "delete",
		"RETURN QUERY EXPLAIN ANALYZE DELETE FROM t;":                             "delete",
		"FOR r IN EXPLAIN ANALYZE DELETE FROM t LOOP NULL; END LOOP;":             "delete",
	} {
		o := build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $$BEGIN "+sql+" END$$")
		if !slices.ContainsFunc(o.Accesses, func(a outline.Access) bool {
			return a.Mode != "read" && a.Op == want && slices.Equal(a.Name, []string{"t"})
		}) || len(o.Calls) != 0 {
			t.Errorf("%s: %s %+v %+v", sql, o.Status, o.Accesses, o.Calls)
		}
	}
	o := build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $$BEGIN PERFORM explain(1); END$$")
	if len(o.Calls) != 1 || len(o.Accesses) != 0 {
		t.Errorf("function named explain: %+v", o.Calls)
	}
}

func TestQuotedBodyOffsets(t *testing.T) {
	sql := "CREATE FUNCTION f() RETURNS text LANGUAGE plpgsql AS 'BEGIN RETURN ''it''''s''; END'"
	o := build(t, sqlsyntax.PostgreSQL, sql)
	for _, s := range o.Statements {
		if s.Kind == "return" {
			if got := sql[s.At.Start:s.At.End]; got != "RETURN ''it''''s''" {
				t.Fatal(got)
			}
			return
		}
	}
	t.Fatal("no return statement")
}

func TestWithMainQuery(t *testing.T) {
	for _, sql := range []string{
		"WITH x AS (SELECT * FROM t) TABLE x;",
		"WITH x AS (SELECT * FROM t) (SELECT * FROM x);",
		"WITH RECURSIVE x(a) AS (SELECT * FROM t UNION ALL SELECT a + 1 FROM x) SEARCH DEPTH FIRST BY a SET o (SELECT * FROM x);",
		"WITH x(a) AS MATERIALIZED (SELECT * FROM t), y AS (TABLE x) ((SELECT * FROM y));",
	} {
		o := build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f() RETURNS SETOF t LANGUAGE sql AS $$ "+sql+" $$")
		if o.Status != outline.Complete || len(o.Statements) != 1 || o.Statements[0].Kind != "select" ||
			!slices.ContainsFunc(o.Accesses, func(a outline.Access) bool { return a.Kind == "relation" && slices.Equal(a.Name, []string{"t"}) }) {
			t.Errorf("%s: %+v %+v", sql, o.Statements, o.Problems)
		}
	}
	o := build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f() RETURNS void LANGUAGE sql AS $$ WITH x AS (SELECT 1) $$")
	if o.Status != outline.Partial {
		t.Error("WITH without a main query accepted")
	}
}

func TestCopy(t *testing.T) {
	body := func(s string) *outline.Outline {
		return build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $$BEGIN "+s+" END$$")
	}
	o := body("COPY t (x) FROM '/x' WHERE CASE WHEN x > 0 THEN check_x(x) ELSE false END;")
	if o.Status != outline.Complete || len(o.Accesses) != 1 || len(o.Branches) != 2 || len(o.Calls) != 1 || len(o.Dynamic) != 0 {
		t.Errorf("filter: %+v", o)
	}
	for _, s := range []string{"COPY t FROM PROGRAM 'curl x';", "COPY (SELECT 1) TO PROGRAM 'sh';"} {
		if o := body(s); len(o.Dynamic) != 1 || o.Dynamic[0].Kind != "copy_program" {
			t.Errorf("%s: %+v", s, o.Dynamic)
		}
	}
}

func TestDefaultsWithArrays(t *testing.T) {
	o := build(t, sqlsyntax.PostgreSQL, `CREATE FUNCTION f(xs integer[] DEFAULT ARRAY[1, s.next_id()], y integer DEFAULT s.other())
		RETURNS integer LANGUAGE plpgsql AS $$ BEGIN RETURN 1; END $$`)
	if o.Status != outline.Complete || len(o.Calls) != 2 {
		t.Fatalf("%+v", o.Calls)
	}
}

func TestCTEVisibility(t *testing.T) {
	kinds := func(d sqlsyntax.Dialect, sql, name string) (out []string) {
		if d == sqlsyntax.PostgreSQL {
			sql = "CREATE FUNCTION f() RETURNS SETOF t LANGUAGE sql AS $$ " + sql + " $$"
		} else {
			sql = "CREATE PROC p AS " + sql
		}
		o := build(t, d, sql)
		if o.Status != outline.Complete {
			t.Errorf("%s: %+v", sql, o.Problems)
		}
		for _, a := range o.Accesses {
			if slices.Equal(a.Name, []string{name}) {
				out = append(out, a.Kind)
			}
		}
		return out
	}
	for _, tt := range []struct {
		dialect   sqlsyntax.Dialect
		sql, name string
		want      []string
	}{
		{sqlsyntax.PostgreSQL, "WITH RECURSIVE a AS (SELECT * FROM b), b AS (SELECT * FROM public.t) SELECT * FROM a", "b", []string{"cte"}},
		{sqlsyntax.PostgreSQL, "WITH a AS (SELECT * FROM b), b AS (SELECT * FROM t) SELECT * FROM b", "b", []string{"relation", "cte"}},
		{sqlsyntax.PostgreSQL, "WITH a AS (SELECT * FROM a) SELECT * FROM a", "a", []string{"relation", "cte"}},
		{sqlsyntax.PostgreSQL, "WITH RECURSIVE a(x, y) AS (SELECT * FROM a) SEARCH DEPTH FIRST BY x, y SET o, b AS (TABLE a) SELECT * FROM b", "a", []string{"cte", "cte"}},
		{sqlsyntax.SQLServer, "WITH a AS (SELECT * FROM a), b AS (SELECT * FROM a) SELECT * FROM b", "a", []string{"cte", "cte"}},
		{sqlsyntax.SQLServer, "WITH a AS (SELECT * FROM b), b AS (SELECT 1 x) SELECT * FROM a", "b", []string{"relation"}},
	} {
		if got := kinds(tt.dialect, tt.sql, tt.name); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v", tt.sql, got)
		}
	}
}

func TestNothingIsSkipped(t *testing.T) {
	pg := func(s string) *outline.Outline {
		return build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $$DECLARE n numeric(10, 2) := 1; c CURSOR (k numeric(3, 1)) FOR SELECT 1; BEGIN "+s+" END$$")
	}
	o := pg("FETCH ABSOLUTE CASE WHEN 1=1 THEN s.count_rows() ELSE 1 END FROM c INTO r;")
	if o.Status != outline.Complete || len(o.Branches) != 2 || len(o.Calls) != 1 || len(o.Accesses) != 0 {
		t.Errorf("fetch: %+v", o)
	}
	o = pg("MOVE RELATIVE (s.n()) IN c;")
	if o.Status != outline.Complete || len(o.Calls) != 1 || len(o.Accesses) != 0 {
		t.Errorf("move: %+v", o)
	}
	o = pg("PERFORM 1 FROM t JOIN u ON t.a = ARRAY[u.x, u.y], v;")
	if o.Status != outline.Complete || len(o.Accesses) != 3 {
		t.Errorf("array: %+v", o.Accesses)
	}
	o = build(t, sqlsyntax.SQLServer, "CREATE PROC p @h uniqueidentifier AS SEND ON CONVERSATION @h MESSAGE TYPE [//m] (CASE WHEN dbo.f() = 1 THEN 1 END)")
	if o.Status != outline.Complete || len(o.Branches) != 2 || len(o.Calls) != 1 {
		t.Errorf("send: %+v", o)
	}
	// Forms that this package does not walk are reported, not hidden.
	o = pg("GET DIAGNOSTICS a[s.slot()] = ROW_COUNT;")
	if o.Status != outline.Partial || o.Problems[0].Reason != "not_analyzed" {
		t.Errorf("net: %+v", o)
	}
}

// Recovery from broken text must neither loop nor leave its range.
func TestRecoveryAdvances(t *testing.T) {
	for _, body := range []string{
		"BEGIN ELSE AS; (SELECT 1); END", "BEGIN ELSE WITH; (SELECT 1); END", "BEGIN PERFORM 1 FROM t AS; (SELECT 1); END",
		"BEGIN ELSE x::; (SELECT 1); END", "BEGIN ELSE INSERT INTO t; (SELECT 1); END", "BEGIN ELSE EXPLAIN; (SELECT 1); END",
	} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			outline.Build(outline.Source{Dialect: sqlsyntax.PostgreSQL, SQL: "CREATE FUNCTION f() RETURNS int LANGUAGE plpgsql AS $$ " + body + " $$;"})
			outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE PROC p AS " + body})
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("no progress on ", body)
		}
	}
}

func TestTemporalPeriods(t *testing.T) {
	for _, period := range []string{"AS OF @s", "FROM @s TO @e", "BETWEEN @s AND @e", "CONTAINED IN (@s, @e)", "ALL"} {
		o := build(t, sqlsyntax.SQLServer, "CREATE PROC p @s datetime2, @e datetime2 AS SELECT 1 FROM dbo.t FOR SYSTEM_TIME "+period+" AS h JOIN dbo.u ON u.a = h.a, dbo.v")
		var names []string
		for _, a := range o.Accesses {
			names = append(names, strings.Join(a.Name, "."))
		}
		if o.Status != outline.Complete || !slices.Equal(names, []string{"dbo.t", "dbo.u", "dbo.v"}) || len(o.Calls) != 0 {
			t.Errorf("%s: %s %v %+v %+v", period, o.Status, names, o.Calls, o.Problems)
		}
	}
}

func TestIncompleteConversationGroup(t *testing.T) {
	for _, sql := range []string{
		"GET CONVERSATION GROUP @g FROM",
		"WAITFOR (GET CONVERSATION GROUP @g FROM), TIMEOUT 1",
		"GET CONVERSATION GROUP @g FROM @q",
		"GET CONVERSATION GROUP @g FROM dbo.",
	} {
		if o := build(t, sqlsyntax.SQLServer, "CREATE PROC p AS "+sql); o.Status != outline.Partial {
			t.Errorf("%s: expected a partial outline, got %+v", sql, o.Accesses)
		}
	}
}

func TestUncommonWrites(t *testing.T) {
	for _, tt := range []struct {
		dialect sqlsyntax.Dialect
		sql     string
		want    []string
	}{
		{sqlsyntax.SQLServer, "RECEIVE TOP (dbo.n()) CAST(message_body AS xml) FROM dbo.q INTO @m WHERE conversation_handle = @h;", []string{"receive dbo.q", "receive_into @m"}},
		{sqlsyntax.SQLServer, "WAITFOR (RECEIVE * FROM dbo.q), TIMEOUT 100;", []string{"receive dbo.q"}},
		{sqlsyntax.SQLServer, "UPDATETEXT BULK dbo.t.c @p 0 NULL 'x';", []string{"updatetext dbo.t"}},
		{sqlsyntax.SQLServer, "WRITETEXT t.c @p 'x';", []string{"writetext t"}},
		{sqlsyntax.SQLServer, "ALTER TABLE dbo.a SWITCH PARTITION 1 TO dbo.b PARTITION 2;", []string{"alter dbo.a", "switch dbo.b"}},
		{sqlsyntax.PostgreSQL, "REFRESH MATERIALIZED VIEW CONCURRENTLY s.m;", []string{"refresh s.m"}},
	} {
		sql := "CREATE PROC p @h uniqueidentifier AS DECLARE @m TABLE (a int); " + tt.sql
		if tt.dialect == sqlsyntax.PostgreSQL {
			sql = "CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $$BEGIN " + tt.sql + " END$$"
		}
		o := build(t, tt.dialect, sql)
		var got []string
		for _, a := range o.Accesses {
			if a.Mode != "read" {
				got = append(got, a.Op+" "+strings.Join(a.Name, "."))
			}
		}
		if o.Status != outline.Complete || !slices.Equal(got, tt.want) {
			t.Errorf("%s: %s %v %+v", tt.sql, o.Status, got, o.Problems)
		}
	}
	o := build(t, sqlsyntax.SQLServer, "CREATE PROC p AS READTEXT dbo.t.c @p 0 10 HOLDLOCK")
	if len(o.Accesses) != 1 || o.Accesses[0].Mode != "read" || !slices.Equal(o.Accesses[0].Name, []string{"dbo", "t"}) {
		t.Errorf("readtext: %+v", o.Accesses)
	}
	o = build(t, sqlsyntax.SQLServer, "CREATE PROC p AS SELECT receive FROM t WHERE (receive = 1)")
	if o.Status != outline.Complete || len(o.Accesses) != 1 || o.Accesses[0].Mode != "read" {
		t.Errorf("column named receive: %+v", o.Accesses)
	}
}

func TestQuotedNamesAreNotSyntax(t *testing.T) {
	pg := func(s string) *outline.Outline {
		return build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $$BEGIN "+s+" END$$")
	}
	for sql, calls := range map[string]int{
		`PERFORM "cast"(s.g());`: 2, `PERFORM "treat"(1);`: 1, "PERFORM CAST(s.g() AS int);": 1, "PERFORM TREAT(1 AS int);": 0,
	} {
		if o := pg(sql); o.Status != outline.Complete || len(o.Calls) != calls {
			t.Errorf("%s: %+v", sql, o.Calls)
		}
	}
	if o := pg(`PERFORM "dblink"('c', q);`); len(o.Dynamic) != 1 {
		t.Errorf("quoted dynamic function: %+v", o.Dynamic)
	}
}

func TestLiteralPrefixChangesBranch(t *testing.T) {
	id := func(quote, literal string) string {
		body := "BEGIN IF x = " + literal + " THEN NULL; END IF; END"
		if quote == "'" {
			body = strings.ReplaceAll(body, "'", "''")
		}
		o := build(t, sqlsyntax.PostgreSQL, "CREATE FUNCTION f(x text) RETURNS void LANGUAGE plpgsql AS "+quote+body+quote)
		if o.Status != outline.Complete || len(o.Branches) != 2 {
			t.Fatalf("%s: %+v", literal, o)
		}
		return o.Branches[0].ID
	}
	seen := map[string]string{}
	for _, literal := range []string{"'10'", "B'10'", "X'10'", "E'10'", "U&'10'"} {
		got := id("$$", literal)
		if other, ok := seen[got]; ok {
			t.Errorf("%s and %s share a branch id", literal, other)
		}
		seen[got] = literal
		if id("$$", strings.ToLower(literal)) != got || id("'", literal) != got {
			t.Errorf("%s: prefix case or body quoting changed the id", literal)
		}
	}
}
