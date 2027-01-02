package review

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
)

func binding() Binding {
	h := artifact.SHA256([]byte("sample"))
	return Binding{FormatVersion: Version, RunID: "run1", StableID: h, PlanHash: h, ObjectDigest: h, SourceDefHash: h,
		TargetSQLHash: h, DispositionHash: h, TestSuiteHash: h, TestResultHash: h, ContextVersion: 1, ContextHash: h,
		CatalogVersion: CatalogVersion, ProfileHash: h, EvidenceHash: h, ApprovedDifferences: []string{},
		VerificationMode: "tested", ItemApprovals: []string{}}
}

func TestEveryApprovalInputIsAuthenticated(t *testing.T) {
	b := binding()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Sign(b, "reviewer", Signed, key)
	if err != nil {
		t.Fatal(err)
	}
	trust := Trust{Signers: []string{r.SignerID()}}
	if trust.Verify(r, b) != nil || (Trust{}).Verify(r, b) == nil {
		t.Fatal("missing or untrusted signature admitted")
	}
	for i := range reflect.TypeFor[Binding]().NumField() {
		mut := binding()
		field := reflect.ValueOf(&mut).Elem().Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString(artifact.SHA256([]byte("other")))
		case reflect.Int:
			field.SetInt(field.Int() + 1)
		case reflect.Slice:
			field.Set(reflect.ValueOf([]string{"unreviewed"}))
		default:
			t.Fatal("new field needs a test")
		}
		x := r
		x.Binding = mut
		if trust.Verify(r, mut) == nil || trust.Verify(x, mut) == nil {
			t.Errorf("not bound: %s", reflect.TypeFor[Binding]().Field(i).Name)
		}
	}
	for _, edit := range []func(*Record){
		func(x *Record) { x.Approver = "someone else" },
		func(x *Record) { x.Method = Interactive },
		func(x *Record) { x.At = x.At.Add(1) },
		func(x *Record) { x.Signature = nil },
		func(x *Record) { x.PublicKey = []byte("short") },
	} {
		x := r
		edit(&x)
		if x.Check(b) == nil {
			t.Fatal("accepted modified decision")
		}
	}
	raw, _ := json.Marshal(r)
	if artifact.Decode(append(raw[:len(raw)-1], []byte(`,"allow":true}`)...), &Record{}) == nil {
		t.Fatal("unknown decision field accepted")
	}
}

func TestTerminalApprovalIsIndependentOfSignerList(t *testing.T) {
	b := binding()
	t.Setenv("TEST_OPERATOR_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	key, err := TerminalKey("TEST_OPERATOR_KEY", b.RunID)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Sign(b, "human", Interactive, key)
	if err != nil {
		t.Fatal(err)
	}
	trust := Trust{KeyEnv: "TEST_OPERATOR_KEY", Signers: []string{r.SignerID()}}
	if trust.Verify(r, b) != nil {
		t.Fatal("confirmation rejected")
	}
	t.Setenv("TEST_OPERATOR_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 32))))
	if trust.Verify(r, b) == nil {
		t.Fatal("wrong operator key accepted")
	}
}

func TestSigningFileMustBePrivateAndOutsideProg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix mode and link checks")
	}
	prog := t.TempDir()
	if err := os.Chmod(prog, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := artifact.PrivateRoot(prog, false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	other := t.TempDir()
	if err := os.Chmod(other, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(other, "seed")
	data := []byte(base64.StdEncoding.EncodeToString(make([]byte, 32)) + "\n")
	put := func(file string, data []byte) {
		t.Helper()
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(file string, ok bool) {
		t.Helper()
		got, err := ReadKey(file, root)
		if (err == nil) != ok || ok && len(got) != ed25519.PrivateKeySize {
			t.Fatal("unexpected key admission", ok)
		}
	}
	put(path, data)
	check(path, true)
	check("seed", false)
	inside := filepath.Join(prog, "nested")
	if err := os.Mkdir(inside, 0700); err != nil {
		t.Fatal(err)
	}
	put(filepath.Join(inside, "seed"), data)
	check(filepath.Join(inside, "seed"), false)
	for _, mode := range []os.FileMode{0644, 0660, 0700} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		check(path, false)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]byte{nil, []byte("abc"), append(append([]byte{}, data...), data...), []byte(strings.Repeat("A", 44))} {
		put(path, invalid)
		check(path, false)
	}
	put(path, data)
	if err := os.Symlink(path, path+".sym"); err != nil {
		t.Fatal(err)
	}
	check(path+".sym", false)
	if err := os.Symlink(other, filepath.Join(prog, "alias")); err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(prog, "alias", "seed"), false)
	if err := os.Link(path, filepath.Join(prog, "link")); err != nil {
		t.Fatal(err)
	}
	check(path, false)
}

func TestAuditAndDisposition(t *testing.T) {
	good := []byte(`{"format_version":1,"agent":"a","model":"m","skill_version":"1","iterations":2}`)
	a := SelfReport([]byte("\n\x1b[0m\n```\n# fake"), good)
	if a.Format != "valid" || a.Origin != "self_reported" || a.Provenance.Iterations != 2 ||
		a.NotesHash != artifact.SHA256([]byte(a.Notes)) || a.ProvenanceHash != artifact.SHA256(good) {
		t.Fatal("missing audit fields")
	}
	if SelfReport(nil, []byte(`{"approved":true}`)).Format != "invalid" || SelfReport(nil, nil).Format != "absent" {
		t.Fatal("invalid report accepted")
	}
	d := Document{Audit: a, Binding: binding(), Source: "\n````\n<script>", Target: "abc"}
	if err := d.Summarize(); err != nil {
		t.Fatal(err)
	}
	before := d.ReviewHash
	md := string(d.markdown())
	if !strings.Contains(md, "`````\n\n````") || strings.Contains(md, "\x1b") {
		t.Fatal("unsafe markdown")
	}
	d.Audit = SelfReport(nil, nil)
	if d.Summarize() != nil || d.ReviewHash != before {
		t.Fatal("self-report affected binding")
	}
	for _, raw := range []string{`{}`, `{"format_version":1,"strategy":"exclude","differences":[]}`,
		`{"format_version":1,"strategy":"translate","differences":["x"]}`,
		`{"format_version":1,"strategy":"translate","differences":[],"strategy":"translate"}`} {
		if _, err := ParseDisposition([]byte(raw)); err == nil {
			t.Errorf("unsupported disposition %q", raw)
		}
	}
	for _, raw := range [][]byte{nil, []byte(`{"format_version":1,"strategy":"reimplement","differences":[]}`)} {
		if _, err := ParseDisposition(raw); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVerificationModeAndRebuildAreAuthenticated(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b := binding()
	b.ItemApprovals = []string{artifact.SHA256([]byte("decision"))}
	b.ApprovedDifferences = []string{"novel"}
	x := Rebuild{ReviewHash: b.EvidenceHash, Dependencies: b.ProfileHash, TestDependencies: b.PlanHash}
	r, err := SignReplay(b, &x, "operator", Signed, key)
	if err != nil || r.Check(b) != nil {
		t.Fatal("valid replay rejected")
	}
	for _, mutate := range []func(*Rebuild){
		func(v *Rebuild) { v.ReviewHash = b.ItemApprovals[0] },
		func(v *Rebuild) { v.Dependencies = b.ItemApprovals[0] },
		func(v *Rebuild) { v.TestDependencies = b.ItemApprovals[0] },
	} {
		changed := x
		mutate(&changed)
		r.Rebuild = &changed
		if r.Check(b) == nil {
			t.Fatal("altered original evidence admitted")
		}
	}
	r.Rebuild = nil
	if r.Check(b) == nil {
		t.Fatal("removed original evidence admitted")
	}
	b.VerificationMode = "compiled_only"
	b.Warning = "未经差分测试"
	b.ApprovedDifferences = []string{}
	b.TestSuiteHash, b.TestResultHash = "", ""
	if r, err = Sign(b, "operator", Signed, key); err != nil || r.Check(b) != nil {
		t.Fatal("explicit untested decision rejected")
	}
	if _, err := SignReplay(b, &x, "operator", Signed, key); err == nil {
		t.Fatal("rebuild cannot be asserted without a test")
	}
	for _, mutate := range []func(*Binding){
		func(m *Binding) { m.Warning = "" },
		func(m *Binding) { m.TestResultHash = b.TargetSQLHash },
		func(m *Binding) { m.TestSuiteHash = b.TargetSQLHash },
		func(m *Binding) { m.ApprovedDifferences = []string{"novel"} },
		func(m *Binding) { m.ItemApprovals = []string{} },
		func(m *Binding) { m.VerificationMode = "tested" },
		func(m *Binding) { m.CatalogVersion-- },
	} {
		changed := b
		mutate(&changed)
		if _, err := Sign(changed, "operator", Signed, key); err == nil || r.Check(changed) == nil {
			t.Fatal("inconsistent untested decision admitted")
		}
	}
}
