package load

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/plan"
)

func TestGenerationJournalAnchorsEachPhysicalReplacement(t *testing.T) {
	dir, r, b := boundRun(t)
	if err := r.save(dir, "LOADING"); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(dir, "recovery.json"))
	if err != nil {
		t.Fatal(err)
	}
	first := b.Tables[0]
	second := Generation{TableID: first.TableID, Number: 2, PhysicalID: 81}
	third := Generation{TableID: first.TableID, Number: 3, PhysicalID: 62}
	if _, err := b.ReplaceGeneration(dir, first, third); err == nil {
		t.Fatal("skipped a generation")
	}
	current, err := b.ReplaceGeneration(dir, first, second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReplaceGeneration(dir, first, second); err == nil {
		t.Fatal("replaced a stale journal")
	}
	if _, err := current.ReplaceGeneration(dir, second, Generation{TableID: first.TableID, Number: 3, PhysicalID: first.PhysicalID}); err == nil {
		t.Fatal("reused a previous object")
	}
	if _, err := current.ReplaceGeneration(dir, second, third); err != nil {
		t.Fatal(err)
	}
	reopened, err := ReadResumeBinding(dir)
	if err != nil || !slices.Equal(reopened.Tables, []Generation{third}) || !slices.Equal(reopened.Retired, []Generation{first, second}) || reopened.originalHash() != b.Hash {
		t.Fatal("lost physical lineage", err)
	}
	if _, state, err := reopened.cache(dir); err != nil || state != "stale" {
		t.Fatal("did not recognize the previous cache", state, err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "recovery.json"))
	if err != nil || !bytes.Equal(base, after) {
		t.Fatal("changed the original recovery binding")
	}
	reopened.Retired[0].PhysicalID++
	reopened.Hash, _ = reopened.hash()
	if err := artifact.ReplaceJSON(filepath.Join(dir, generationFile), reopened); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBinding(dir); err == nil {
		t.Fatal("accepted a replacement descended from a different object")
	}
	if err := os.WriteFile(filepath.Join(dir, generationFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadResumeBinding(dir); err == nil {
		t.Fatal("silently reverted a broken journal")
	}
}

func TestBatchReceiptsCannotSkipOrCrossGenerations(t *testing.T) {
	_, r, b := boundRun(t)
	g := b.Tables[0]
	tbl := capture.Table{ID: g.TableID, Rows: 4, Whole: &capture.Whole{Strategy: "table_generation", Digest: artifact.SHA256([]byte("source"))}}
	work := func(g Generation, n int, rows int64) Work {
		t.Helper()
		w, err := r.Work(plan.Entry{}, g, capture.Chunk{ID: g.BatchID(n), Rows: rows, Digest: artifact.SHA256([]byte("duplicate"))})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	var proof Batches
	if proof.Add(work(g, 1, 2)) == nil || proof.Add(work(g, 0, 2)) != nil || proof.Add(work(g, 0, 2)) == nil {
		t.Fatal("accepted a missing or repeated receipt")
	}
	if _, err := proof.ManifestHash(tbl); err == nil {
		t.Fatal("accepted incomplete prefix")
	}
	if err := proof.Add(work(g, 1, 2)); err != nil {
		t.Fatal(err)
	}
	first, err := proof.ManifestHash(tbl)
	if err != nil {
		t.Fatal(err)
	}
	next := g
	next.Number++
	next.PhysicalID++
	var other Batches
	if g.BatchID(0) == next.BatchID(0) || other.Add(work(next, 0, 2)) != nil || other.Add(work(next, 1, 2)) != nil {
		t.Fatal("invalid independent replacement")
	}
	second, err := other.ManifestHash(tbl)
	if err != nil || first == second {
		t.Fatal("reused the previous table receipt")
	}
	var empty Batches
	tbl.Rows = 0
	if _, err := empty.ManifestHash(tbl); err == nil {
		t.Fatal("missing explicit EOF on empty table")
	}
	if err := empty.Add(work(g, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := empty.ManifestHash(tbl); err != nil {
		t.Fatal(err)
	}
}
