package pilot

import (
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
)

func TestPublicationRequiresEvidence(t *testing.T) {
	sum := strings.Repeat("a", 64)
	fixture := func() Record {
		db := Endpoint{Adapter: "source", Version: "16", Mode: "normal", ProfileID: sum,
			Driver: profile.Driver{Module: "driver", Version: "1.0", SHA256: sum}}
		dst := db
		dst.Adapter = "target"
		return Record{
			Source: db, Target: dst,
			Client:    Client{GoVersion: "go1.27.4", OS: "linux", Arch: "amd64", CGO: "0", Binary: sum, Faults: strings.Repeat("b", 64)},
			Protocols: map[string]int{"config": 1, "cli": 1, "inventory": 5, "plan": 10, "capture": 6, "canonical": 2, "package": 1, "run": 1, "recovery": 3, "verify": 8},
			Encoding:  "canonical", Mapping: "rules", Seed: 2401, Inputs: map[string]string{"setup.sql": sum},
			Inventory: sum, Plan: sum, Capture: sum, Verification: sum, Evidence: "immutable_source",
			Proof: "independent_scan", Mode: "sorted_row_digest_multiset",
			Observed: 3, Approved: 2, Outside: 1, Tables: map[string]int64{"t": 1}, Views: map[string]int64{"v": 1},
			Constraints: "validated", Identity: "validated", Sequence: "validated", Conclusion: "passed", Ready: true, Handoff: "WRITES_OPEN",
		}
	}
	if err := fixture().Validate("source", "target"); err != nil {
		t.Fatal(err)
	}
	pg := fixture()
	pg.Source.Adapter, pg.Target.Adapter = "postgresql", "kingbasees"
	pg.Evidence, pg.Identity = "frozen_writes", "not_applicable"
	if err := pg.Validate("postgresql", "kingbasees"); err != nil {
		t.Fatal(err)
	}
	pg.Identity = "validated"
	if pg.Validate("postgresql", "kingbasees") == nil {
		t.Fatal("reported identity verification on a sequence-only pilot")
	}
	for name, change := range map[string]func(*Record){
		"route":         func(r *Record) { r.Target = r.Source },
		"untested_mode": func(r *Record) { r.Source.Mode = "unverified" },
		"driver":        func(r *Record) { r.Source.Driver.SHA256 = "" },
		"protocol":      func(r *Record) { delete(r.Protocols, "capture") },
		"build":         func(r *Record) { r.Client.Binary = r.Client.Faults },
		"inputs":        func(r *Record) { r.Inputs = nil },
		"approval":      func(r *Record) { r.Plan = strings.Repeat("z", 64) },
		"coverage":      func(r *Record) { r.Outside = 0 },
		"counts":        func(r *Record) { r.Tables["t"] = -1 },
		"views":         func(r *Record) { r.Views = nil },
		"proof":         func(r *Record) { r.Proof = "unverified" },
		"constraints":   func(r *Record) { r.Constraints = "failed" },
		"identity":      func(r *Record) { r.Identity = "not_applicable" },
		"sequence":      func(r *Record) { r.Sequence = "unverified" },
		"sample":        func(r *Record) { r.Conclusion = "sampled" },
		"unknown":       func(r *Record) { r.Unknown = 1 },
		"handoff":       func(r *Record) { r.Handoff = "READY_FOR_CUTOVER" },
	} {
		r := fixture()
		change(&r)
		if r.Validate("source", "target") == nil {
			t.Errorf("accepted invalid %s", name)
		}
	}
}
