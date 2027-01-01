// Package pilot defines the public part of an acceptance run. Never embed
// configs, connection strings, query text, row values or raw test output.
package pilot

import (
	"encoding/hex"
	"errors"
	"slices"

	"github.com/whynpc9/dbark/internal/profile"
)

type Endpoint struct {
	Adapter   string         `json:"adapter"`
	Version   string         `json:"product_version"`
	Mode      string         `json:"mode"`
	Driver    profile.Driver `json:"driver"`
	ProfileID string         `json:"profile_id"`
}

type Client struct {
	GoVersion string `json:"go_version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	CGO       string `json:"cgo_enabled"`
	Binary    string `json:"executable_sha256"`
	Faults    string `json:"fault_injection_executable_sha256"`
}

// Both count maps contain fixture labels, never live customer identifiers.
// Ready records the verification barrier before the handoff test.
type Record struct {
	Source       Endpoint          `json:"source"`
	Target       Endpoint          `json:"target"`
	Client       Client            `json:"client"`
	Protocols    map[string]int    `json:"protocols"`
	Encoding     string            `json:"encoding"`
	Mapping      string            `json:"mapping"`
	Seed         int               `json:"seed"`
	Inputs       map[string]string `json:"fixture_sha256"`
	Inventory    string            `json:"inventory_hash"`
	Plan         string            `json:"plan_hash"`
	Capture      string            `json:"capture_hash"`
	Verification string            `json:"verification_report_sha256"`
	Evidence     string            `json:"source_evidence"`
	Proof        string            `json:"source_proof"`
	Mode         string            `json:"content_mode"`
	Observed     int               `json:"checklist_matched"`
	Approved     int               `json:"approved_objects"`
	Outside      int               `json:"outside_selected_schemas"`
	Tables       map[string]int64  `json:"matched_table_rows"`
	Views        map[string]int64  `json:"result_validated_view_rows"`
	Constraints  string            `json:"constraints"`
	Identity     string            `json:"identity"`
	Sequence     string            `json:"sequence"`
	Changes      []string          `json:"approved_changes"`
	Unknown      int               `json:"unknown_chunks"`
	Conclusion   string            `json:"full_verification"`
	Ready        bool              `json:"ready_for_cutover"`
	Handoff      string            `json:"post_handoff_status"`
	Unverified   []string          `json:"environment_unverified"`
	Pending      []string          `json:"application_cutover_pending"`
}

func digest(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 64 && err == nil
}

// Check the common evidence envelope again at publication time. Route
// tests check the contents against the actual database and fixture oracles.
func (r Record) Validate(source, target string) error {
	if r.Source.Adapter != source || r.Target.Adapter != target || r.Client.OS == "" || r.Client.Arch == "" ||
		r.Client.GoVersion == "" || r.Client.CGO != "0" || r.Client.Binary == r.Client.Faults {
		return errors.New("incorrect route or client")
	}
	for _, db := range []Endpoint{r.Source, r.Target} {
		if db.Version == "" || db.Version == "unverified" || db.Mode == "" || db.Mode == "unverified" || db.Driver.Module == "" || db.Driver.Version == "" ||
			!digest(db.Driver.SHA256) || !digest(db.ProfileID) {
			return errors.New("missing database or driver evidence")
		}
	}
	for _, name := range []string{"config", "cli", "inventory", "plan", "capture", "canonical", "package", "run", "recovery", "verify"} {
		if r.Protocols[name] < 1 {
			return errors.New("missing protocol version")
		}
	}
	for _, sum := range []string{r.Inventory, r.Plan, r.Capture, r.Verification, r.Client.Binary, r.Client.Faults} {
		if !digest(sum) {
			return errors.New("missing approval or build hash")
		}
	}
	for _, counts := range []map[string]int64{r.Tables, r.Views} {
		for label, rows := range counts {
			if label == "" || rows < 0 {
				return errors.New("invalid fixture count")
			}
		}
	}
	for name, sum := range r.Inputs {
		if name == "" || !digest(sum) {
			return errors.New("missing fixture hash")
		}
	}
	identity, sequence := "validated", "validated"
	if source == "postgresql" || target == "kingbasees" {
		// SERIAL and explicit nextval defaults use the sequence proof.
		// No identity column is included in this route's pilot.
		identity = "not_applicable"
	}
	if target == "oceanbase_mysql" {
		// The pilot uses application-supplied keys. The refusal matrix
		// covers both identity and sequence continuation separately.
		identity, sequence = "not_applicable", "not_applicable"
	}
	if len(r.Inputs) == 0 || r.Seed == 0 || r.Encoding == "" || r.Mapping == "" || !slices.Contains([]string{"immutable_source", "frozen_writes"}, r.Evidence) ||
		r.Proof != "independent_scan" || r.Mode != "sorted_row_digest_multiset" || r.Observed != r.Approved+r.Outside || r.Outside < 0 ||
		r.Approved < len(r.Tables)+len(r.Views) || len(r.Tables) == 0 || len(r.Views) == 0 ||
		r.Constraints != "validated" || r.Identity != identity || r.Sequence != sequence ||
		!slices.Contains([]string{"passed", "passed_with_approved_changes"}, r.Conclusion) ||
		!r.Ready || r.Unknown != 0 || r.Handoff != "WRITES_OPEN" {
		return errors.New("incomplete pilot verification")
	}
	return nil
}
