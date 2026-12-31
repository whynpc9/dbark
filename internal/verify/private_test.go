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
