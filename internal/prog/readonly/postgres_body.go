package readonly

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// A string body does not record its calls in pg_depend. Permit an integer
// expression only, plus catalog-bound calls in SQL-standard RETURN bodies.
// Integer tokens and the fixed search path also rule out custom casts,
// operators and type I/O that a statement outline alone cannot see.
func pgBody(o inventory.Object, out *outline.Outline, sql, body string, standard bool, deps []pgName) bool {
	if out.Status != outline.Complete || out.Object.Kind != inventory.ScalarFunction || out.Object.Language != o.Language ||
		len(out.Dynamic) != 0 || len(out.Accesses) != 0 || len(out.Statements) == 0 {
		return false
	}
	if standard {
		if o.Language != "sql" || len(out.Statements) != 1 || out.Statements[0].Kind != "return" {
			return false
		}
		body = sql[out.Statements[0].At.Start:]
	} else if len(deps) > 0 {
		return false
	}
	t := sqlsyntax.Tokens(sqlsyntax.PostgreSQL, body, sqlsyntax.Modes{})
	if len(t) > 0 && t[len(t)-1].Key == ";" {
		t = t[:len(t)-1]
	}
	switch {
	case o.Language == "plpgsql":
		if len(t) < 5 || t[0].Key != "BEGIN" || t[1].Key != "RETURN" || t[len(t)-2].Key != ";" || t[len(t)-1].Key != "END" {
			return false
		}
		t = t[2 : len(t)-2]
	case len(t) < 2 || standard && t[0].Key != "RETURN" || !standard && t[0].Key != "SELECT":
		return false
	default:
		t = t[1:]
	}
	params := o.Signature.Parameters
	called := map[pgName]bool{}
	for i := 0; i < len(t); i++ {
		x := t[i]
		switch x.Kind {
		case sqlsyntax.TokenNumber:
			if strings.Trim(x.Text, "0123456789") != "" {
				return false
			}
		case sqlsyntax.TokenVariable:
			n, err := strconv.Atoi(strings.TrimPrefix(x.Text, "$"))
			if err != nil || n < 1 || n > len(params) {
				return false
			}
		case sqlsyntax.TokenWord, sqlsyntax.TokenQuoted:
			if i+3 < len(t) && t[i+1].Key == "." && t[i+3].Key == "(" {
				n := pgName{pgIdentifier(x), pgIdentifier(t[i+2])}
				if !standard || !slices.Contains(deps, n) {
					return false
				}
				called[n] = true
				i += 2
			} else if i+1 < len(t) && t[i+1].Key == "(" || !slices.ContainsFunc(params, func(p inventory.Parameter) bool { return p.Name == pgIdentifier(x) }) {
				return false
			}
		case sqlsyntax.TokenSymbol:
			switch x.Key {
			case "+", "-", "*", "/", "%", "(", ")", ",":
			default:
				return false
			}
		default:
			return false
		}
	}
	for _, c := range out.Calls {
		if c.Resolution != outline.Qualified || c.Kind != "function" || len(c.Name) != 2 || !called[pgName{c.Name[0], c.Name[1]}] {
			return false
		}
	}
	return len(called) == len(deps) && len(out.Calls) >= len(called)
}

func pgIdentifier(t sqlsyntax.Token) string {
	if t.Kind == sqlsyntax.TokenQuoted {
		return t.Text
	}
	return strings.ToLower(t.Key)
}

func callPostgres(ctx context.Context, tx *sql.Tx, k *difftest.Contract, c difftest.Call) (difftest.Outcome, error) {
	var args []string
	for i, p := range k.Parameters {
		t := map[string]string{"smallint": "int2", "int": "int4", "bigint": "int8"}[p.Column.Type]
		if t == "" || c.Omitted[i] {
			return difftest.Outcome{}, ErrSuite
		}
		args = append(args, "$"+strconv.Itoa(i+1)+"::pg_catalog."+t)
	}
	list := strings.Join(args, ",")
	out := difftest.Outcome{Arguments: make([]any, len(args))}
	if len(args) > 0 {
		to := make([]any, len(args))
		for i := range to {
			to[i] = &out.Arguments[i]
		}
		if err := tx.QueryRowContext(ctx, "SELECT "+list, c.Arguments...).Scan(to...); err != nil {
			return difftest.Outcome{}, ErrProtection
		}
	}
	query := "SELECT " + catalog.QuotePostgres(k.Schema) + "." + catalog.QuotePostgres(k.Name) + "(" + list + ")::pg_catalog.int8"
	var r difftest.Result
	if err := tx.QueryRowContext(ctx, query, c.Arguments...).Scan(&r.Value); err != nil {
		var pg *pgconn.PgError
		if !errors.As(err, &pg) {
			return difftest.Outcome{}, ErrProtection
		}
		switch pg.Code {
		case "22012":
			r.Failure = &difftest.Failure{Code: pg.Code, Category: difftest.DivideZero}
		case "22003":
			r.Failure = &difftest.Failure{Code: pg.Code, Category: difftest.Overflow}
		default:
			return difftest.Outcome{}, ErrProtection
		}
	}
	out.Results = []difftest.Result{r}
	return out, nil
}
