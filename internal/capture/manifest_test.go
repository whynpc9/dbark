package capture

import (
	"bytes"
	"encoding/base64"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/catalog"
	"github.com/whynpc9/dbark/internal/plan"
)

func sample(t *testing.T, keys []int64, width int) (plan.Plan, Manifest) {
	t.Helper()
	budget := 100
	b := partition{table: Table{ID: "a"}, target: int64(width), digest: newDigest("a"), budget: &budget}
	for _, k := range keys {
		if err := b.visit(k, decoded{original: Row{k, nil}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.finish(nil); err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{PlanHash: "plan", Contract: plan.Contract{Rules: plan.Rules, Executable: true, Objects: []plan.Entry{{Object: catalog.Object{StableID: "a"}}},
		Chunking: plan.Chunking{Strategy: "integer_key_ranges", TargetRows: width}}}
	f := Freeze{FormatVersion: 1, Level: "frozen_writes", ServerFingerprint: "server", Database: "db", Description: "freeze-2026",
		FrozenAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), WritesStopped: true, Drained: true, SchemaFrozen: true}
	m := Manifest{FormatVersion: 1, Encoding: Encoding, PlanHash: p.PlanHash, Tables: []Table{b.table}, Epoch: Epoch{
		Evidence: f, EvidenceHash: "30c035100e0886e97b7bb0e093a91ff60842064e15c30d491153a431fd0ef876",
		SourceIdentity: "identity", DriverSHA256: "driver"}}
	return p, m
}

func TestViewProofsAreBoundToCaptureAndApprovedOrder(t *testing.T) {
	p := plan.Plan{Contract: plan.Contract{FormatVersion: plan.ViewVersion, ViewOrder: []string{"a", "b"}}}
	a := ViewProof{ID: "a", Rows: 3, Digest: strings.Repeat("a", 64)}
	b := ViewProof{ID: "b", Digest: strings.Repeat("b", 64)}
	m := Manifest{FormatVersion: FormatVersion, Views: []ViewProof{a, b}}
	approved, err := m.Hash()
	if err != nil || !m.validViews(p) {
		t.Fatal("valid proof including an empty view refused", err)
	}
	for _, proofs := range [][]ViewProof{
		nil, {a}, {b, a}, {a, a},
		{a, {ID: "b", Rows: -1, Digest: b.Digest}},
		{a, {ID: "b", Digest: "bad"}},
	} {
		if (Manifest{Views: proofs}).validViews(p) {
			t.Fatal("accepted invalid view proofs", proofs)
		}
	}
	m.Views[1].Digest = a.Digest
	if next, err := m.Hash(); err != nil || next == approved {
		t.Fatal("changed view result retained approval")
	}
	p.Verification.Views = "compiled"
	if m.validViews(p) || !(Manifest{}).validViews(p) {
		t.Fatal("compiled-only capture admitted result proofs")
	}
}

func TestIntervals(t *testing.T) {
	all := []int64{math.MinInt64, -9007199254740993, -8, -7, -1, 0, 1, 3, 9007199254740993, math.MaxInt64}
	for n := 0; n <= len(all); n++ {
		for width := 1; width <= len(all)+1; width++ {
			keys := all[:n]
			p, m := sample(t, keys, width)
			chunks := m.Tables[0].Chunks
			if err := m.Validate(p); err != nil || len(chunks) != max(1, (n+width-1)/width) {
				t.Fatalf("n=%d width=%d: %v", n, width, err)
			}
			for i, c := range chunks {
				start, end := i*width, min((i+1)*width, n)
				if c.Rows != int64(end-start) || (start == 0) != (c.After == nil) || (end == n) != (c.Through == nil) ||
					start != 0 && *c.After != keys[start-1] || end != n && *c.Through != keys[end-1] {
					t.Fatalf("invalid range %d of %d/%d", i, n, width)
				}
			}
			for _, k := range all {
				coverage := 0
				for _, c := range chunks {
					if (c.After == nil || *c.After < k) && (c.Through == nil || k <= *c.Through) {
						coverage++
					}
				}
				if coverage != 1 {
					t.Fatalf("coverage %d, expected one", coverage)
				}
			}
		}
	}
}

func TestCaptureGoldenAndEnvelope(t *testing.T) {
	// Independently derived from compact JSON and uint64 big-endian row
	// lengths using Python's json and hashlib on the two signed extremes.
	const expected = "654606ce8a5c526100f7b9c1b46e8ef4c90549d4c10693147045c7939b13367b"
	p, m := sample(t, []int64{math.MinInt64, math.MaxInt64}, 1)
	p.Rules, m.Encoding = plan.LegacyRules, LegacyEncoding
	if got, err := m.Hash(); err != nil || got != expected {
		t.Fatalf("capture vector: %s %v", got, err)
	}
	t.Setenv("KEY8", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)))
	key, err := Key("KEY8")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "capture.json")
	h, err := m.Publish(path, p, key)
	if err != nil || h.CaptureHash != expected {
		t.Fatal("failed to publish", err)
	}
	if _, err := m.Publish(path, p, key); err == nil {
		t.Fatal("overwritten")
	}
	if _, err := m.Publish(path+"2", p, key); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	next, err := os.ReadFile(path + "2")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("9223372036854775808")) || bytes.Contains(raw, []byte("freeze-2026")) || bytes.Equal(raw, next) {
		t.Fatal("sensitive data or deterministic envelope")
	}
	if got, err := Read(path, p, expected, key); err != nil || *got.Tables[0].Chunks[0].Through != math.MinInt64 {
		t.Fatal("bad decryption", err)
	}
	t.Setenv("KEY8", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	wrong, _ := Key("KEY8")
	if _, err := Read(path, p, expected, wrong); err == nil {
		t.Fatal("accepted wrong key")
	}
	if _, err := Read(path, p, "changed", key); err == nil {
		t.Fatal("accepted wrong capture hash")
	}
	p.PlanHash = "substitute"
	if _, err := Read(path, p, expected, key); err == nil {
		t.Fatal("accepted different plan")
	}
	p.PlanHash = "plan"
	for _, bad := range [][]byte{bytes.Replace(raw, []byte("identity"), []byte("replaced"), 1), raw[:len(raw)-20]} {
		if err := os.WriteFile(path, bad, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(path, p, expected, key); err == nil {
			t.Fatal("accepted modified envelope")
		}
	}
}

func TestInvalidRangeEvenWithRecomputedIDs(t *testing.T) {
	p, m := sample(t, []int64{1, 2, 3}, 1)
	cs := m.Tables[0].Chunks
	gap := int64(0)
	cs[1].After = &gap
	cs[1].ID, _ = chunkID("a", 1, cs[1])
	if m.Validate(p) == nil {
		t.Fatal("accepted overlapping chunks")
	}
	cs[1].After = cs[0].Through
	cs[1].Through = cs[0].Through
	cs[1].ID, _ = chunkID("a", 1, cs[1])
	if m.Validate(p) == nil {
		t.Fatal("accepted non-increasing range")
	}
}

func TestSpoolApprovalRequiresSealedUnorderedBlocks(t *testing.T) {
	p, m := sample(t, []int64{1, 2}, 1)
	p.FormatVersion = plan.PackageVersion
	p.Policy.NoStableKey = "table_spool"
	p.Chunking.Strategy = "per_table"
	p.Objects[0].Kind = "table"
	p.Objects[0].Spool = true
	m.FormatVersion = packageVersion
	m.Tables[0].SpoolDigest = strings.Repeat("a", 64)
	chunks := m.Tables[0].Chunks
	m.Tables[0].Chunks = nil
	if m.validate(p, true) != nil || m.Validate(p) == nil {
		t.Fatal("initial scan confused with a sealed spool")
	}
	m.Archive = &Archive{ID: strings.Repeat("a", 32), Mode: tablesOnly, Folder: strings.Repeat("b", 64), Root: strings.Repeat("c", 64)}
	m.Tables[0].Chunks = chunks
	if m.Validate(p) == nil {
		t.Fatal("accepted source key bounds for heap")
	}
	for i := range chunks {
		chunks[i].After, chunks[i].Through = nil, nil
		chunks[i].ID, _ = chunkID(m.Tables[0].ID, i, chunks[i])
	}
	if err := m.Validate(p); err != nil {
		t.Fatal(err)
	}
	live := Reader{Plan: p, Epoch: m.Epoch}
	if live.CheckInput(m, "run") == nil {
		t.Fatal("missing spool accepted")
	}
	m.Archive.Folder = "../outside"
	if m.Validate(p) == nil {
		t.Fatal("accepted a manifest-selected path")
	}
	if SeparatePaths("package", "package/child") || !SeparatePaths("package", "package2") {
		t.Fatal("unsafe package overlap")
	}
}

func TestEvidenceMustCoverSealingTime(t *testing.T) {
	p, m := sample(t, nil, 1)
	p.Policy.Consistency = "frozen_writes"
	f := m.Epoch.Evidence
	p.Source.ServerFingerprint, p.Source.Database = f.ServerFingerprint, f.Database
	expires := f.FrozenAt.Add(time.Minute)
	f.ValidUntil = &expires
	if _, err := checkEvidence(f, p, f.FrozenAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []time.Time{f.FrozenAt.Add(-time.Second), expires, expires.Add(time.Hour)} {
		if _, err := checkEvidence(f, p, bad); err == nil {
			t.Fatal("seal outside freeze window")
		}
	}
}
