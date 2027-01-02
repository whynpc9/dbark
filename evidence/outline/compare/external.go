package main

import (
	"encoding/csv"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/whynpc9/dbark/internal/outline"
	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

func moduleDir(path string) string {
	out, err := exec.Command("go", "list", "-mod=readonly", "-m", "-f", "{{.Dir}}", path).Output()
	if err != nil {
		log.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

type object struct {
	where string
	sql   string
}

var (
	batch  = regexp.MustCompile(`(?im)^[ \t]*GO[ \t]*\r?$`)
	header = regexp.MustCompile(`^(CREATE|ALTER) (OR ALTER |OR REPLACE )?(PROC|PROCEDURE|FUNCTION|TRIGGER) `)
)

func line(text string, at int) int { return 1 + strings.Count(text[:at], "\n") }

func first(toks []sqlsyntax.Token, n int) string {
	var b strings.Builder
	for _, t := range toks[:min(n, len(toks))] {
		b.WriteString(t.Key + " ")
	}
	return b.String()
}

// tsqlObjects takes whole GO batches that start with a module header.
func tsqlObjects(dir string) (out []object) {
	files, _ := filepath.Glob(dir + "/*.sql")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			log.Fatal(err)
		}
		text := string(data)
		start := 0
		for _, cut := range append(batch.FindAllStringIndex(text, -1), []int{len(text), len(text)}) {
			sql := text[start:cut[0]]
			if toks := sqlsyntax.Tokens(sqlsyntax.SQLServer, sql, sqlsyntax.Modes{}); header.MatchString(first(toks, 5)) {
				out = append(out, object{fmt.Sprintf("%s:%d", filepath.Base(f), line(text, start+toks[0].Start)), sql})
			}
			start = cut[1]
		}
	}
	return out
}

// pgObjects takes the PL/pgSQL functions and procedures of psql scripts.
func pgObjects(dir string) (out []object) {
	files, _ := filepath.Glob(dir + "/*.sql")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			log.Fatal(err)
		}
		text := string(data)
		toks := sqlsyntax.Tokens(sqlsyntax.PostgreSQL, text, sqlsyntax.Modes{})
		start := 0
		for i, t := range toks {
			if t.Key != ";" {
				continue
			}
			stmt := toks[start:i]
			start = i + 1
			if !header.MatchString(first(stmt, 5)) || strings.Contains(first(stmt, 3), "TRIGGER ") {
				continue
			}
			for k := range len(stmt) - 1 {
				if stmt[k].Key == "LANGUAGE" && strings.EqualFold(stmt[k+1].Text, "plpgsql") {
					out = append(out, object{fmt.Sprintf("%s:%d", filepath.Base(f), line(text, stmt[0].Start)), text[stmt[0].Start:t.Start]})
					break
				}
			}
		}
	}
	return out
}

// compareExternal has no hand-written counts. The candidates check each other:
// a disagreement needs a look at the source, see README.
func compareExternal(w *csv.Writer, verbose bool) {
	w.Write([]string{"source", "candidate", "objects", "candidate_parsed", "dbark_complete", "both", "same_counts"})
	for _, src := range []struct {
		name    string
		dialect sqlsyntax.Dialect
		objects []object
	}{
		{"tsqlparser v0.6.1 testdata", sqlsyntax.SQLServer, tsqlObjects(moduleDir("github.com/ha1tch/tsqlparser") + "/testdata")},
		{"PostgreSQL regression suite in omni", sqlsyntax.PostgreSQL, pgObjects(moduleDir("github.com/bytebase/omni") + "/pg/pgregress/testdata/sql")},
	} {
		if len(src.objects) == 0 {
			log.Fatal("no objects in ", src.name)
		}
		outlines := make([]*outline.Outline, len(src.objects))
		complete := 0
		for i, o := range src.objects {
			outlines[i] = outline.Build(outline.Source{Dialect: src.dialect, SQL: o.sql})
			if outlines[i].Status == outline.Complete {
				complete++
			} else if verbose {
				log.Printf("%s dbark %v", o.where, outlines[i].Problems)
			}
		}
		for _, name := range columns {
			k := slices.IndexFunc(candidates, func(c candidate) bool { return c.name == name && c.dialect == src.dialect })
			if k < 0 {
				continue
			}
			var (
				mu                 sync.Mutex
				wg                 sync.WaitGroup
				parsed, both, same int
				slots              = make(chan bool, 8)
			)
			for i, o := range src.objects {
				wg.Add(1)
				slots <- true
				go func() {
					defer func() { <-slots; wg.Done() }()
					n, state := run(candidates[k], open(src.dialect, o.sql, outlines[i]))
					mu.Lock()
					defer mu.Unlock()
					if state != "parsed" {
						if verbose && outlines[i].Status == outline.Complete {
							log.Printf("%s only dbark, %s: %s", o.where, name, state)
						}
						return
					}
					parsed++
					if outlines[i].Status != outline.Complete {
						if verbose {
							log.Printf("%s only %s", o.where, name)
						}
						return
					}
					both++
					if mine := outlined(outlines[i]); n.same(mine) {
						same++
					} else if verbose {
						log.Printf("%s dbark %v, %s %v", o.where, mine, name, n)
					}
				}()
			}
			wg.Wait()
			w.Write([]string{src.name, name, fmt.Sprint(len(src.objects)), fmt.Sprint(parsed), fmt.Sprint(complete), fmt.Sprint(both), fmt.Sprint(same)})
		}
	}
}
