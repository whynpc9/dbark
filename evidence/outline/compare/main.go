// This isolated experiment compares procedural parsers on the outline corpus.
// It counts control structures in each candidate's tree and never executes
// SQL. With -external it reads third-party SQL from the locked module cache.
// That text is not part of this repository, and only totals are printed.
package main

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

// Counts of explicit alternatives. A negative number means that the candidate
// keeps the construct as text instead of a tree.
type counts struct{ If, Loop, Handler, Case, CaseExpr, Merge int }

func (c counts) String() string {
	return fmt.Sprintf("if=%d loop=%d handler=%d case=%d case_expr=%d merge=%d", c.If, c.Loop, c.Handler, c.Case, c.CaseExpr, c.Merge)
}

// same ignores what one of the trees does not represent.
func (c counts) same(d counts) bool {
	for _, p := range [][2]int{{c.If, d.If}, {c.Loop, d.Loop}, {c.Handler, d.Handler}, {c.Case, d.Case}, {c.CaseExpr, d.CaseExpr}, {c.Merge, d.Merge}} {
		if p[0] >= 0 && p[1] >= 0 && p[0] != p[1] {
			return false
		}
	}
	return true
}

type input struct {
	sql, body, language string
}

type candidate struct {
	name    string
	dialect sqlsyntax.Dialect
	parse   func(input) (counts, error)
}

var candidates = []candidate{
	{"omni", sqlsyntax.SQLServer, omniTSQL}, {"omni", sqlsyntax.PostgreSQL, omniPG},
	{"tsqlparser", sqlsyntax.SQLServer, ha1tch},
	{"bytebase-antlr", sqlsyntax.SQLServer, antlrTSQL}, {"bytebase-antlr", sqlsyntax.PostgreSQL, antlrPG},
	{"go-pgquery", sqlsyntax.PostgreSQL, wasmPG},
}

var columns = []string{"omni", "tsqlparser", "bytebase-antlr", "go-pgquery", "pg_query_go"}

// run isolates a candidate that panics or does not return.
func run(c candidate, in input) (n counts, state string) {
	type result struct {
		n     counts
		state string
	}
	done := make(chan result, 1)
	go func() {
		r := result{state: "parsed"}
		defer func() {
			if v := recover(); v != nil {
				r.state = "panic"
			}
			done <- r
		}()
		var err error
		if r.n, err = c.parse(in); err != nil {
			r.state = "error"
		}
	}()
	select {
	case r := <-done:
		return r.n, r.state
	case <-time.After(20 * time.Second):
		return counts{}, "timeout"
	}
}

// open splits off the quoted body, which most PL/pgSQL parsers want alone.
func open(d sqlsyntax.Dialect, sql string, o *outline.Outline) input {
	in := input{sql: sql, language: o.Object.Language}
	if d == sqlsyntax.PostgreSQL {
		toks := sqlsyntax.Tokens(d, sql, sqlsyntax.Modes{})
		for i, t := range toks {
			if i > 0 && toks[i-1].Key == "AS" && (t.Kind == sqlsyntax.TokenDollar || t.Kind == sqlsyntax.TokenString) {
				in.body = t.Text
				break
			}
		}
	}
	return in
}

func outlined(o *outline.Outline) (n counts) {
	for _, b := range o.Branches {
		if b.Implicit {
			continue
		}
		switch b.Kind + "." + b.Role {
		case "if.then", "if.elsif":
			n.If++
		case "loop.body":
			n.Loop++
		case "try.catch", "exception.handler":
			n.Handler++
		case "case.when":
			n.Case++
		case "case_expr.when", "iif.then":
			n.CaseExpr++
		case "merge.when":
			n.Merge++
		}
	}
	return n
}

func main() {
	external := flag.Bool("external", false, "use third-party SQL from the module cache")
	verbose := flag.Bool("v", false, "list each disagreement by file and line on stderr")
	flag.Parse()
	log.SetFlags(0)
	w := csv.NewWriter(os.Stdout)
	if *external {
		compareExternal(w, *verbose)
	} else {
		compareCorpus(w)
	}
	if w.Flush(); w.Error() != nil {
		log.Fatal(w.Error())
	}
}

const testdata = "../../../internal/outline/testdata/"

// compareCorpus judges everyone, including dbark, by the hand-written counts.
func compareCorpus(w *csv.Writer) {
	data, err := os.ReadFile(testdata + "corpus.json")
	if err != nil {
		log.Fatal(err)
	}
	var samples []struct {
		File     string
		Branches map[string]int
	}
	if err := json.Unmarshal(data, &samples); err != nil {
		log.Fatal(err)
	}
	w.Write(append([]string{"file", "expected", "dbark"}, columns...))
	one := func(file string, want *counts) {
		sql, err := os.ReadFile(testdata + file)
		if err != nil {
			log.Fatal(err)
		}
		d := sqlsyntax.SQLServer
		if strings.Contains(file, "postgresql") {
			d = sqlsyntax.PostgreSQL
		}
		verdict := func(n counts, state string) string {
			if state != "parsed" && state != outline.Complete {
				return state
			}
			if want != nil && !n.same(*want) {
				return "differs: " + n.String()
			}
			return state
		}
		o := outline.Build(outline.Source{Dialect: d, SQL: string(sql)})
		row := []string{file, "degraded", verdict(outlined(o), o.Status)}
		if want != nil {
			row[1] = want.String()
		}
		for _, name := range columns {
			cell := "-"
			for _, c := range candidates {
				if c.name == name && c.dialect == d {
					cell = verdict(run(c, open(d, string(sql), o)))
				}
			}
			row = append(row, cell)
		}
		w.Write(row)
	}
	for _, s := range samples {
		b := s.Branches
		one(s.File, &counts{b["if.then"] + b["if.elsif"], b["loop.body"], b["try.catch"] + b["exception.handler"],
			b["case.when"], b["case_expr.when"] + b["iif.then"], b["merge.when"]})
	}
	broken, _ := filepath.Glob(testdata + "broken/*.sql")
	for _, f := range broken {
		one("broken/"+filepath.Base(f), nil)
	}
}
