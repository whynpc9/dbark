package main_test

// The corpus judges the gate, not a translator: every wrong translation here
// compiles, and none of them may reach tested. Another route or object kind
// adds its own entries and runner.

// mutant is one wrong translation. Old and New edit the good one.
type mutant struct {
	name, class string
	old, new    string
	// want is the verdict reason of at least one case. Empty means that
	// without says how the gate has to notice it instead.
	want string
	// without removes the cases that could tell. The coverage report must
	// then name a branch that no case declares.
	without []string
}

type corpusCase struct{ name, text string }

type corpusObject struct {
	name   string
	source string
	good   string
	// cases use $0, $1, ... for the branch ids in source order.
	cases   []corpusCase
	mutants []mutant
}

// Classes of the first batch.
const (
	nullInverted    = "null_inverted"
	offByOne        = "boundary_off_by_one"
	branchDeleted   = "branch_deleted"
	integerDivision = "integer_division"
	emptyOrNull     = "empty_string_or_null"
	otherMistake    = "other"
)

const corpusTables = `CREATE TABLE dbo.Customers (id int NOT NULL PRIMARY KEY, name nvarchar(40) NULL)
GO
CREATE TABLE dbo.Lines (id int IDENTITY(1,1) NOT NULL PRIMARY KEY, customer int NOT NULL REFERENCES dbo.Customers(id), amount decimal(19,4) NULL,
  rate decimal(5,4) NULL, state nvarchar(10) NOT NULL, sold datetime2(3) NOT NULL)
GO
INSERT dbo.Customers VALUES (1, N'NEVER_LOG_35'), (2, NULL)
INSERT dbo.Lines (customer, amount, rate, state, sold) VALUES (1, 10, 0.5, N'open', '2024-01-01'), (2, 999, 0, N'open', '2024-01-01')
GO
`

// corpusTrigger exists only in the twin. The plan would block its table.
const corpusTrigger = `CREATE TABLE dbo.Audit (at datetime2(3) NOT NULL)
GO
CREATE TRIGGER dbo.tr_lines ON dbo.Lines AFTER INSERT, DELETE AS INSERT dbo.Audit VALUES (SYSDATETIME())
GO
`

var corpus = []corpusObject{
	{
		name: "dbo.fn_net",
		source: `CREATE FUNCTION dbo.fn_net(@amount decimal(19,4), @rate decimal(5,4)) RETURNS decimal(19,4) AS
BEGIN
  IF @rate IS NULL OR @rate = 0 /* NEVER_LOG_35 */ RETURN @amount
  RETURN @amount * (1 - @rate)
END`,
		good: `CREATE FUNCTION "fn_net"(AMOUNT DECIMAL(19,4), RATE DECIMAL(5,4)) RETURN DECIMAL(19,4) AS
BEGIN
  IF RATE IS NULL OR RATE = 0 THEN
    RETURN AMOUNT;
  END IF;
  RETURN AMOUNT * (1 - RATE);
END;`,
		cases: []corpusCase{
			{"no-rate", "call: {arguments: {amount: 10.5, rate: null}}\ncovers: [$0]"},
			{"zero-rate", "call: {arguments: {amount: 10.5, rate: 0}}\ncovers: [$0]"},
			{"rounds", "call: {arguments: {amount: 10.0005, rate: 0.3333}}\ncovers: [$1]"},
			{"no-amount", "call: {arguments: {amount: null, rate: 0.5}}\ncovers: [$1]"},
		},
		mutants: []mutant{
			{name: "null check inverted", class: nullInverted, old: "RATE IS NULL", new: "RATE IS NOT NULL", want: "value_differs"},
			{name: "null check lost", class: nullInverted, old: "RATE IS NULL OR ", new: "", want: "null_differs"},
			{name: "null becomes zero", class: nullInverted, old: "RETURN AMOUNT * (1 - RATE);", new: "RETURN COALESCE(AMOUNT, 0) * (1 - RATE);", want: "null_differs"},
			{name: "early return deleted", class: branchDeleted, old: "  IF RATE IS NULL OR RATE = 0 THEN\n    RETURN AMOUNT;\n  END IF;\n", new: "", want: "null_differs"},
			{name: "early return deleted, cases removed", class: branchDeleted, old: "  IF RATE IS NULL OR RATE = 0 THEN\n    RETURN AMOUNT;\n  END IF;\n", new: "", without: []string{"no-rate", "zero-rate"}},
		},
	},
	{
		name: "dbo.fn_band",
		source: `CREATE FUNCTION dbo.fn_band(@score int) RETURNS varchar(10) AS
BEGIN
  DECLARE @r varchar(10)
  IF @score IS NULL SET @r = 'none'
  ELSE IF @score < 60 SET @r = 'fail'
  ELSE IF @score < 90 SET @r = 'pass'
  ELSE SET @r = 'top'
  RETURN @r
END`,
		good: `CREATE FUNCTION "fn_band"(SCORE INT) RETURN VARCHAR(30) AS
  R VARCHAR(30);
BEGIN
  IF SCORE IS NULL THEN
    R := 'none';
  ELSIF SCORE < 60 THEN
    R := 'fail';
  ELSIF SCORE < 90 THEN
    R := 'pass';
  ELSE
    R := 'top';
  END IF;
  RETURN R;
END;`,
		cases: []corpusCase{
			{"none", "call: {arguments: {score: null}}\ncovers: [$0]"},
			{"below-60", "call: {arguments: {score: 59}}\ncovers: [$1]"},
			{"at-60", "call: {arguments: {score: 60}}\ncovers: [$2]"},
			{"below-90", "call: {arguments: {score: 89}}\ncovers: [$2]"},
			{"at-90", "call: {arguments: {score: 90}}\ncovers: [$3]"},
		},
		mutants: []mutant{
			{name: "60 included", class: offByOne, old: "SCORE < 60", new: "SCORE <= 60", want: "value_differs"},
			{name: "90 included", class: offByOne, old: "SCORE < 90", new: "SCORE <= 90", want: "value_differs"},
			{name: "59", class: offByOne, old: "SCORE < 60", new: "SCORE < 59", want: "value_differs"},
			{name: "middle deleted", class: branchDeleted, old: "  ELSIF SCORE < 90 THEN\n    R := 'pass';\n", new: "", want: "value_differs"},
			{name: "middle deleted, cases removed", class: branchDeleted, old: "  ELSIF SCORE < 90 THEN\n    R := 'pass';\n", new: "", without: []string{"at-60", "below-90"}},
			{name: "null falls through", class: nullInverted, old: "  IF SCORE IS NULL THEN\n    R := 'none';\n  ELSIF SCORE < 60", new: "  IF SCORE < 60", want: "value_differs"},
			{name: "last branch deleted", class: branchDeleted, old: "  ELSE\n    R := 'top';\n", new: "", want: "null_differs"},
			{name: "never returns", class: otherMistake, old: "  RETURN R;", new: "  WHILE R IS NOT NULL LOOP\n    R := 'x';\n  END LOOP;\n  RETURN R;", want: "target_timeout"},
		},
	},
	{
		name: "dbo.fn_share",
		source: `CREATE FUNCTION dbo.fn_share(@part int, @total int) RETURNS decimal(9,2) AS
BEGIN
  RETURN @part / @total * 100
END`,
		good: `CREATE FUNCTION "fn_share"(PART INT, TOTAL INT) RETURN DECIMAL(9,2) AS
BEGIN
  RETURN TRUNC(PART / TOTAL) * 100;
END;`,
		cases: []corpusCase{
			{"half", "call: {arguments: {part: 3, total: 2}}"},
			{"negative", "call: {arguments: {part: -3, total: 2}}"},
			{"by-zero", "call: {arguments: {part: 1, total: 0}}"},
		},
		mutants: []mutant{
			{name: "exact division", class: integerDivision, old: "TRUNC(PART / TOTAL) * 100", new: "PART * 1.0 / TOTAL * 100", want: "value_differs"},
			{name: "multiplied first", class: integerDivision, old: "TRUNC(PART / TOTAL) * 100", new: "PART * 100 / TOTAL", want: "value_differs"},
			{name: "rounded down", class: integerDivision, old: "TRUNC(PART / TOTAL)", new: "FLOOR(PART * 1.0 / TOTAL)", want: "value_differs"},
			{name: "division by zero hidden", class: nullInverted, old: "/ TOTAL)", new: "/ NULLIF(TOTAL, 0))", want: "target_raised_no_error"},
		},
	},
	{
		name: "dbo.fn_label",
		source: `CREATE FUNCTION dbo.fn_label(@name nvarchar(20), @suffix nvarchar(10)) RETURNS nvarchar(40) AS
BEGIN
  IF @name = N'' RETURN N'(empty)'
  RETURN @name + N'-' + @suffix
END`,
		good: `CREATE FUNCTION "fn_label"(NAME VARCHAR(60), SUFFIX VARCHAR(30)) RETURN VARCHAR(120) AS
BEGIN
  IF NAME = '' THEN
    RETURN '(empty)';
  END IF;
  IF NAME IS NULL OR SUFFIX IS NULL THEN
    RETURN NULL;
  END IF;
  RETURN NAME || '-' || SUFFIX;
END;`,
		cases: []corpusCase{
			{"empty-name", "call: {arguments: {name: '', suffix: 'x'}}\ncovers: [$0]"},
			{"no-name", "call: {arguments: {name: null, suffix: 'x'}}\ncovers: [$1]"},
			{"no-suffix", "call: {arguments: {name: '中文🧪', suffix: null}}\ncovers: [$1]"},
			{"empty-suffix", "call: {arguments: {name: 'a', suffix: ''}}\ncovers: [$1]"},
			{"full-width", "call: {arguments: {name: '一二三四五六七八九十一二三四五六七八九十', suffix: '中文中文中文中文中文'}}\ncovers: [$1]"},
			{"both", "call: {arguments: {name: '中文🧪', suffix: 'NEVER_LOG'}}\ncovers: [$1]"},
		},
		mutants: []mutant{
			{name: "empty taken for null", class: emptyOrNull, old: "NAME = ''", new: "NAME IS NULL", want: "value_differs"},
			{name: "null concatenated", class: emptyOrNull, old: "  IF NAME IS NULL OR SUFFIX IS NULL THEN\n    RETURN NULL;\n  END IF;\n", new: "", want: "null_differs"},
			{name: "null becomes empty", class: emptyOrNull, old: "    RETURN NULL;", new: "    RETURN '';", want: "null_differs"},
			{name: "characters taken for bytes", class: otherMistake, old: "RETURN NAME || ", new: "RETURN CAST(NAME AS VARCHAR(20 CHAR)) || ", want: "value_differs"},
			{name: "length decides", class: emptyOrNull, old: "NAME = ''", new: "LENGTH(NAME) = 0", want: "value_differs"},
		},
	},
	{
		name: "dbo.fn_open",
		source: `CREATE FUNCTION dbo.fn_open(@customer int, @since datetime2(3)) RETURNS decimal(19,4) AS
BEGIN
  DECLARE @v decimal(19,4)
  SELECT @v = SUM(dbo.fn_net(amount, rate)) FROM dbo.Lines WHERE customer = @customer AND state <> N'void' AND sold >= @since
  IF @v IS NULL RETURN 0
  RETURN @v
END`,
		good: `CREATE FUNCTION "fn_open"(CUSTOMER INT, SINCE TIMESTAMP(3)) RETURN DECIMAL(19,4) AS
  V DECIMAL(19,4);
BEGIN
  SELECT SUM("fn_net"(L."amount", L."rate")) INTO V FROM "Lines" L WHERE L."customer" = CUSTOMER AND L."state" <> 'void' AND L."sold" >= SINCE;
  IF V IS NULL THEN
    RETURN 0;
  END IF;
  RETURN V;
END;`,
		cases: []corpusCase{
			{"none", "call: {arguments: {customer: 1, since: 2024-01-01T00:00:00}}\ncovers: [$0]"},
			{"mixed", `fixture:
  dbo.Lines:
  - {id: 1, customer: 1, amount: 100, rate: 0.25, state: open, sold: 2024-01-01T00:00:00}
  - {id: 2, customer: 1, amount: 7.0001, rate: null, state: '', sold: 2024-01-01T00:00:00.001}
  - {id: 3, customer: 1, amount: null, rate: 0.5, state: open, sold: 2024-01-02T00:00:00}
  - {id: 4, customer: 1, amount: 1000, rate: 0, state: void, sold: 2024-01-02T00:00:00}
  - {id: 5, customer: 2, amount: 5000, rate: 0, state: open, sold: 2024-01-02T00:00:00}
  - {id: 2147483647, customer: 1, amount: 9000, rate: 0, state: open, sold: 2023-12-31T23:59:59.999}
call: {arguments: {customer: 1, since: 2024-01-01T00:00:00}}
covers: [$1]`},
		},
		mutants: []mutant{
			{name: "start excluded", class: offByOne, old: `>= SINCE`, new: `> SINCE`, want: "value_differs"},
			{name: "sum of nothing is null", class: nullInverted, old: "    RETURN 0;", new: "    RETURN NULL;", want: "null_differs"},
			{name: "condition lost", class: branchDeleted, old: ` AND L."state" <> 'void'`, new: "", want: "value_differs"},
			{name: "fallback deleted, case removed", class: branchDeleted, old: "  IF V IS NULL THEN\n    RETURN 0;\n  END IF;\n", new: "", without: []string{"none"}},
			{name: "single row assumed", class: otherMistake, old: `SUM("fn_net"(L."amount", L."rate"))`, new: `"fn_net"(L."amount", L."rate")`, want: "target_raised_error"},
		},
	},
	{
		name: "dbo.fn_code",
		source: `CREATE FUNCTION dbo.fn_code(@n int, @width int = 4) RETURNS varchar(20) AS
BEGIN
  RETURN RIGHT(REPLICATE('0', @width) + CONVERT(varchar(20), @n), @width)
END`,
		good: `CREATE FUNCTION "fn_code"(N INT, WIDTH INT DEFAULT 4) RETURN VARCHAR(60) AS
BEGIN
  RETURN RIGHT(REPEAT('0', WIDTH) || CAST(N AS VARCHAR(20)), WIDTH);
END;`,
		cases: []corpusCase{
			{"default-width", "call: {arguments: {n: 42}}"},
			{"wide", "call: {arguments: {n: 42, width: 6}}"},
		},
		mutants: []mutant{
			{name: "other default", class: otherMistake, old: "DEFAULT 4", new: "DEFAULT 5", want: "value_differs"},
			{name: "other default, case removed", class: otherMistake, old: "DEFAULT 4", new: "DEFAULT 5", without: []string{"default-width"}},
		},
	},
}
