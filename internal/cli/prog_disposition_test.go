package cli

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/prog/disposition"
)

func TestProcedureCatalogIsAvailableOffline(t *testing.T) {
	var out, diag bytes.Buffer
	if code := prog([]string{"differences", "--json"}, nil, &out, &diag); code != OK || diag.Len() != 0 {
		t.Fatal(code, diag.String())
	}
	var catalog struct {
		Route   string
		Version int `json:"catalog_version"`
		Entries []disposition.Entry
	}
	if err := json.Unmarshal(out.Bytes(), &catalog); err != nil || catalog.Route != disposition.Route ||
		catalog.Version != disposition.CatalogVersion || !slices.Equal(catalog.Entries, disposition.Catalog()) {
		t.Fatal("incomplete procedure catalog", err)
	}
}

func TestConsentCannotBeScripted(t *testing.T) {
	for _, opt := range [][]string{
		nil, {"--difference", "a"}, {"--testing-strategy", "multiple_result_sets"}, {"--compiled-only"},
		{"--compiled-only", "--yes"}, {"--compiled-only", "--difference", "a"}, {"--compiled-only", "--claim", "agent"},
	} {
		var out, diag bytes.Buffer
		args := append([]string{"consent", "dbo.p", "--approver", "operator", "--reason", "reviewed"}, opt...)
		if code := prog(args, nil, &out, &diag); code != Usage || out.Len() != 0 {
			t.Error("non-interactive consent", opt, code)
		}
	}
}
