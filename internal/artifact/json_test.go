package artifact_test

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
)

func TestExactNumberVector(t *testing.T) {
	// Digest of the hand-written compact JSON with id first, computed
	// independently with sha256sum. No binary floating point at either end.
	type vector struct {
		ID     int64       `json:"id"`
		Amount json.Number `json:"amount"`
	}
	const raw = `{"amount": -123456789012345678901234567890.12345678, "id":9223372036854775807}`
	var v vector
	if artifact.Decode([]byte(raw), &v) != nil || v.ID != math.MaxInt64 || v.Amount.String() != "-123456789012345678901234567890.12345678" {
		t.Fatal("loss of integer or decimal precision")
	}
	if got, err := artifact.Hash(v); err != nil || got != "b78a72f878176e756803cff2a2e0537a49a533a11d47ae32bc9174e0ace2f1a8" {
		t.Fatalf("wire vector: %s %v", got, err)
	}
	for _, input := range []string{
		`{"id":1,"id":1,"amount":0}`, `{"id":1,"\u0069d":2,"amount":0}`,
		`{"id":1,"ID":2,"amount":0}`, `{"ID":1,"amount":0}`,
		`{"id":1.0,"amount":0}`, `{"id":1e3,"amount":0}`,
		`{"id":9223372036854775808,"amount":0}`, `{"id":1,"amount":"0"}`,
		`{"id":1,"amount":null}`, `{"id":1}`, raw + raw,
		strings.Repeat("[", 70) + strings.Repeat("]", 70),
	} {
		if artifact.Decode([]byte(input), new(vector)) == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestCompactAndReorderedDocuments(t *testing.T) {
	type record struct {
		ID   int64    `json:"id"`
		Rows []string `json:"rows"`
	}
	for _, data := range []string{
		`[{"id":9007199254740993,"rows":["null"]}]`,
		`[ { "rows": ["null"], "id": 9007199254740993 } ]`,
	} {
		var rows []record
		if err := artifact.Decode([]byte(data), &rows); err != nil || len(rows) != 1 || rows[0].ID != 9007199254740993 {
			t.Fatal("lost an exact number", err)
		}
	}
	for _, data := range []string{
		`[{"id":1,"rows":null}]`,
		`[{"id":1,"rows":[],"\u0072ows":[]}]`,
		`[{"id":1,"rows":["a",null]}]`,
		`[{"id":1,"rows":[],"extra":1}]`,
	} {
		if artifact.Decode([]byte(data), new([]record)) == nil {
			t.Fatal("accepted", data)
		}
	}
	// These round-trip byte-for-byte even with an invalid null, nesting
	// depth or duplicate name. Check the input before comparing encodings.
	for _, data := range []string{`[null]`, `{"a":1,"a":2}`, strings.Repeat("[", 65) + "0" + strings.Repeat("]", 65)} {
		if artifact.Decode([]byte(data), new(json.RawMessage)) == nil {
			t.Fatal("accepted", data)
		}
	}
}

func TestFileBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "one")
	if err := artifact.WriteNew(path, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if artifact.WriteNew(path, []byte("replace")) == nil {
		t.Fatal("overwrote artifact")
	}
	if _, err := artifact.ReadFile(path, 2); err == nil {
		t.Fatal("ignored bound")
	}
	if b, err := artifact.ReadFile(path, 3); err != nil || string(b) != "abc" {
		t.Fatal("artifact changed")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("expected private artifact")
		}
		if err := os.Symlink(path, path+".link"); err != nil {
			t.Fatal(err)
		}
		if _, err := artifact.ReadFile(path+".link", 3); err == nil {
			t.Fatal("followed symlink")
		}
	}
}
