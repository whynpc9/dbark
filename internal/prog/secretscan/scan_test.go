package secretscan

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCleanDefinitions(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		opts Options
	}{
		{
			name: "plain_tsql",
			sql: `CREATE FUNCTION dbo.fn_net(@amount decimal(19,4), @rate decimal(5,4)) RETURNS decimal(19,4) AS
BEGIN
  IF @rate IS NULL OR @rate = 0 /* NEVER_LOG_35 */ RETURN @amount
  DECLARE @primary_key varchar(64) = 'ordinary_non_secret_identifier'
  DECLARE @password_policy varchar(32) = 'strong_required'
  RETURN @amount * (1 - @rate)
END`,
			opts: Options{Dialect: "sqlserver"},
		},
		{
			name: "parameter_comparison_not_literal",
			sql: `CREATE PROCEDURE dbo.p_auth(@pwd nvarchar(64)) AS
BEGIN
  DECLARE @empty_pwd nvarchar(64) = ''
  DECLARE @placeholder nvarchar(64) = '<password>'
  SELECT id FROM dbo.users WHERE password = @pwd AND status <> 'redacted'
END`,
			opts: Options{Dialect: "sqlserver"},
		},
		{
			name: "clean_plpgsql",
			sql: `CREATE FUNCTION public.fn_sum(a int, b int) RETURNS int LANGUAGE plpgsql AS $$
DECLARE
  v_total int := 0;
BEGIN
  v_total := a + b;
  RETURN v_total;
END;
$$;`,
			opts: Options{Dialect: "postgresql"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Scan(tc.sql, tc.opts)
			if r.Rules != Rules || r.Status != StatusClean || r.ReviewRequired || len(r.Findings) != 0 || r.Limitation != Limitation {
				t.Fatalf("unexpected report: %+v", r)
			}
		})
	}
}

func TestDetectsSuspectedSecretsWithoutLeaking(t *testing.T) {
	// All values below are clearly synthetic test strings.
	secrets := []string{
		"FakeDsnPass41!",
		"FakeOdbcPwd41!",
		"FakeJdbcPwd41!",
		"FakeSqlPwd41!",
		"FakeCodeSecret41!",
		"FakeVarPwd41!",
		"FakeCommentPwd41!",
		"FakeJsonSecret41!",
		"AKIA000000000000TEST",
		"ghp_0000000000000000000000000000TEST1234",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ0ZXN0X3VzZXIifQ.fake_sig_value_41",
		"FakeBearerToken41_0123456789abcdef",
		"FakeQuotedIdentPwd41!",
		"FakeDollarSecret41!",
	}
	cases := []struct {
		name     string
		sql      string
		opts     Options
		wantCat  string
		wantRule string
		wantReg  string
		wantLine int
	}{
		{
			name:     "url_dsn_in_string",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @u varchar(200) = 'sqlserver://u:FakeDsnPass41!@127.0.0.1:1433?database=d'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryConnectionString,
			wantRule: "dsn_url_credentials",
			wantReg:  RegionString,
			wantLine: 2,
		},
		{
			name:     "odbc_connection_string",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @c varchar(200) = 'Server=127.0.0.1;Uid=app;Pwd=FakeOdbcPwd41!;Database=demo'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryConnectionString,
			wantRule: "kv_connection_string",
			wantReg:  RegionString,
			wantLine: 2,
		},
		{
			name:     "jdbc_connection_string",
			sql:      "-- jdbc:postgresql://127.0.0.1:5432/demo?user=u&password=FakeJdbcPwd41!\nCREATE FUNCTION dbo.f() RETURNS int AS BEGIN RETURN 1 END",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryConnectionString,
			wantRule: "jdbc_connection_string",
			wantReg:  RegionComment,
			wantLine: 1,
		},
		{
			name:     "sql_credential_clause",
			sql:      "CREATE PROCEDURE dbo.p AS BEGIN\n  OPEN SYMMETRIC KEY k DECRYPTION BY PASSWORD = 'FakeSqlPwd41!'\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryPassword,
			wantRule: "sql_credential_clause",
			wantReg:  RegionCode,
			wantLine: 2,
		},
		{
			name:     "sql_with_secret_clause",
			sql:      "CREATE PROCEDURE dbo.p AS BEGIN\n  CREATE CREDENTIAL c WITH SECRET = 'FakeCodeSecret41!'\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategorySecretAssignment,
			wantRule: "sql_credential_clause",
			wantReg:  RegionCode,
			wantLine: 2,
		},
		{
			name:     "password_variable_assignment",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @db_password nvarchar(64) = 'FakeVarPwd41!'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryPassword,
			wantRule: "password_assignment",
			wantReg:  RegionCode,
			wantLine: 2,
		},
		{
			name:     "comment_password",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  -- admin_password: FakeCommentPwd41!\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryPassword,
			wantRule: "password_assignment",
			wantReg:  RegionComment,
			wantLine: 2,
		},
		{
			name:     "json_secret_in_string",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @j varchar(200) = '{\"client_secret\":\"FakeJsonSecret41!\"}'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategorySecretAssignment,
			wantRule: "secret_assignment",
			wantReg:  RegionString,
			wantLine: 2,
		},
		{
			name:     "pem_private_key",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @k varchar(200) = '-----BEGIN PRIVATE KEY-----'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryPrivateKey,
			wantRule: "pem_private_key",
			wantReg:  RegionString,
			wantLine: 2,
		},
		{
			name:     "aws_access_key",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @k varchar(64) = 'AKIA000000000000TEST'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryAPIToken,
			wantRule: "aws_access_key",
			wantReg:  RegionString,
			wantLine: 2,
		},
		{
			name:     "github_token",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @t varchar(64) = 'ghp_0000000000000000000000000000TEST1234'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryAPIToken,
			wantRule: "github_token",
			wantReg:  RegionString,
			wantLine: 2,
		},
		{
			name:     "jwt_token",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @j varchar(200) = 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ0ZXN0X3VzZXIifQ.fake_sig_value_41'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryAPIToken,
			wantRule: "jwt_token",
			wantReg:  RegionString,
			wantLine: 2,
		},
		{
			name:     "auth_header_bearer",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  DECLARE @h varchar(200) = 'Authorization: Bearer FakeBearerToken41_0123456789abcdef'\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver"},
			wantCat:  CategoryAPIToken,
			wantRule: "auth_header_token",
			wantReg:  RegionString,
			wantLine: 2,
		},
		{
			name:     "quoted_identifier_off_string",
			sql:      "CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n  SET @pwd = \"FakeQuotedIdentPwd41!\"\n  RETURN 1\nEND",
			opts:     Options{Dialect: "sqlserver", QuotedIdentifierOff: true},
			wantCat:  CategoryPassword,
			wantRule: "password_assignment",
			wantReg:  RegionCode,
			wantLine: 2,
		},
		{
			name:     "plpgsql_dollar_string",
			sql:      "CREATE FUNCTION public.f() RETURNS int LANGUAGE plpgsql AS $body$\nDECLARE\n  v_api_key text := 'FakeDollarSecret41!';\nBEGIN RETURN 1; END;\n$body$;",
			opts:     Options{Dialect: "postgresql"},
			wantCat:  CategorySecretAssignment,
			wantRule: "secret_assignment",
			wantReg:  RegionCode,
			wantLine: 3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Scan(tc.sql, tc.opts)
			if r.Status != StatusSuspectedSecrets || !r.ReviewRequired || len(r.Findings) == 0 {
				t.Fatalf("expected finding, got %+v", r)
			}
			f := r.Findings[0]
			if f.Category != tc.wantCat || f.Rule != tc.wantRule || f.Region != tc.wantReg || f.Line != tc.wantLine || f.Column < 1 || f.File != "source.sql" {
				t.Fatalf("got finding %+v, want %s/%s/%s@%d", f, tc.wantCat, tc.wantRule, tc.wantReg, tc.wantLine)
			}
			raw, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			for _, secret := range secrets {
				if strings.Contains(text, secret) {
					t.Fatalf("report leaked secret literal %q: %s", secret, text)
				}
			}
			if strings.Contains(text, "-----BEGIN") {
				t.Fatalf("report leaked PEM header: %s", text)
			}
		})
	}
}

func TestDollarQuotedDataAndRoutineBodies(t *testing.T) {
	const dsn = "postgresql://u:FakeDsnPass41!@localhost/db"
	const token = "Bearer FakeBearerToken41_0123456789abcdef"
	for _, tc := range []struct {
		name, sql, rule, region string
		line, column            int
	}{
		{"tagged data in body", "CREATE FUNCTION public.f() RETURNS text LANGUAGE plpgsql AS $body$\nBEGIN\n  RETURN $dsn$" + dsn + "$dsn$;\nEND;\n$body$;", "dsn_url_credentials", RegionString, 3, 15},
		{"untagged data in body", "CREATE FUNCTION public.f() RETURNS text AS $body$\n  SELECT $$" + token + "$$;\n$body$ LANGUAGE sql", "bearer_token", RegionString, 2, 12},
		{"standalone data", "SELECT $data$" + dsn + "$data$;", "dsn_url_credentials", RegionString, 1, 14},
		{"comment in body", "DO $$\nBEGIN\n  -- " + dsn + "\n  NULL;\nEND;\n$$;", "dsn_url_credentials", RegionComment, 3, 6},
		{"plain string in body", "DO $$\nBEGIN\n  RAISE NOTICE '" + token + "';\nEND;\n$$;", "bearer_token", RegionString, 3, 17},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Scan(tc.sql, Options{Dialect: "postgresql"})
			if !r.ReviewRequired || r.Status != StatusSuspectedSecrets || len(r.Findings) != 1 {
				t.Fatalf("expected one finding, got %+v", r)
			}
			f := r.Findings[0]
			if f.Rule != tc.rule || f.Region != tc.region || f.Line != tc.line || f.Column != tc.column {
				t.Fatalf("unexpected finding: %+v", f)
			}
			raw, err := json.Marshal(r)
			if err != nil || strings.Contains(string(raw), "Fake") || strings.Contains(string(raw), "postgresql://") {
				t.Fatal("expected a report without literal text")
			}
		})
	}
}

func TestTruncatesExcessiveFindings(t *testing.T) {
	var b strings.Builder
	b.WriteString("CREATE FUNCTION dbo.f() RETURNS int AS BEGIN\n")
	for i := 0; i < maxFindings+15; i++ {
		b.WriteString("  -- password: FakeBulkPassword41!\n")
	}
	b.WriteString("  RETURN 1\nEND\n")
	r := Scan(b.String(), Options{Dialect: "sqlserver"})
	if !r.Truncated || len(r.Findings) != maxFindings || !r.ReviewRequired {
		t.Fatalf("expected truncation at %d, got %d truncated=%v", maxFindings, len(r.Findings), r.Truncated)
	}
}
