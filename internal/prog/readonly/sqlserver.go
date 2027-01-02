package readonly

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/prog/sqlcall"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// go-mssqldb does not support TxOptions.ReadOnly. Only a database already
// in READ_ONLY mode qualifies. Changing that state requires exclusive access.
// Pin the database, its recovery lineage and the actual principal on this tx.
const sqlServerGuard = `
SELECT CONVERT(char(36),r.database_guid),CONVERT(char(36),r.family_guid),CONVERT(char(36),r.recovery_fork_guid),
       CONVERT(varchar(33),d.create_date,126),CONVERT(varchar(172),SUSER_SID(),2),USER_NAME(),ORIGINAL_LOGIN()
FROM sys.databases d JOIN sys.database_recovery_status r ON r.database_id=d.database_id
WHERE d.database_id=DB_ID() AND d.database_id>4 AND d.state=0 AND d.is_read_only=1
  AND CONVERT(nvarchar(60),DATABASEPROPERTYEX(DB_NAME(),'Updateability'))=N'READ_ONLY'
  AND @@TRANCOUNT=1 AND XACT_STATE()=1 AND @@LOCK_TIMEOUT=4000
  AND ORIGINAL_LOGIN()=SUSER_SNAME() AND IS_SRVROLEMEMBER('sysadmin')=0 AND IS_SRVROLEMEMBER('securityadmin')=0
  AND HAS_PERMS_BY_NAME(NULL,NULL,'CONTROL SERVER')=0 AND IS_MEMBER('db_owner')=0 AND IS_MEMBER('db_securityadmin')=0
  AND HAS_PERMS_BY_NAME(DB_NAME(),'DATABASE','CONTROL')=0 AND HAS_PERMS_BY_NAME(DB_NAME(),'DATABASE','ALTER')=0`

// The inventory resolves some unbound names for triage. Permission to run
// requires an actual, unambiguous catalog binding for every reference.
const sqlServerObject = `
SELECT o.object_id,CONVERT(varchar(33),o.create_date,126),CONVERT(varchar(33),o.modify_date,126)
FROM sys.objects o JOIN sys.schemas s ON s.schema_id=o.schema_id
WHERE s.name=@p1 AND o.name=@p2 AND o.type IN ('FN','IF') AND o.is_ms_shipped=0
 AND (@p3=0 OR HAS_PERMS_BY_NAME(QUOTENAME(s.name)+'.'+QUOTENAME(o.name),'OBJECT',
                        CASE WHEN o.type='IF' THEN 'SELECT' ELSE 'EXECUTE' END)=1)
 AND NOT EXISTS (
  SELECT 1 FROM sys.sql_expression_dependencies d
  LEFT JOIN sys.objects t ON t.object_id=d.referenced_id
  WHERE d.referencing_id=o.object_id AND (
    d.referenced_class<>1 OR d.referenced_server_name IS NOT NULL OR d.referenced_database_name IS NOT NULL
    OR d.is_caller_dependent=1 OR d.is_ambiguous=1 OR d.referenced_schema_name IS NULL
    OR t.object_id IS NULL OR t.type NOT IN ('FN','IF') OR t.is_ms_shipped<>0))`

func inspectSQLServer(ctx context.Context, tx *sql.Tx, schemas []string, id string) (graph, string, error) {
	if _, err := tx.ExecContext(ctx, sqlcall.Settings); err != nil {
		return graph{}, "", ErrProtection
	}
	var guid, family, fork, created, sid, user, login string
	if err := tx.QueryRowContext(ctx, sqlServerGuard).Scan(&guid, &family, &fork, &created, &sid, &user, &login); err != nil ||
		guid == "" || family == "" || fork == "" || created == "" || sid == "" || user == "" || login == "" {
		return graph{}, "", ErrProtection
	}
	live, err := inventory.InspectSQLServerTx(ctx, tx, schemas)
	if err != nil {
		return graph{}, "", ErrProtection
	}
	g, err := closure(live.Inventory, id)
	if err != nil {
		return graph{}, "", err
	}
	identity := []any{g.Source, guid, family, fork, created, sid, user, login}
	for _, o := range g.Objects {
		text, ok := live.Text(o.StableID)
		if !ok || !sqlServerBody(g.Source, o, text) {
			return graph{}, "", ErrImpure
		}
		var physical int64
		var birth, modified string
		if err := tx.QueryRowContext(ctx, sqlServerObject, o.Schema, o.Name, o.StableID == id).Scan(&physical, &birth, &modified); err != nil || physical <= 0 || birth == "" || modified == "" {
			return graph{}, "", ErrProtection
		}
		identity = append(identity, o.StableID, physical, birth, modified)
	}
	hash, err := artifact.Hash(identity)
	return g, hash, err
}

func sqlServerBody(src catalog.Source, o inventory.Object, text string) bool {
	out, err := o.Outline(src, text)
	if err != nil || out.Status != outline.Complete || out.SourceSHA256 != o.Definition.SHA256 || out.Object.Kind != o.Kind ||
		out.Object.Language != "tsql" || len(out.Dynamic) != 0 || len(out.Accesses) != 0 {
		return false
	}
	// The inventory tags some globals for triage. No @@ variable is a
	// pure input, including ones it does not recognize. QUOTED_IDENTIFIER
	// is ON for every candidate, so comments and quoted text stay inert.
	for _, t := range sqlsyntax.Tokens(sqlsyntax.SQLServer, text, sqlsyntax.Modes{}) {
		if t.Kind == sqlsyntax.TokenVariable && strings.HasPrefix(t.Text, "@@") {
			return false
		}
	}
	returns := false
	for _, s := range out.Statements {
		switch s.Kind {
		case "return":
			returns = true
		case "block", "if", "declare", "assign", "select_assign", "select":
		default:
			return false
		}
	}
	for _, c := range out.Calls {
		if c.Kind != "function" {
			return false
		}
		switch c.Resolution {
		case outline.Qualified:
			if len(c.Name) != 2 || !slices.ContainsFunc(o.Dependencies, func(d inventory.Dependency) bool { return d.Schema == c.Name[0] && d.Name == c.Name[1] }) {
				return false
			}
		case outline.Builtin:
			if len(c.Name) != 1 || !pureBuiltin(c.Name[0]) {
				return false
			}
		default:
			return false
		}
	}
	return returns
}

// SQL Server also implements functions that call the CLR (e.g. FORMAT).
// Unknown builtins are not implicit permission.
func pureBuiltin(name string) bool {
	switch strings.ToUpper(name) {
	case "ABS", "CEILING", "FLOOR", "ROUND", "SIGN", "POWER", "SQRT", "CAST", "CONVERT", "TRY_CAST", "TRY_CONVERT",
		"ISNULL", "COALESCE", "NULLIF", "IIF", "DATALENGTH", "LEN", "LOWER", "UPPER", "LTRIM", "RTRIM", "TRIM", "LEFT", "RIGHT",
		"SUBSTRING", "REPLACE", "CONCAT", "CONCAT_WS", "CHARINDEX", "REVERSE", "DATEADD", "DATEDIFF", "DATEPART", "YEAR", "MONTH", "DAY":
		return true
	}
	return false
}

func (req *Request) callSQLServer(ctx context.Context, tx *sql.Tx, c difftest.Call) (difftest.Outcome, error) {
	var args []any
	var r difftest.Result
	var err error
	if req.inline {
		args, r, err = sqlcall.Singleton(ctx, tx, &req.contract, c)
	} else {
		args, r, err = sqlcall.Scalar(ctx, tx, &req.contract, c)
	}
	if err != nil {
		if ctx.Err() != nil {
			return difftest.Outcome{}, ctx.Err()
		}
		if r.Failure = sqlcall.Failure(err); r.Failure == nil || args == nil || r.Failure.Category == difftest.Permission || r.Failure.Category == difftest.OtherError {
			return difftest.Outcome{}, ErrProtection
		}
		r.Failure.Message = ""
	}
	return difftest.Outcome{Arguments: args, Results: []difftest.Result{r}}, nil
}
