package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/antlr4-go/antlr/v4"
	tsql "github.com/bytebase/omni/mssql/parser"
	pg "github.com/bytebase/omni/pg/parser"
	pl "github.com/bytebase/omni/pg/plpgsql/parser"
	antlrpg "github.com/bytebase/parser/postgresql"
	antlrms "github.com/bytebase/parser/tsql"
	h "github.com/ha1tch/tsqlparser"
	"github.com/ha1tch/tsqlparser/ast"
	wasm "github.com/wasilibs/go-pgquery"
)

// tally counts the Go types of all nodes below v.
func tally(v any) map[string]int {
	n := map[string]int{}
	seen := map[uintptr]bool{}
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Interface:
			walk(v.Elem())
		case reflect.Pointer:
			if !v.IsNil() && !seen[v.Pointer()] {
				seen[v.Pointer()] = true
				walk(v.Elem())
			}
		case reflect.Struct:
			n[v.Type().Name()]++
			if c, ok := v.Interface().(ast.FunctionCall); ok {
				if id, ok := c.Function.(*ast.Identifier); ok && strings.EqualFold(id.Value, "IIF") {
					n["IIF"]++
				}
			}
			for i := range v.NumField() {
				if !v.Type().Field(i).IsExported() {
					continue
				}
				walk(v.Field(i))
			}
		case reflect.Slice:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(v))
	return n
}

func omniTSQL(in input) (counts, error) {
	tree, err := tsql.Parse(in.sql)
	if err != nil {
		return counts{}, err
	}
	n := tally(tree)
	return counts{n["IfStmt"], n["WhileStmt"], n["TryCatchStmt"], 0, n["CaseWhen"] + n["IifExpr"], n["MergeWhenClause"]}, nil
}

func ha1tch(in input) (counts, error) {
	tree, errs := h.Parse(in.sql)
	if len(errs) > 0 {
		return counts{}, errors.New("syntax")
	}
	n := tally(tree)
	return counts{n["IfStatement"], n["WhileStatement"], n["TryCatchStatement"], 0, n["WhenClause"] + n["IIF"], n["MergeWhenClause"]}, nil
}

// SQL-language bodies go through the SQL parser of the same candidate. PL
// trees keep every SQL statement and expression as text.
func omniPG(in input) (counts, error) {
	if in.language == "sql" {
		tree, err := pg.ParseRelease(in.sql, 17)
		n := tally(tree)
		if err == nil && in.body != "" {
			tree, err = pg.ParseRelease(in.body, 17)
			n = tally(tree)
		}
		return counts{CaseExpr: n["CaseWhen"], Merge: n["MergeWhenClause"]}, err
	}
	tree, err := pl.Parse(in.body)
	if err != nil {
		return counts{}, err
	}
	n := tally(tree)
	return counts{n["PLIf"] + n["PLElsIf"], n["PLWhile"] + n["PLForI"] + n["PLForS"] + n["PLForC"] + n["PLForDynS"] + n["PLForEachA"],
		n["PLExceptionWhen"], n["PLCaseWhen"], -1, -1}, nil
}

func jsonPG(in input, sql, plpgsql func(string) (string, error)) (counts, error) {
	parse, text := plpgsql, in.sql
	if in.language == "sql" {
		if parse = sql; in.body != "" {
			text = in.body
		}
	}
	out, err := parse(text)
	if err != nil {
		return counts{}, err
	}
	var tree any
	if err := json.Unmarshal([]byte(out), &tree); err != nil {
		return counts{}, err
	}
	n := map[string]int{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				n[k]++
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(tree)
	if in.language == "sql" {
		return counts{CaseExpr: n["CaseWhen"], Merge: n["MergeWhenClause"]}, nil
	}
	loops := 0
	for _, k := range []string{"while", "fori", "fors", "forc", "dynfors", "foreach_a"} {
		loops += n["PLpgSQL_stmt_"+k]
	}
	return counts{n["PLpgSQL_stmt_if"] + n["PLpgSQL_if_elsif"], loops, n["PLpgSQL_exception"], n["PLpgSQL_case_when"], -1, -1}, nil
}

func wasmPG(in input) (counts, error) { return jsonPG(in, wasm.ParseToJSON, wasm.ParsePlPgSqlToJSON) }

type listener struct {
	*antlr.DefaultErrorListener
	errors int
}

func (l *listener) SyntaxError(antlr.Recognizer, any, int, int, string, antlr.RecognitionException) {
	l.errors++
}

// rules counts grammar rules, and terminals by their uppercase text.
func rules(p antlr.Parser, tree antlr.Tree) map[string]int {
	n := map[string]int{}
	var walk func(antlr.Tree)
	walk = func(t antlr.Tree) {
		switch t := t.(type) {
		case antlr.RuleNode:
			n[p.GetRuleNames()[t.GetRuleContext().GetRuleIndex()]]++
		case antlr.TerminalNode:
			n[strings.ToUpper(t.GetText())]++
		}
		for _, c := range t.GetChildren() {
			walk(c)
		}
	}
	walk(tree)
	return n
}

func antlrTSQL(in input) (counts, error) {
	l := &listener{}
	lex := antlrms.NewTSqlLexer(antlr.NewInputStream(in.sql))
	lex.RemoveErrorListeners()
	lex.AddErrorListener(l)
	p := antlrms.NewTSqlParser(antlr.NewCommonTokenStream(lex, 0))
	p.RemoveErrorListeners()
	p.AddErrorListener(l)
	n := rules(p, p.Tsql_file())
	if l.errors > 0 {
		return counts{}, errors.New("syntax")
	}
	return counts{n["if_statement"], n["while_statement"], n["try_catch_statement"], 0,
		n["switch_section"] + n["switch_search_condition_section"] + n["IIF"], n["merge_matched"] + n["merge_not_matched"]}, nil
}

func antlrPG(in input) (counts, error) {
	l := &listener{}
	text, pl := in.body, in.language == "plpgsql"
	if text == "" {
		text = in.sql
	}
	lex := antlrpg.NewPostgreSQLLexer(antlr.NewInputStream(text))
	lex.RemoveErrorListeners()
	lex.AddErrorListener(l)
	p := antlrpg.NewPostgreSQLParser(antlr.NewCommonTokenStream(lex, 0))
	p.RemoveErrorListeners()
	p.AddErrorListener(l)
	var n map[string]int
	if pl {
		n = rules(p, p.Plsqlroot())
	} else {
		n = rules(p, p.Root())
	}
	if l.errors > 0 {
		return counts{}, errors.New("syntax")
	}
	return counts{n["stmt_if"] + n["ELSIF"] + n["ELSEIF"], n["stmt_while"] + n["stmt_for"] + n["stmt_foreach_a"], n["proc_exception"],
		n["case_when"], n["when_clause"], n["merge_when_clause"]}, nil
}
