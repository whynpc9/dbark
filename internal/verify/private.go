package verify

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/load"
)

const (
	fingerprintScheme = "run_hmac_sha256_v1"
	detailsFile       = "verify-details.enc"
)

// Public fingerprints support comparisons within one run. The approval
// hashes and stable object IDs remain available to locate the contract.
func (r Report) public(key []byte) Report {
	mac := func(kind, id, data string) string {
		if data == "" {
			return ""
		}
		h := hmac.New(sha256.New, key)
		h.Write([]byte(kind + "\x00" + id + "\x00" + data))
		return hex.EncodeToString(h.Sum(nil))
	}
	r.Fingerprints = fingerprintScheme
	r.SourceIdentity = mac("source", "", r.SourceIdentity)
	r.TargetIdentity = mac("target", "", r.TargetIdentity)
	r.EpochHash = mac("epoch", "", r.EpochHash)
	r.Tables = slices.Clone(r.Tables)
	for i := range r.Tables {
		t := &r.Tables[i]
		fingerprint := func(kind, data string) string { return mac(kind, t.ID, data) }
		t.SchemaHash = fingerprint("schema", t.SchemaHash)
		t.SourceFingerprint = fingerprint("structure", t.SourceFingerprint)
		shape := &t.TargetShape
		shape.Fingerprint = fingerprint("structure", shape.Fingerprint)
		shape.Members = slices.Clone(shape.Members)
		for j := range shape.Members {
			member := &shape.Members[j]
			member.Expected = fingerprint("member", member.Expected)
			member.Observed = fingerprint("member", member.Observed)
		}
		for _, e := range []**Evidence{&t.Source, &t.Target} {
			if *e != nil {
				copy := **e
				copy.Digest = fingerprint("content", copy.Digest)
				*e = &copy
			}
		}
		t.Differences = slices.Clone(t.Differences)
		for j := range t.Differences {
			d := &t.Differences[j]
			if d.ID != nil {
				d.Fingerprint = fingerprint("bucket", strconv.Itoa(*d.ID))
				d.ID = nil
			}
			// Do not expose the relative ordering of keys or canonical values.
			d.Rows = slices.Clone(d.Rows)
			slices.SortFunc(d.Rows, func(a, b RowDifference) int { return cmp.Compare(a.Fingerprint, b.Fingerprint) })
		}
	}
	return r
}

// Only the encrypted document has a field capable of holding business values.
// Each nonempty side is an entire canonical projection, including NULL markers
// and exact binary payloads. The public report never contains this type.
type DiagnosticValues struct {
	TableID     string `json:"table_id"`
	Fingerprint string `json:"key_fingerprint"`
	Source      []byte `json:"source,omitempty"`
	Target      []byte `json:"target,omitempty"`
}

type Details struct {
	Report
	Values []DiagnosticValues `json:"diagnostic_values,omitempty"`
}

func (r Report) publish(dir, env string, values ...DiagnosticValues) error {
	if len(values) != 0 && (r.Status != "BLOCKED" || r.FormatVersion != FormatVersion) {
		return artifact.ErrInvalid
	}
	key, err := artifact.Secret(env, "report", r.RunID)
	if err != nil {
		return err
	}
	defer clear(key)
	cipher, err := artifact.Encryption(env, "details", r.RunID)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(Details{Report: r, Values: values})
	defer clear(plain)
	if err != nil || len(plain) > 64<<20 {
		return artifact.ErrInvalid
	}
	sealed := cipher.Seal(nil, nil, plain, []byte(r.IdentityHash))
	if err := artifact.Replace(filepath.Join(dir, detailsFile), sealed); err != nil {
		return err
	}
	return artifact.ReplaceJSON(filepath.Join(dir, "verify.json"), r.public(key))
}

// ReadDetails is for authorized local diagnostics. A different run, key,
// identity or truncated artifact must never supply verification evidence.
func ReadDetails(dir, env string, run load.Run) (Report, error) {
	d, err := ReadDiagnostics(dir, env, run)
	return d.Report, err
}

// ReadDiagnostics authenticates the run binding before returning any
// explicitly authorized values. Reverification replaces the entire document.
func ReadDiagnostics(dir, env string, run load.Run) (Details, error) {
	cipher, err := artifact.Encryption(env, "details", run.RunID)
	if err != nil {
		return Details{}, err
	}
	data, err := artifact.ReadPrivate(dir, detailsFile, 64<<20+int64(cipher.Overhead()))
	if err != nil {
		return Details{}, err
	}
	raw, err := cipher.Open(nil, nil, data, []byte(run.IdentityHash))
	defer clear(raw)
	var report Details
	if err != nil || artifact.Decode(raw, &report) != nil || report.RunID != run.RunID ||
		report.IdentityHash != run.IdentityHash || report.Fingerprints != "" ||
		report.FormatVersion != FormatVersion && (report.FormatVersion != fingerprintVersion || report.Values != nil) {
		return Details{}, artifact.ErrInvalid
	}
	return report, nil
}
