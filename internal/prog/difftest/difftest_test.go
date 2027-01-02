package difftest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

const source = `CREATE FUNCTION dbo.fn(@a int, @b varchar(10) = 'x') RETURNS decimal(9,2) AS
BEGIN
  IF @a IS NULL RETURN NULL
  IF @a = 7 SET @a = DATEPART(year, GETDATE())
  RETURN (SELECT SUM(amount) FROM dbo.T WHERE id = @a)
END`

func column(name, kind string, bytes, precision, scale int) catalog.Column {
	return catalog.Column{Name: name, Ordinal: 1, Type: kind, MaxBytes: bytes, Precision: precision, Scale: scale}
}

func contract() *Contract {
	o := outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: source})
	return &Contract{StableID: "id", Schema: "dbo", Name: "fn", Target: "fn", Outline: o,
		Parameters: []Field{{Source: "a", Column: column("a", "int", 4, 10, 0)}, {Source: "b", Column: column("b", "varchar", 10, 0, 0), HasDefault: true}},
		Returns:    Field{Column: column("r", "decimal", 5, 9, 2)},
		Tables: []Table{{StableID: "t", Schema: "dbo", Name: "T", Target: "T", Columns: []Field{
			{Source: "id", Column: column("id", "int", 4, 10, 0)}, {Source: "amount", Column: func() catalog.Column { c := column("amount", "decimal", 5, 9, 2); c.Nullable = true; return c }()},
			{Source: "twice", Computed: true, Column: column("twice", "int", 4, 10, 0)}}}}}
}

// branches returns the ids in source order: null, not null, seven, not seven.
func branches(t *testing.T, c *Contract) []string {
	t.Helper()
	var ids []string
	for _, b := range c.Outline.Branches {
		ids = append(ids, b.ID)
	}
	if len(ids) != 4 || c.Outline.Status != outline.Complete {
		t.Fatal(c.Outline.Status, ids)
	}
	return ids
}

func suite(c *Contract, body string) Suite {
	return c.Parse(map[string][]byte{"tests/a.yaml": []byte("format_version: 1\nobject: dbo.fn\ncases:\n" + body)}, nil, "h")
}

func codes(s Suite) string {
	var out []string
	for _, f := range s.Findings {
		out = append(out, f.Code)
	}
	return strings.Join(out, " ")
}

func TestCaseFormatIsLocked(t *testing.T) {
	c := contract()
	good := "- name: a\n  call: {arguments: {a: 1, b: 'y'}}\n  observe: {return: true}\n"
	for name, v := range map[string]struct{ body, want string }{
		"good":                {good, ""},
		"unknown field":       {good + "  expect: 5\n", "unknown_field"},
		"unknown in call":     {strings.Replace(good, "{arguments", "{mode: x, arguments", 1), "unknown_field"},
		"repeated field":      {good + "  observe: {return: true}\n", "duplicate_field"},
		"later observation":   {strings.Replace(good, "return: true", "result_sets: true", 1), "observation_not_supported"},
		"nothing observed":    {strings.Replace(good, "return: true", "", 1), "missing_observe"},
		"observation value":   {strings.Replace(good, "return: true", "return: 5", 1), "invalid_observation"},
		"no observe":          {"- name: a\n  call: {arguments: {a: 1, b: 'y'}}\n", "missing_observe"},
		"no call":             {"- name: a\n  observe: {return: true}\n", "missing_call"},
		"bad name":            {strings.Replace(good, "name: a", "name: 'A b'", 1), "invalid_case_name"},
		"repeated name":       {good + good, "duplicate_case_name"},
		"alias":               {"- &x\n  name: a\n  call: {arguments: {a: 1}}\n  observe: {return: true}\n", "yaml_feature_not_allowed"},
		"tag":                 {strings.Replace(good, "a: 1", "a: !!int '1'", 1), "yaml_feature_not_allowed"},
		"default omitted":     {strings.Replace(good, ", b: 'y'", "", 1), ""},
		"argument omitted":    {strings.Replace(good, "a: 1, ", "", 1), "missing_argument"},
		"unknown argument":    {strings.Replace(good, "a: 1", "a: 1, z: 2", 1), "unknown_parameter"},
		"with and without @":  {strings.Replace(good, "a: 1", "a: 1, '@a': 1", 1), "duplicate_field"},
		"implicit null":       {strings.Replace(good, "a: 1", "a: ", 1), "null_must_be_explicit"},
		"quoted integer":      {strings.Replace(good, "a: 1", "a: '1'", 1), "literal_type"},
		"float for integer":   {strings.Replace(good, "a: 1", "a: 1.0", 1), "literal_type"},
		"octal":               {strings.Replace(good, "a: 1", "a: 010", 1), "literal_type"},
		"integer range":       {strings.Replace(good, "a: 1", "a: 2147483648", 1), "literal_out_of_range"},
		"text too long":       {strings.Replace(good, "'y'", "'12345678901'", 1), "literal_out_of_range"},
		"unquoted number":     {strings.Replace(good, "'y'", "5", 1), "literal_type"},
		"unknown branch":      {good + "  covers: [nope]\n", "unknown_branch"},
		"masked error":        {good + "  nondeterministic: {error: because}\n", "not_maskable"},
		"mask without reason": {good + "  nondeterministic: {return: }\n", "missing_reason"},
		"mask, blank reason":  {good + "  nondeterministic: {return: ' '}\n", "missing_reason"},
		"unknown table":       {good + "  fixture: {dbo.X: []}\n", "unknown_table"},
		"empty table":         {good + "  fixture: {dbo.T: []}\n", ""},
		"row":                 {good + "  fixture: {dbo.T: [{id: 1, amount: 2.50}]}\n", ""},
		"decimal digits":      {good + "  fixture: {dbo.T: [{id: 1, amount: 2.505}]}\n", "literal_out_of_range"},
		"missing column":      {good + "  fixture: {dbo.T: [{amount: 2.50}]}\n", "missing_column"},
		"null column":         {good + "  fixture: {dbo.T: [{id: null}]}\n", "column_not_nullable"},
		"computed column":     {good + "  fixture: {dbo.T: [{id: 1, twice: 2}]}\n", "computed_column"},
		"unknown column":      {good + "  fixture: {dbo.T: [{id: 1, x: 2}]}\n", "unknown_column"},
		"table twice":         {good + "  fixture: {dbo.T: [], '[dbo].[T]': []}\n", "duplicate_field"},
	} {
		if got := codes(suite(c, v.body)); got != v.want {
			t.Errorf("%s: %q, want %q", name, got, v.want)
		}
	}
	for text, want := range map[string]string{"": "invalid_yaml", "x: [": "invalid_yaml", "format_version: 2\nobject: dbo.fn\ncases: []\n": "unsupported_format_version",
		"format_version: 1\nobject: dbo.g\ncases: []\n": "wrong_object", "format_version: 1\nobject: dbo.fn\ncases: []\n": "missing_cases",
		"format_version: 1\nobject: dbo.fn\ncases: []\nmore: 1\n": "unknown_field", "a: 1\n---\na: 1\n": "one_document_expected"} {
		if got := codes(c.Parse(map[string][]byte{"a": []byte(text)}, nil, "h")); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
	if got := codes(c.Parse(nil, nil, "")); got != "missing_tests" {
		t.Error(got)
	}
	if got := codes(c.Parse(nil, []string{"tests/a.yml"}, "")); got != "unexpected_file" {
		t.Error(got)
	}
	// Findings carry positions and names, never the values.
	for _, f := range suite(c, strings.Replace(good, "a: 1", "a: 'SECRET VALUE'", 1)).Findings {
		if f.Line != 5 || f.Name != "a" || strings.Contains(f.Hint+f.Name, "SECRET") {
			t.Error(f)
		}
	}
	a, b := suite(c, good), suite(c, "# note\n"+strings.Replace(good, "'y'", `"y"`, 1)+"  # note\n")
	if a.Cases[0].Hash != b.Cases[0].Hash || a.Cases[0].Hash == suite(c, strings.Replace(good, "'y'", "'z'", 1)).Cases[0].Hash {
		t.Error("the case hash must follow the meaning only")
	}
}

func TestLiterals(t *testing.T) {
	zone := time.FixedZone("", 5*3600+45*60)
	for _, v := range []struct {
		column catalog.Column
		text   string
		want   any
	}{
		{column("c", "tinyint", 1, 3, 0), "255", int64(255)},
		{column("c", "tinyint", 1, 3, 0), "-1", nil},
		{column("c", "bigint", 8, 19, 0), "9223372036854775807", int64(9223372036854775807)},
		{column("c", "bigint", 8, 19, 0), "9223372036854775808", nil},
		{column("c", "bit", 1, 1, 0), "true", true},
		{column("c", "bit", 1, 1, 0), "1", nil},
		{column("c", "money", 8, 19, 4), "-922337203685477.5808", "-922337203685477.5808"},
		{column("c", "money", 8, 19, 4), "922337203685477.5808", nil},
		{column("c", "decimal", 17, 38, 10), "1234567890123456789012345678.0123456789", "1234567890123456789012345678.0123456789"},
		{column("c", "decimal", 17, 38, 10), "1e3", nil},
		{column("c", "float", 8, 53, 0), "1e-3", 0.001},
		{column("c", "float", 8, 53, 0), ".inf", nil},
		{column("c", "real", 4, 24, 0), "0.1", float64(float32(0.1))},
		{column("c", "nchar", 6, 0, 0), "'中'", "中  "},
		{column("c", "nvarchar", 20, 0, 0), "''", ""},
		{column("c", "nvarchar", 20, 0, 0), "'🧪'", "🧪"},
		{column("c", "binary", 3, 0, 0), "'0xFF'", []byte{255, 0, 0}},
		{column("c", "varbinary", 3, 0, 0), "'0x'", []byte{}},
		{column("c", "varbinary", 3, 0, 0), "'FF'", nil},
		{column("c", "varbinary", 3, 0, 0), "0xFF", nil},
		{column("c", "uniqueidentifier", 16, 0, 0), "'00112233-4455-6677-8899-AABBCCDDEEFF'", []byte{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}},
		{column("c", "date", 3, 10, 0), "2024-02-29", time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)},
		{column("c", "date", 3, 10, 0), "2023-02-29", nil},
		{column("c", "datetime2", 8, 27, 7), "2024-02-29T01:02:03.1234567", time.Date(2024, 2, 29, 1, 2, 3, 123456700, time.UTC)},
		{column("c", "datetime2", 8, 27, 3), "2024-02-29T01:02:03.1234", nil},
		{column("c", "datetime2", 8, 27, 3), "2024-02-29 01:02:03", nil},
		{column("c", "datetimeoffset", 10, 34, 7), "2024-02-29T01:02:03+05:45", time.Date(2024, 2, 29, 1, 2, 3, 0, zone)},
		{column("c", "datetimeoffset", 10, 34, 7), "2024-02-29T01:02:03Z", nil},
		{column("c", "time", 5, 16, 7), "'23:59:59.9999999'", time.Date(0, 1, 1, 23, 59, 59, 999999900, time.UTC)},
	} {
		c := contract()
		c.Parameters = []Field{{Source: "c", Column: v.column}}
		s := suite(c, "- name: a\n  call: {arguments: {c: "+v.text+"}}\n  observe: {return: true}\n")
		if v.want == nil {
			if len(s.Findings) == 0 {
				t.Errorf("%s %s accepted", v.column.Type, v.text)
			}
			continue
		}
		if len(s.Findings) != 0 || !c.Parameters[0].same(s.Cases[0].Arguments[0], v.want) {
			t.Errorf("%s %s: %v", v.column.Type, v.text, codes(s))
		}
	}
}

// fake answers like a server that stores the fixture exactly.
type fake struct {
	t     *testing.T
	calls int
	ways  int
	call  func(n int) Result
	set   func(*Outcome)
	err   error
}

func (f *fake) Begin(context.Context) error { return nil }
func (f *fake) End(context.Context) error   { return f.err }
func (f *fake) Run(_ context.Context, c Call) (Outcome, error) {
	o := Outcome{Arguments: slices.Clone(c.Arguments), Rows: slices.Clone(c.Rows)}
	for range f.ways {
		f.calls++
		o.Results = append(o.Results, f.call(f.calls))
	}
	if f.set != nil {
		f.set(&o)
	}
	return o, nil
}

func returns(v any) func(int) Result { return func(int) Result { return Result{Value: v} } }
func fails(category, message string) func(int) Result {
	return func(int) Result { return Result{Failure: &Failure{category, "1", message}} }
}

func TestVerdicts(t *testing.T) {
	c := contract()
	id := branches(t, c)
	plain := "- name: a\n  call: {arguments: {a: 1}}\n  observe: {return: true, error: true}\n  covers: [" + id[1] + "]\n"
	clock := strings.Replace(plain, id[1], id[1]+", "+id[2], 1)
	masked := clock + "  nondeterministic: {return: reads the clock}\n"
	message := strings.Replace(plain, "error: true", "error: {message: no stock}", 1)
	counter := func(n int) Result { return Result{Value: []string{"1", "2"}[n%2]} }
	for name, v := range map[string]struct {
		body           string
		source, target fake
		want           string
	}{
		"equal":                {plain, fake{call: returns("1.50")}, fake{call: returns("1.5")}, "equal "},
		"null":                 {plain, fake{call: returns(nil)}, fake{call: returns(nil)}, "equal "},
		"value":                {plain, fake{call: returns("1.50")}, fake{call: returns("1.51")}, "differ value_differs"},
		"null and zero":        {plain, fake{call: returns(nil)}, fake{call: returns("0.00")}, "differ null_differs"},
		"too many digits":      {plain, fake{call: returns("1.50")}, fake{call: returns("1.501")}, "differ target_value_outside_contract"},
		"source digits":        {plain, fake{call: returns("1.501")}, fake{call: returns("1.501")}, "not_comparable source_value_outside_contract"},
		"error, value":         {plain, fake{call: fails(DivideZero, "")}, fake{call: returns("1")}, "differ target_raised_no_error"},
		"value, error":         {plain, fake{call: returns("1")}, fake{call: fails(DivideZero, "")}, "differ target_raised_error"},
		"same error":           {plain, fake{call: fails(DivideZero, "a")}, fake{call: fails(DivideZero, "b")}, "equal "},
		"other error":          {plain, fake{call: fails(DivideZero, "")}, fake{call: fails(Overflow, "")}, "differ error_differs"},
		"unknown errors":       {plain, fake{call: fails(OtherError, "")}, fake{call: fails(OtherError, "")}, "not_comparable error_not_classified"},
		"refused by grants":    {plain, fake{call: fails(Permission, "")}, fake{call: fails(Permission, "")}, "not_comparable source_permission"},
		"user error":           {plain, fake{call: fails(UserRaised, "x")}, fake{call: fails(UserRaised, "x")}, "not_comparable error_message_not_declared"},
		"user message":         {message, fake{call: fails(UserRaised, "no stock 1")}, fake{call: fails(UserRaised, "x no stock")}, "equal "},
		"other message":        {message, fake{call: fails(UserRaised, "no stock")}, fake{call: fails(UserRaised, "no")}, "differ error_message_differs"},
		"server message":       {message, fake{call: fails(DivideZero, "no stock")}, fake{call: fails(DivideZero, "no stock")}, "not_comparable error_message_not_comparable"},
		"error not observed":   {strings.Replace(plain, ", error: true", "", 1), fake{call: fails(DivideZero, "")}, fake{call: fails(DivideZero, "")}, "not_comparable error_not_observed"},
		"return not observed":  {strings.Replace(plain, "return: true, ", "", 1), fake{call: returns("1")}, fake{call: returns("1")}, "not_comparable return_not_observed"},
		"source timeout":       {plain, fake{call: func(int) Result { return Result{Timeout: true} }}, fake{call: returns("1")}, "not_comparable source_timeout"},
		"target timeout":       {plain, fake{call: returns("1")}, fake{call: func(int) Result { return Result{Timeout: true} }}, "differ target_timeout"},
		"call context":         {plain, fake{call: returns("1")}, fake{call: counter}, "differ target_depends_on_call_context"},
		"source moves":         {plain, fake{call: counter}, fake{call: returns("1")}, "differ undeclared_nondeterminism"},
		"target moves":         {plain, fake{call: returns("1")}, fake{call: func(n int) Result { return Result{Value: []string{"1", "2"}[(n-1)/2]} }}, "differ undeclared_nondeterminism"},
		"equal by chance":      {clock, fake{call: returns("1")}, fake{call: returns("1")}, "differ undeclared_nondeterminism"},
		"declared, unapproved": {masked, fake{call: returns("1")}, fake{call: returns("2")}, "not_comparable nondeterminism_not_approved"},
		"masked null":          {masked, fake{call: returns("1")}, fake{call: returns(nil)}, "differ null_differs"},
		"masked error":         {masked, fake{call: returns("1")}, fake{call: fails(DivideZero, "")}, "differ target_raised_error"},
		"masks a stable one":   {plain + "  nondeterministic: {return: because}\n", fake{call: returns("1")}, fake{call: returns("2")}, "differ nondeterminism_not_in_source"},
		"argument changed":     {plain, fake{call: returns("1")}, fake{call: returns("1"), set: func(o *Outcome) { o.Arguments[0] = int64(2) }}, "not_comparable target_changed_fixture"},
		"row lost":             {plain + "  fixture: {dbo.T: [{id: 1}]}\n", fake{call: returns("1"), set: func(o *Outcome) { o.Rows = make([][][]any, 1) }}, fake{call: returns("1")}, "not_comparable source_changed_fixture"},
		"unexpected row":       {plain, fake{call: returns("1")}, fake{call: returns("1"), set: func(o *Outcome) { o.Rows[0] = [][]any{{int64(1), nil, nil}} }}, "not_comparable target_changed_fixture"},
		"fixture refused":      {plain, fake{call: returns("1")}, fake{call: returns("1"), set: func(o *Outcome) { o.Setup = &Failure{Category: Constraint}; o.Results = nil }}, "not_comparable target_refused_fixture"},
	} {
		v.source.ways, v.target.ways = 1, 2
		s := suite(c, v.body)
		r, err := c.Run(t.Context(), s, nil, &v.source, &v.target)
		if err != nil || len(s.Findings) > 0 {
			t.Fatal(name, err, codes(s))
		}
		if got := string(r.Cases[0].Verdict) + " " + r.Cases[0].Reason; got != v.want {
			t.Errorf("%s: %q, want %q", name, got, v.want)
		}
		if r.Passed() {
			t.Error(name, "passed with uncovered branches")
		}
	}
}

func TestOnlyACompleteSuitePasses(t *testing.T) {
	c := contract()
	id := branches(t, c)
	one := func(name, args string, ids ...string) string {
		return "- name: " + name + "\n  call: {arguments: {" + args + "}}\n  observe: {return: true}\n  covers: [" + strings.Join(ids, ", ") + "]\n"
	}
	all := one("null", "a: null", id[0]) + one("plain", "a: 1, b: y", id[1], id[3])
	seven := one("seven", "a: 7", id[1], id[2]) + "  nondeterministic: {return: reads the clock}\n"
	run := func(body string, w Waivers) Report {
		t.Helper()
		s := suite(c, body)
		r, err := c.Run(t.Context(), s, w, &fake{ways: 1, call: returns("1")}, &fake{ways: 2, call: returns("1")})
		if err != nil || len(s.Findings) > 0 {
			t.Fatal(err, codes(s))
		}
		if (len(r.Reasons) == 0) != r.Passed() {
			t.Fatal(r.Status, r.Reasons)
		}
		return r
	}
	want := func(r Report, reasons string) {
		t.Helper()
		if got := strings.Join(r.Reasons, " "); got != reasons {
			t.Errorf("%q, want %q", got, reasons)
		}
	}
	now := time.Now()
	c.TargetSHA256 = "target"
	branch := Waiver{Kind: WaiveBranch, Branch: id[2], BranchIDVersion: outline.BranchIDVersion, SourceSHA256: c.Outline.SourceSHA256, TargetSHA256: "target", Reason: "never used", At: now}
	moving := Waiver{Kind: WaiveNondeterministic, Case: "seven", CaseSHA256: suite(c, all+seven).Cases[2].Hash, SourceSHA256: c.Outline.SourceSHA256, TargetSHA256: "target", Reason: "ok", At: now}
	file := WaiverFile{}
	for _, w := range []Waiver{branch, moving} {
		data, err := file.Add(w)
		if err != nil {
			t.Fatal(err)
		}
		if w.Kind == WaiveBranch && strings.Contains(string(data), `"case"`) {
			t.Error(string(data))
		}
	}
	all2 := file.For(c.Outline.SourceSHA256, "target")

	r := run(all, nil)
	want(r, "branches_uncovered")
	if !slices.Equal(r.Coverage.Uncovered, []string{id[2]}) || r.Coverage.Basis != "declared" || !slices.Equal(r.Coverage.Branches[1].Cases, []string{"plain"}) {
		t.Errorf("%+v", r.Coverage)
	}
	want(run(all, file.For(c.Outline.SourceSHA256, "other target")), "branches_uncovered")
	want(run(all, file.For("other source", "target")), "branches_uncovered")
	want(run(all, all2), "")
	want(run(all+seven, nil), "cases_not_comparable")
	masked := run(all+seven, all2)
	want(masked, "")
	if !slices.Equal(masked.Cases[2].Masked, []string{Return}) {
		t.Error(masked.Cases[2])
	}
	// The target unconditionally reads the clock. Even if the year happens
	// to equal the constant on the plain path, only seven has a waiver.
	c.TargetClock = true
	leaked := run(all+seven, all2)
	if leaked.Passed() || leaked.Cases[1].Verdict != Differ || leaked.Cases[1].Reason != "undeclared_nondeterminism" || leaked.Cases[2].Verdict != Equal {
		t.Errorf("clock on an unrelated branch: %+v", leaked.Cases)
	}
	d, err := c.Diagnose(t.Context(), suite(c, all+seven), TargetOnly, &fake{ways: 2, call: returns("1")})
	if err != nil || d.Complete() || d.Cases[1].Reason != "undeclared_nondeterminism" || d.Cases[2].Reason != "" {
		t.Errorf("target diagnosis: %+v, %v", d.Cases, err)
	}
	c.TargetClock = false
	want(run(all+strings.Replace(seven, "a: 7", "a: 7, b: z", 1), all2), "cases_not_comparable") // another case than the approved one
	want(run(one("null", "a: null, b: y", id...), nil), "cases_differ default_not_exercised")

	if a, b := run(all, all2), run(all, all2); a.ResultHash == "" || a.ResultHash != b.ResultHash {
		t.Error("repeating a suite must give the same result hash")
	}
	if a, b := run(all, all2), run(all, nil); a.ResultHash == b.ResultHash {
		t.Error("the result hash ignores the outcome")
	}
	c.Outline.Status = outline.Partial
	r = run(all+seven, all2)
	want(r, "outline_partial")
	if r.Coverage.Status != "unknown" {
		t.Error(r.Coverage.Status)
	}
}

func TestRunStops(t *testing.T) {
	c := contract()
	two := "- name: a\n  call: {arguments: {a: 1}}\n  observe: {return: true}\n- name: b\n  call: {arguments: {a: 1}}\n  observe: {return: true}\n"
	src, dst := &fake{ways: 1, call: returns("1")}, &fake{ways: 1, call: func(int) Result { return Result{Timeout: true} }}
	r, err := c.Run(t.Context(), suite(c, two), nil, src, dst)
	if err != nil || r.Cases[1].Reason != "not_run" || r.Cases[1].Verdict != NotComparable || dst.calls != 1 {
		t.Fatal(err, r.Cases, dst.calls)
	}
	lost := errors.New("rows remain")
	if _, err := c.Run(t.Context(), suite(c, two), nil, src, &fake{ways: 1, call: returns("1"), err: lost}); !errors.Is(err, lost) {
		t.Fatal("a dirty sandbox must fail the command", err)
	}
	// An invalid suite never reaches a server.
	r, err = c.Run(t.Context(), suite(c, two+"  x: 1\n"), nil, nil, nil)
	if err != nil || r.Passed() || strings.Join(r.Reasons, "") != "invalid_suite" {
		t.Fatal(err, r.Reasons)
	}
}

func TestWaiverFile(t *testing.T) {
	good := `{"format_version":1,"stable_id":"id","items":[{"kind":"uncovered_branch","branch_id":"b","branch_id_version":1,"source_sha256":"s","target_sha256":"t","reason":"r","at":"2027-01-02T00:00:00Z"}]}`
	if f, err := DecodeWaivers([]byte(good), "id"); err != nil || len(f.Items) != 1 {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(good, `"stable_id":"id"`, `"stable_id":"x"`, 1), strings.Replace(good, `"reason":"r"`, `"reason":""`, 1),
		strings.Replace(good, `"target_sha256":"t"`, `"target_sha256":""`, 1), strings.Replace(good, `uncovered_branch`, `all`, 1), strings.Replace(good, `"at"`, `"x":1,"at"`, 1)} {
		if _, err := DecodeWaivers([]byte(bad), "id"); err == nil {
			t.Error(bad)
		}
	}
}

func TestReadsClock(t *testing.T) {
	o := outline.Build(outline.Source{Dialect: sqlsyntax.SQLServer, SQL: "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN RETURN dbo.G(1) + ABS(2) + DATEDIFF(day, CURRENT_TIMESTAMP, '2024') END"})
	got := map[string]bool{}
	for _, call := range o.Calls {
		got[strings.Join(call.Name, ".")] = ReadsClock(call, map[string]bool{"dbo.g": false})
	}
	if got["dbo.G"] || got["ABS"] || !got["CURRENT_TIMESTAMP"] {
		t.Error(got)
	}
	if !ReadsClock(o.Calls[0], nil) {
		t.Error("an unknown routine must count", o.Calls[0])
	}
}
