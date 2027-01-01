package config_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
)

func TestViewOverridePinnedAndSingleStatement(t *testing.T) {
	dir := t.TempDir()
	doc := strings.ReplaceAll(`{"view_id":"ID","source_definition_sha256":"ID","grammar":"view_subset_v1","target":"\"fresh\".\"v\"","sql":"SELECT 1 AS x","dependencies":[],"columns":[{"name":"x","type":"INT"}],"approval_ref":"DBA-7","reason":"rewrite CTE","test_record":"QA-59"}`, "ID", strings.Repeat("a", 64))
	load := func(s string) string {
		write(t, filepath.Join(dir, "v.json"), s)
		return write(t, filepath.Join(dir, "config.yaml"), minimal+"policy:\n  view_overrides:\n    - file: v.json\n      sha256: "+artifact.SHA256([]byte(s))+"\nverification: {views: compiled}\n")
	}
	path := load(doc)
	if c, err := config.Load(path); err != nil || len(c.Policy.ViewOverrides) != 1 {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "v.json"), doc+" ")
	if _, err := config.LoadOffline(path); err == nil {
		t.Fatal("ignored file change")
	}
	for _, edit := range [][2]string{
		{"SELECT 1 AS x", "SELECT 1; DROP TABLE t"},
		{"SELECT 1 AS x", "CREATE VIEW y AS SELECT 1 AS x"},
		{"SELECT 1 AS x", "SELECT f()"},
		{"view_subset_v1", "other"},
		{"QA-59", ""},
		{`"dependencies":[],`, ""},
		{`"reason":`, `"reason":"duplicate","reason":`},
	} {
		if _, err := config.Load(load(strings.Replace(doc, edit[0], edit[1], 1))); err == nil {
			t.Errorf("accepted %q", edit)
		}
	}
}
