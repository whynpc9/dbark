package capture

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
)

func TestWholeTableHasNoSourcePosition(t *testing.T) {
	o := plan.Entry{Object: catalog.Object{Kind: "table", Schema: "dbo", Name: "events", StableID: "events",
		Structure: catalog.Structure{Columns: []catalog.Column{{Name: "n", Type: "int", Nullable: true}}}},
		Direct: &plan.Direct{Strategy: "table_generation", OnInterruption: "restart_whole_table", Publication: "full_verify_then_rename"}}
	q, args, key := readSQL(o, Chunk{})
	if q != "SELECT [n] FROM [dbo].[events]" || len(args) != 0 || key != -1 {
		t.Fatal("invented source ordering", q)
	}
	p := plan.Plan{Contract: plan.Contract{Executable: true, FormatVersion: plan.FormatVersion, Objects: []plan.Entry{o},
		Rules: plan.Rules, Chunking: plan.Chunking{Strategy: "per_table", TargetRows: 2, MaxBytes: 1024}}}
	p.Policy.NoStableKey = "table_generation"
	table := Table{ID: o.StableID, Rows: 9, Sizes: &Sizes{ValueBytes: 8, RowBytes: 8}, Whole: &Whole{Strategy: "table_generation", Digest: strings.Repeat("a", 64)}}
	m := Manifest{FormatVersion: FormatVersion, Encoding: Encoding, Tables: []Table{table}}
	if err := m.Validate(p); err != nil {
		t.Fatal(err)
	}
	var roundTrip Manifest
	encoded, err := json.Marshal(m)
	if err != nil || artifact.Decode(encoded, &roundTrip) != nil || roundTrip.Validate(p) != nil {
		t.Fatal("whole-table manifest did not survive strict decoding")
	}
	for _, edit := range []func(*Table){
		func(s *Table) { s.Chunks = []Chunk{{ID: "batch"}} },
		func(s *Table) { s.Whole = nil },
		func(s *Table) { s.Whole = &Whole{Strategy: "table_spool", Digest: table.Whole.Digest} },
		func(s *Table) { s.Whole = &Whole{Strategy: "table_generation", Digest: "short"} },
	} {
		m.Tables[0] = table
		edit(&m.Tables[0])
		if m.Validate(p) == nil {
			t.Fatal("accepted incompatible whole-table capture")
		}
	}
	m.Tables[0] = table
	p.Policy.NoStableKey = "table_spool"
	if m.Validate(p) == nil {
		t.Fatal("accepted capture for a different strategy")
	}
}
