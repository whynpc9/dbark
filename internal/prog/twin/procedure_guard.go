package twin

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

var (
	ErrProcedure = errors.New("this procedure is outside the isolated test subset")
	ErrFixtures  = errors.New("procedure and trigger tests need dedicated empty twin tables without additional side effects")
)

// Procedure checks the exact inspected source, including paths the submitted
// cases do not cover. Only local table effects can be isolated by this runner.
// The bound, disposable twin remains the security boundary.
func Procedure(c *difftest.Contract, o inventory.Object, src []byte) (*difftest.Procedure, error) {
	q := c.Outline
	if q == nil || q.Status != outline.Complete || q.Object.Kind != inventory.Procedure || q.Object.Language != "tsql" ||
		o.Kind != inventory.Procedure || o.StableID != c.StableID || o.Definition.State != inventory.Readable ||
		q.SourceSHA256 != o.Definition.SHA256 || artifact.SHA256(src) != q.SourceSHA256 || len(q.Dynamic) != 0 ||
		!o.Fingerprint.Complete || o.Security == nil || o.Security.ExecuteAs != "caller" || o.Session == nil ||
		strings.HasPrefix(strings.ToLower(o.Name), "sp_") {
		return nil, ErrProcedure
	}
	for _, f := range o.Fingerprint.Features {
		switch f {
		case "writes", "raise", "transaction_control", "try_catch", "row_count", "error_number",
			"result_set", "multiple_result_sets", "xact_abort":
		default:
			return nil, ErrProcedure
		}
	}
	p := &difftest.Procedure{Writes: o.Fingerprint.Has("writes")}
	for _, d := range o.Dependencies {
		if d.State != inventory.Resolved || !d.Catalog || !d.Parsed || d.Kind != "table" || d.StableID == "" ||
			d.Server != "" || d.Database != "" || len(d.Uses) == 0 {
			return nil, ErrProcedure
		}
		for _, mode := range d.Uses {
			if mode != "read" && mode != "write" {
				return nil, ErrProcedure
			}
			p.Writes = p.Writes || mode == "write"
		}
	}
	for _, a := range q.Accesses {
		if a.Kind != "relation" || len(a.Name) != 2 || (a.Mode != "write" && a.Mode != "read") ||
			!slices.ContainsFunc(o.Dependencies, func(d inventory.Dependency) bool {
				return a.Name[0] == d.Schema && a.Name[1] == d.Name && slices.Contains(d.Uses, a.Mode)
			}) {
			return nil, ErrProcedure
		}
	}
	for _, call := range q.Calls {
		if call.Resolution != outline.Builtin || len(call.Name) != 1 || call.Kind != "function" {
			return nil, ErrProcedure
		}
		switch strings.ToLower(call.Name[0]) {
		case "abs", "isnull", "nullif", "coalesce", "len", "datalength", "lower", "upper", "substring",
			"cast", "convert", "sum", "count", "count_big", "min", "max", "round", "xact_state", "error_number", "error_message":
		default:
			return nil, ErrProcedure
		}
	}
	if n := len(q.Statements); n > 0 {
		last := q.Statements[n-1]
		p.LastDML = last.Branch == "" && slices.Contains([]string{"insert", "update", "delete"}, last.Kind)
	}
	mode := sqlsyntax.Modes{QuotedIdentifierOff: !o.Session.QuotedIdentifier}
	tokens := sqlsyntax.Tokens(sqlsyntax.SQLServer, string(src), mode)
	references := map[string]int{}
	for _, t := range tokens {
		if t.Kind == sqlsyntax.TokenBad {
			return nil, ErrProcedure
		}
		if t.Kind == sqlsyntax.TokenVariable {
			references[strings.ToLower(t.Text)]++
		}
		if t.Kind == sqlsyntax.TokenVariable && strings.HasPrefix(t.Text, "@@") {
			switch strings.ToLower(t.Text) {
			case "@@rowcount", "@@error", "@@trancount":
			default:
				return nil, ErrProcedure
			}
		}
	}
	// Accept an exported count only for an unambiguous assignment directly
	// after its DML in the same block, with no other assignment to that OUT.
	uses := make(map[string]int)
	mayHaveReturned := false
	for i, s := range q.Statements {
		switch s.Kind {
		case "block", "if", "try", "insert", "update", "delete", "declare", "select":
		case "return", "assign", "transaction", "raise", "set_option":
			if s.At.Start < 0 || s.At.End > len(src) || s.At.End <= s.At.Start {
				return nil, ErrProcedure
			}
			part := sqlsyntax.Tokens(sqlsyntax.SQLServer, string(src[s.At.Start:s.At.End]), mode)
			if len(part) > 0 && part[len(part)-1].Key == ";" {
				part = part[:len(part)-1]
			}
			if s.Kind == "set_option" {
				if !plainOptions(part) {
					return nil, ErrProcedure
				}
				continue
			}
			if s.Kind == "transaction" {
				if !plainTransaction(part) {
					return nil, ErrProcedure
				}
				continue
			}
			if s.Kind == "raise" {
				if len(part) == 0 || part[0].Key != "THROW" && !plainRaise(part) {
					return nil, ErrProcedure
				}
				continue
			}
			if s.Kind == "return" {
				p.LastDML = false
				mayHaveReturned = true
				if len(part) != 1 {
					return nil, ErrProcedure // no portable integer return status
				}
				continue
			}
			if len(part) < 3 || part[1].Kind != sqlsyntax.TokenVariable {
				return nil, ErrProcedure
			}
			name := strings.TrimPrefix(part[1].Text, "@")
			uses[strings.ToLower(name)]++
			if mayHaveReturned || i == 0 || len(part) != 4 || part[2].Key != "=" || !strings.EqualFold(part[3].Text, "@@ROWCOUNT") || part[3].Kind != sqlsyntax.TokenVariable {
				continue
			}
			prev := q.Statements[i-1]
			if s.Branch != "" || prev.Parent != s.Parent || prev.Branch != s.Branch || !slices.Contains([]string{"insert", "update", "delete"}, prev.Kind) {
				continue
			}
			for _, f := range c.Parameters {
				if f.Output && f.Source == name && (f.Column.Type == "int" || f.Column.Type == "bigint") {
					p.CountParams = append(p.CountParams, name)
				}
			}
		default:
			return nil, ErrProcedure
		}
	}
	p.CountParams = slices.DeleteFunc(p.CountParams, func(name string) bool {
		return uses[strings.ToLower(name)] != 1 || references["@"+strings.ToLower(name)] != 2
	})
	return p, nil
}

// Do not let session options change which rows are read, execute an
// implicit transaction, or change how the caller's values are interpreted.
func plainOptions(t []sqlsyntax.Token) bool {
	if len(t) != 3 && len(t) != 5 || t[0].Key != "SET" || t[len(t)-1].Key != "ON" && t[len(t)-1].Key != "OFF" {
		return false
	}
	option := func(i int) bool { return t[i].Key == "NOCOUNT" || t[i].Key == "XACT_ABORT" }
	return option(1) && (len(t) == 3 || t[2].Key == "," && option(3) && t[1].Key != t[3].Key)
}

// No named savepoints, distributed transactions or chained transaction
// options. A marker proves the fate of one caller transaction only.
func plainTransaction(t []sqlsyntax.Token) bool {
	if len(t) == 0 || len(t) > 2 {
		return false
	}
	if len(t) == 2 && t[1].Key != "TRAN" && t[1].Key != "TRANSACTION" {
		return false
	}
	return t[0].Key == "COMMIT" || t[0].Key == "ROLLBACK" || t[0].Key == "BEGIN" && len(t) == 2
}

// Only ordinary user errors are comparable. Exclude informational notices,
// fatal severities, message catalog lookups and writes to the server log.
func plainRaise(t []sqlsyntax.Token) bool {
	if len(t) != 8 || t[0].Key != "RAISERROR" || t[1].Key != "(" || t[3].Key != "," || t[5].Key != "," || t[7].Key != ")" ||
		t[4].Kind != sqlsyntax.TokenNumber || t[6].Kind != sqlsyntax.TokenNumber {
		return false
	}
	if t[2].Kind != sqlsyntax.TokenString && t[2].Kind != sqlsyntax.TokenNational && t[2].Kind != sqlsyntax.TokenVariable {
		return false
	}
	return slices.Contains([]string{"11", "12", "13", "14", "15", "16", "17", "18"}, t[4].Text)
}

// A procedure can commit its caller's transaction. Never temporarily remove
// existing data, relax a constraint, or let an unobserved object see a write.
func (s *Session) procedureTables(ctx context.Context) error {
	if len(s.expected.Routines) != 1 || s.expected.Routines[0].Kind != inventory.Procedure ||
		len(s.expected.Routines[0].Dependencies) != len(s.tables) {
		return ErrProcedure
	}
	for _, t := range s.tables {
		if !slices.ContainsFunc(s.expected.Routines[0].Dependencies, func(d inventory.Dependency) bool {
			return d.StableID == t.StableID && d.Schema == t.Schema && d.Name == t.Name
		}) {
			return ErrFixtures
		}
	}
	return s.effectTables(ctx)
}

func (s *Session) effectTables(ctx context.Context) error {
	if len(s.expected.Tables) != len(s.tables) {
		return ErrFixtures
	}
	for i, t := range s.tables {
		if t.prepare != "" || t.seed != nil || t.rows != 0 {
			return ErrFixtures
		}
		for _, f := range t.Columns {
			if f.RowVersion || f.Computed || f.Identity {
				return ErrFixtures
			}
		}
		var allowed int
		err := s.conn.QueryRowContext(ctx, `DECLARE @id int=OBJECT_ID(@p1,'U');
			SELECT CASE WHEN @id IS NOT NULL AND HAS_PERMS_BY_NAME(DB_NAME(),'DATABASE','VIEW DEFINITION')=1
			AND HAS_PERMS_BY_NAME(@p1,'OBJECT','ALTER')=1 AND HAS_PERMS_BY_NAME(@p1,'OBJECT','INSERT')=1
			AND NOT EXISTS(SELECT 1 FROM sys.foreign_keys WHERE parent_object_id=@id OR referenced_object_id=@id)
			AND NOT EXISTS(SELECT 1 FROM sys.security_predicates WHERE target_object_id=@id)
			AND NOT EXISTS(SELECT 1 FROM sys.tables WHERE object_id=@id AND
				(temporal_type<>0 OR is_tracked_by_cdc=1 OR is_replicated=1 OR is_memory_optimized=1))
			AND NOT EXISTS(SELECT 1 FROM sys.columns WHERE object_id=@id AND
				(default_object_id<>0 OR rule_object_id<>0 OR is_computed=1 OR is_hidden=1 OR is_masked=1 OR encryption_type IS NOT NULL))
			AND NOT EXISTS(SELECT 1 FROM sys.check_constraints WHERE parent_object_id=@id)
			AND NOT EXISTS(SELECT 1 FROM sys.indexes WHERE object_id=@id AND
				((is_unique=1 AND is_primary_key=0) OR ignore_dup_key=1 OR is_disabled=1))
			AND NOT EXISTS(SELECT 1 FROM sys.sql_expression_dependencies d JOIN sys.views v ON v.object_id=d.referencing_id
				WHERE d.referenced_id=@id AND d.is_schema_bound_reference=1)
			THEN 1 ELSE 0 END`, t.name).Scan(&allowed)
		if err != nil {
			return err
		}
		if allowed != 1 || s.expected.Tables[i].StableID != t.StableID || s.expected.Tables[i].Schema != t.Schema || s.expected.Tables[i].Name != t.Name {
			return ErrFixtures
		}
	}
	return nil
}
