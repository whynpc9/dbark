package verify

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/capture"
	"github.com/whynpc9/dbark/internal/load"
	"github.com/whynpc9/dbark/internal/plan"
)

func TestPrivateDifferencesAndRunFingerprints(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const env = "DBARK_PRIVATE_TEST"
	t.Setenv(env, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{12}, 32)))
	run := load.Run{Identity: load.Identity{RunID: "first"}, IdentityHash: "binding"}
	raw := newReport(run, plan.Plan{}, capture.Manifest{})
	bucket := 0
	digest := strings.Repeat("1", 64)
	raw.Tables = []Table{{ID: "id", Problems: []string{}, SchemaHash: digest, Source: &Evidence{Digest: digest}, Target: &Evidence{Digest: digest}, Differences: []Difference{{ID: &bucket, SourceRows: 1, TargetRows: 2}}}}
	if err := raw.publish(dir, env); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "verify.json"))
	var pub Report
	if err != nil || bytes.Contains(data, []byte(digest)) || bytes.Contains(data, []byte("bucket_id")) || artifact.Decode(data, &pub) != nil ||
		pub.Fingerprints != fingerprintScheme || len(pub.Tables[0].Differences[0].Fingerprint) != 64 || pub.Tables[0].Source.Digest != pub.Tables[0].Target.Digest {
		t.Fatal("unsafe or inconsistent public evidence", err)
	}
	first, err := ReadDetails(dir, env, run)
	if err != nil || first.Tables[0].Source.Digest != digest || *first.Tables[0].Differences[0].ID != 0 || raw.Tables[0].Source.Digest != digest {
		t.Fatal("private evidence was changed", err)
	}
	other, err := artifact.Secret(env, "report", "other")
	if err != nil || raw.public(other).Tables[0].Source.Digest == pub.Tables[0].Source.Digest {
		t.Fatal("cross-run linkable digest")
	}
	path := filepath.Join(dir, detailsFile)
	sealed, err := os.ReadFile(path)
	if err != nil || bytes.Contains(sealed, []byte(digest)) {
		t.Fatal("unencrypted details", err)
	}
	sealed[len(sealed)-1] ^= 1
	if os.WriteFile(path, sealed, 0600) != nil {
		t.Fatal("could not overwrite test data")
	}
	if _, err := ReadDetails(dir, env, run); err == nil {
		t.Fatal("accepted modified differences")
	}
}

func TestRestrictedValuesAreNotPublicAndReplaceVersionSix(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const env = "DBARK_DIAGNOSTIC_TEST"
	key := func(b byte) { t.Setenv(env, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))) }
	key(1)
	run := load.Run{Identity: load.Identity{RunID: "bound-run"}, IdentityHash: "identity"}
	r := newReport(run, plan.Plan{}, capture.Manifest{})
	r.FormatVersion = 6
	if err := r.publish(dir, env); err != nil {
		t.Fatal(err)
	}
	if old, err := ReadDiagnostics(dir, env, run); err != nil || old.Values != nil || old.FormatVersion != 6 {
		t.Fatal("cannot reverify v6 report", err)
	}
	r.FormatVersion = FormatVersion
	r.Status = "BLOCKED"
	secret := []byte("private value never in the public report")
	v := DiagnosticValues{TableID: "table", Fingerprint: strings.Repeat("f", 64), Target: secret}
	bucket := 0
	r.Tables = []Table{{ID: "table", Problems: []string{}, Differences: []Difference{{ID: &bucket, Rows: []RowDifference{{Fingerprint: "b"}, {Fingerprint: "a"}}}}}}
	if err := r.publish(dir, env, v); err != nil {
		t.Fatal(err)
	}
	doc, err := artifact.ReadPrivate(dir, "verify.json", 1<<20)
	var public Report
	if err != nil || bytes.Contains(doc, secret) || bytes.Contains(doc, []byte(base64.StdEncoding.EncodeToString(secret))) || bytes.Contains(doc, []byte("diagnostic_values")) ||
		artifact.Decode(doc, &public) != nil || public.Tables[0].Differences[0].Rows[0].Fingerprint != "a" || r.Tables[0].Differences[0].Rows[0].Fingerprint != "b" {
		t.Fatal("public report leaked value or key order")
	}
	key(2)
	if d, err := ReadDiagnostics(dir, env, run); err == nil || d.Values != nil {
		t.Fatal("wrong key revealed data")
	}
	key(1)
	other := run
	other.IdentityHash = "another"
	if d, err := ReadDiagnostics(dir, env, other); err == nil || d.Values != nil {
		t.Fatal("wrong run binding revealed data")
	}
	if d, err := ReadDiagnostics(dir, env, run); err != nil || len(d.Values) != 1 || !bytes.Equal(d.Values[0].Target, secret) {
		t.Fatal("authorized value not found")
	}
	if err := r.publish(dir, env); err != nil {
		t.Fatal(err)
	}
	if d, err := ReadDiagnostics(dir, env, run); err != nil || d.Values != nil {
		t.Fatal("previous authorization persisted")
	}
}
