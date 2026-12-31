package main_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/testkit"
)

func TestSourceFixtures(t *testing.T) {
	if os.Getenv("DBARK_INTEGRATION") != "1" {
		t.Skip("run make integration to start disposable databases")
	}
	bin := testkit.Build(t, "adapter-probe")
	for _, kind := range []string{"sqlserver", "postgresql"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			db := testkit.StartDatabase(t, kind)
			db.SQL(t, "CREATE TABLE dbark_fixture (id int PRIMARY KEY); INSERT INTO dbark_fixture VALUES (41);")
			if got := db.SQL(t, "SELECT id + 1 FROM dbark_fixture;"); got != "42" {
				t.Fatalf("native readback: %q", got)
			}
			// The process has no right to read our control table. Only the
			// native client used for fixture setup gets administrator access.
			password := "Probe-7!" + rand.Text()
			if kind == "sqlserver" {
				db.SQL(t, "CREATE LOGIN dbark_reader WITH PASSWORD = '"+password+"';")
				db.SQL(t, `GRANT VIEW SERVER PERFORMANCE STATE TO dbark_reader;
					CREATE USER dbark_reader FOR LOGIN dbark_reader;
					DENY SELECT ON dbo.dbark_fixture TO dbark_reader;`)
			} else {
				db.SQL(t, "CREATE ROLE dbark_reader LOGIN PASSWORD '"+password+"';")
			}
			root := os.Getenv("DBARK_SOURCE_EVIDENCE")
			if root == "" {
				root = t.TempDir()
			}
			dir := filepath.Join(root, kind)
			env := []string{"DBARK_PROBE_DSN=" + db.DSN("dbark_reader", password)}
			r := bin.RunEnv(t, env, "--source", kind, "--dsn-env", "DBARK_PROBE_DSN", "--ca-file", db.CAFile, "--out", dir)
			p, _ := readReport(t, dir, r, db, password)
			if r.Code != 0 {
				for key, c := range p.Capabilities {
					if c.State == profile.Unsupported || (c.State == profile.Unverified && c.Limitation != "outside this source contract") {
						t.Logf("%s: %s (%s)", key, c.State, c.Limitation)
					}
				}
				t.Fatalf("source contract exit %d: %s", r.Code, r.Stderr)
			}
			if p.Environment.Adapter != kind || p.Environment.ProductVersion == "unverified" || p.Environment.Mode == "unverified" ||
				p.Environment.CGO != "0" || len(p.Environment.Driver.SHA256) != 64 {
				t.Fatal("incomplete profile identity")
			}
			temporal := "instant"
			if kind == "sqlserver" {
				temporal = "datetime_offset"
			}
			for _, key := range []string{"tls_verify", "authentication", "session_reconnect", "query_timeout", "cancel_semantics", "exact_decimal", "unicode", "empty_string", "binary", "empty_binary", "null", "uuid", "local_timestamp", temporal, "row_ownership", "stream_error"} {
				if c := p.Capabilities[key]; c.State != profile.Supported || c.Provenance != "tested" || c.Limitation == "" {
					t.Errorf("missing tested capability %s", key)
				}
			}
			if p.Capabilities["max_verified_value_bytes"].VerifiedBytes != 8<<20 ||
				p.Capabilities["max_verified_row_bytes"].VerifiedBytes != 16<<20 ||
				p.Capabilities["lob_streaming"].State != profile.Unverified {
				t.Fatal("invalid resource claims")
			}

			// These negative login tests are isolated to fresh containers.
			// Never submit a deliberately incorrect password to a DBA's server.
			untrusted, mismatch := db, db
			untrusted.CAFile = ""
			mismatch.Address = strings.Replace(db.Address, "127.0.0.1", "localhost", 1)
			for _, bad := range []struct {
				name                  string
				target                testkit.Database
				credential, tls, auth string
			}{
				{"untrusted CA", untrusted, password, "certificate verification failed", "not reached"},
				{"hostname mismatch", mismatch, password, "certificate verification failed", "not reached"},
				{"incorrect password", db, password + "bad", "not reached", "login rejected"},
			} {
				t.Run(bad.name, func(t *testing.T) {
					args := []string{"--source", kind, "--dsn-env", "DBARK_PROBE_DSN"}
					if bad.target.CAFile != "" {
						args = append(args, "--ca-file", bad.target.CAFile)
					}
					out := filepath.Join(t.TempDir(), "blocked")
					args = append(args, "--out", out)
					got := bin.RunEnv(t, []string{"DBARK_PROBE_DSN=" + bad.target.DSN("dbark_reader", bad.credential)}, args...)
					blocked, evidence := readReport(t, out, got, bad.target, password)
					if got.Code != 3 || blocked.Capabilities["authentication"].State != profile.Unverified ||
						blocked.Capabilities["tls_verify"].State != profile.Unverified ||
						blocked.Capabilities["exact_decimal"].State != profile.Unverified {
						t.Fatal("failed connection should leave capabilities unverified")
					}
					tls, auth := evidence.Observations["tls_verify"], evidence.Observations["authentication"]
					if tls != bad.tls || auth != bad.auth {
						t.Errorf("unexpected diagnosis: tls_verify=%q, authentication=%q", tls, auth)
					}
				})
			}
		})
	}
}

func readReport(t *testing.T, dir string, result testkit.Output, db testkit.Database, password string, extra ...string) (profile.Profile, profile.Evidence) {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("missing %s (exit %d): %v, %s", name, result.Code, err, result.Stderr)
		}
		return b
	}
	document, evidence := read("profile.json"), read("evidence.json")
	all := result.Stdout + result.Stderr + string(document) + string(evidence)
	secrets := []string{db.Password, password, db.Address, "dbark_reader", "dbark_fixture", "1234567890123456789", "00112233-4455", "中文🧪"}
	for _, secret := range append(secrets, extra...) {
		if strings.Contains(all, secret) {
			t.Fatal("sensitive output")
		}
	}
	var p profile.Profile
	var e profile.Evidence
	var summary struct {
		ID    string `json:"profile_id"`
		Ready *bool  `json:"ready_for_cutover"`
	}
	sum := sha256.Sum256(evidence)
	if json.Unmarshal(document, &p) != nil || json.Unmarshal(evidence, &e) != nil || json.Unmarshal([]byte(result.Stdout), &summary) != nil ||
		p.FormatVersion != 1 || len(p.ID) != 64 || summary.ID != p.ID || summary.Ready == nil || *summary.Ready ||
		p.EvidenceFile != "evidence.json" || p.EvidenceSHA256 != hex.EncodeToString(sum[:]) ||
		len(p.EnvironmentFingerprint) != 64 || p.EnvironmentFingerprint != e.EnvironmentFingerprint || len(e.ExecutableSHA256) != 64 {
		t.Fatal("profile, summary or evidence binding invalid")
	}
	for key, c := range p.Capabilities {
		if e.Observations[key] == "" || c.Limitation == "" || (c.Provenance != "tested" && c.Provenance != "documented") {
			t.Errorf("missing provenance or limitations: %s", key)
		}
	}
	return p, e
}

func TestInvalidProbeUsage(t *testing.T) {
	bin := testkit.Build(t, "adapter-probe")
	dir := filepath.Join(t.TempDir(), "profile")
	const secret = "postgres://user:DO_NOT_ECHO@localhost/db?sslmode=disable"
	env := []string{"BAD_SOURCE=" + secret}
	for _, flags := range [][]string{
		{"--dsn", secret},
		{"--dsn-env", secret},
		{"--dsn-env", "BAD_SOURCE"},
		{"--dsn-env", "BAD_SOURCE", "--dsn-file", "ignored"},
		{"--dsn-env", "BAD_SOURCE", "--value-bytes", "0"},
		{"--dsn-env", "BAD_SOURCE", "--value-bytes", "16777217"},
	} {
		args := append([]string{"--source", "postgresql", "--out", dir}, flags...)
		r := bin.RunEnv(t, env, args...)
		if r.Code != 2 || r.Stdout != "" || r.Stderr == "" || strings.Contains(r.Stderr, "DO_NOT_ECHO") {
			t.Fatal("expected a sanitized usage error")
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("invalid usage created a profile")
		}
	}
}
