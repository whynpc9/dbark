package sqlsyntax_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/whynpc9/dbark/internal/sqlsyntax"
)

type sample struct {
	sqlsyntax.Source
	Result, Reason, At string
	Catalog            bool
}

func corpus(t testing.TB) []sample {
	t.Helper()
	f, err := os.Open("testdata/corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	var cases []sample
	if err := d.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("empty corpus")
	}
	return cases
}

func TestCorpus(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range corpus(t) {
		if seen[s.ID] || s.ID == "" {
			t.Fatalf("duplicate or empty ID %q", s.ID)
		}
		seen[s.ID] = true
		t.Run(s.ID, func(t *testing.T) {
			tree, err := sqlsyntax.Parse(s.Source)
			switch s.Result {
			case "supported":
				if err != nil {
					t.Fatal(err)
				}
				if s.Reason != "" || s.At != "" || tree == nil || tree.Kind != s.Kind || tree.Dialect != s.Dialect {
					t.Fatal("invalid supported case")
				}
				if s.Kind == sqlsyntax.View {
					if tree.Query == nil || tree.Expr != nil || len(tree.Query.Select) == 0 {
						t.Fatal("missing SELECT tree")
					}
				} else if tree.Expr == nil || tree.Query != nil {
					t.Fatal("missing expression tree")
				}
			case "rejected":
				var r *sqlsyntax.Rejection
				if tree != nil || !errors.As(err, &r) || r.ID != s.ID || r.Reason != s.Reason || s.Reason == "" {
					t.Fatalf("expected rejection %s, got %v", s.Reason, err)
				}
				off := strings.Index(s.SQL, s.At)
				if s.At == "" {
					off = len(s.SQL)
				}
				if off < 0 || r.Start != off || r.End < r.Start || r.End > len(s.SQL) {
					t.Fatalf("offset %d..%d, want start %d", r.Start, r.End, off)
				}
				prefix := s.SQL[:off]
				if r.Line != 1+strings.Count(prefix, "\n") || r.Column != 1+utf8.RuneCountInString(prefix[strings.LastIndexByte(prefix, '\n')+1:]) {
					t.Fatalf("incorrect position: %v", err)
				}
			default:
				t.Fatalf("missing verdict for %s", s.ID)
			}
		})
	}
}
