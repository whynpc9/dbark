package verify

import (
	"bytes"
	"cmp"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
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
	if len(values) != 0 && (r.Status != "BLOCKED" || r.FormatVersion < valueVersion) {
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
	return decodeDetails(cipher, data, run)
}

func decodeDetails(cipher cipher.AEAD, data []byte, run load.Run) (Details, error) {
	raw, err := cipher.Open(nil, nil, data, []byte(run.IdentityHash))
	defer clear(raw)
	var report Details
	if err != nil || artifact.Decode(raw, &report) != nil || report.RunID != run.RunID ||
		report.IdentityHash != run.IdentityHash || report.Fingerprints != "" ||
		(report.FormatVersion == PrereqVersion) != (report.Prerequisites != nil) || report.FormatVersion < FormatVersion && report.Programmability != nil ||
		report.FormatVersion != PrereqVersion && report.FormatVersion != FormatVersion && report.FormatVersion != viewVersion && report.FormatVersion != valueVersion && (report.FormatVersion != fingerprintVersion || report.Values != nil) {
		return Details{}, artifact.ErrInvalid
	}
	return report, nil
}

// DetailsFile is the only optional run file eligible for cleanup. Never
// accept a caller-supplied path or delete a package, proof or recovery file.
type DetailsFile struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	info   os.FileInfo
}

// ReviewDetails requires both a successfully completed check and its
// matching public report. An interrupted publication is not disposable.
func ReviewDetails(root *os.Root, env string, run load.Run) (DetailsFile, error) {
	var f DetailsFile
	if run.Status != "READY_FOR_CUTOVER" && run.Status != "SAMPLED" {
		return f, artifact.ErrInvalid
	}
	info, err := root.Lstat(detailsFile)
	if err != nil {
		return f, err
	}
	aead, err := artifact.Encryption(env, "details", run.RunID)
	if err != nil {
		return f, err
	}
	data, err := artifact.ReadPrivateAt(root, detailsFile, 64<<20+int64(aead.Overhead()))
	if err != nil {
		return f, err
	}
	d, err := decodeDetails(aead, data, run)
	if err != nil || d.Status != run.Status || d.PlanHash != run.PlanHash || d.CaptureHash != run.CaptureHash {
		return f, artifact.ErrInvalid
	}
	key, err := artifact.Secret(env, "report", run.RunID)
	if err != nil {
		return f, err
	}
	defer clear(key)
	expected, err := json.MarshalIndent(d.Report.public(key), "", "  ")
	if err != nil {
		return f, err
	}
	report, err := artifact.ReadPrivateAt(root, "verify.json", 64<<20)
	if err != nil || !bytes.Equal(report, append(expected, '\n')) {
		return f, artifact.ErrInvalid
	}
	return DetailsFile{detailsFile, int64(len(data)), artifact.SHA256(data), info}, nil
}

func (f DetailsFile) Remove(root *os.Root, env string, run load.Run) error {
	current, err := ReviewDetails(root, env, run)
	if err != nil || current.SHA256 != f.SHA256 || !os.SameFile(f.info, current.info) {
		return artifact.ErrInvalid
	}
	info, err := root.Lstat(detailsFile)
	if err != nil || !os.SameFile(info, current.info) {
		return artifact.ErrInvalid
	}
	if err := root.Remove(detailsFile); err != nil {
		return err
	}
	return artifact.SyncDirectory(root)
}
