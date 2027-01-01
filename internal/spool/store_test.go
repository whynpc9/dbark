package spool

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
)

const testKey = "DBARK_PACKAGE_TEST_KEY"

func startStore(t *testing.T) (string, *Store, Ref) {
	t.Helper()
	t.Setenv(testKey, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{101}, 32)))
	dir := filepath.Join(t.TempDir(), "private", "pkg")
	s, err := Open(dir, testKey, true, Limits{MaxJSONBytes: 2 << 20, InventoryBytes: 8 << 20, TempDiskBudgetBytes: 2 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ref, err := s.WriteJSON(Start, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	return dir, s, ref
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestInventoryBudgetIsIndependentOfDocumentSize(t *testing.T) {
	dir, s, start := startStore(t)
	s.limits.InventoryBytes = 256 // room for just the start file
	if _, err := s.Seal(t.Context(), []Ref{start}, "small", nil); !errors.Is(err, ErrLimit) {
		t.Fatal("ignored file count", err)
	}
	s.limits.InventoryBytes = 512 // two files, at most 8 authenticated records
	if _, err := s.Seal(t.Context(), []Ref{start}, strings.Repeat("x", 16*pageBytes), nil); !errors.Is(err, ErrLimit) {
		t.Fatal("ignored nonce count", err)
	}
	seal, err := s.Seal(t.Context(), []Ref{start}, "small", nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(dir, testKey, false, s.limits)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Check(t.Context(), []Ref{start, seal}); err != nil {
		t.Fatal(err)
	}
	small := s.limits
	small.InventoryBytes--
	if r, err := Open(dir, testKey, false, small); !errors.Is(err, ErrLimit) {
		if r != nil {
			r.Close()
		}
		t.Fatal("reopened over-limit inventory", err)
	}
}

func TestPublicationFailureLeavesNoSealedManifest(t *testing.T) {
	dir, s, start := startStore(t)
	if _, err := Open(dir, testKey, true, s.limits); err == nil {
		t.Fatal("concurrent writer")
	}
	if err := s.stream("x").encode(shortWriter{}, func(w io.Writer) error { return writeAll(w, []byte("test")) }); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	if _, err := s.WriteJSON("../escape", 1); err == nil {
		t.Fatal("external path")
	}
	if _, err := s.WriteJSON(Manifest, 1); err == nil {
		t.Fatal("unguarded manifest")
	}
	name := strings.Repeat("a", 64) + ".table"
	if _, err := s.Write(name, false, func(w io.Writer) error {
		if err := writeAll(w, make([]byte, 3*pageBytes)); err != nil {
			return err
		}
		return io.ErrShortWrite
	}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	if _, err := s.Write(name, false, func(w io.Writer) error { return writeAll(w, make([]byte, 2<<20)) }); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	guard := func() error { return context.Canceled }
	if _, err := s.Seal(t.Context(), []Ref{start}, []int{2}, guard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Open(dir, testKey, false, s.limits); err == nil {
		t.Fatal("unsealed reader")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != Start {
		t.Fatal("unpublished files", entries, err)
	}
	s.limits.TempDiskBudgetBytes = start.Size + int64(prefixBytes) + 4
	if _, err := s.Seal(t.Context(), []Ref{start}, []int{2}, nil); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, Manifest), []byte("half"), 0600); err != nil {
		t.Fatal(err)
	}
	if r, err := Open(dir, testKey, false, s.limits); err == nil {
		defer r.Close()
		var v []int
		if _, err := r.ReadJSON(Manifest, &v); err == nil {
			t.Fatal("half-written manifest")
		}
	}
}

func TestCompleteInventoryAndNonceDomain(t *testing.T) {
	dir, s, start := startStore(t)
	name := strings.Repeat("a", 64) + "-00000001.data"
	content := bytes.Repeat([]byte("private-value"), pageBytes)
	block, err := s.Write(name, false, func(w io.Writer) error { return writeAll(w, content) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Seal(t.Context(), []Ref{start, start}, []int{2}, nil); err == nil {
		t.Fatal("duplicate reference")
	}
	end, err := s.Seal(t.Context(), []Ref{start, block}, []int{2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(name, true, func(io.Writer) error { return nil }); err == nil {
		t.Fatal("sealed package modified")
	}
	r, err := Open(dir, testKey, false, s.limits)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	refs := []Ref{start, block, end}
	if err := r.Check(t.Context(), refs); err != nil {
		t.Fatal(err)
	}
	a := &audit{seen: make(map[[nonceBytes]byte]struct{}), max: 30}
	if _, err := r.read(name, name, block.Size, a, discard); err != nil {
		t.Fatal(err)
	}
	if _, err := r.read(name, name, block.Size, a, discard); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("reused valid nonces", err)
	}
	file := filepath.Join(dir, name)
	data, err := os.ReadFile(file)
	if err != nil || bytes.Contains(data, []byte("private-value")) {
		t.Fatal("plaintext", err)
	}
	for _, cut := range []int{0, prefixBytes, prefixBytes + 4, len(data) - 1, len(data)} {
		corrupted := bytes.Clone(data[:cut])
		if cut == len(data) {
			corrupted[len(data)/2] ^= 1
		}
		if err := os.WriteFile(file, corrupted, 0600); err != nil {
			t.Fatal(err)
		}
		if err := r.Check(t.Context(), refs); err == nil {
			t.Fatalf("corruption at %d", cut)
		}
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(dir, strings.Repeat("b", 64)+".table")
	if err := os.WriteFile(extra, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.Check(t.Context(), refs); err == nil {
		t.Fatal("extra file")
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, extra); err == nil {
		if _, err := Open(dir, testKey, false, s.limits); err == nil {
			t.Fatal("symlink")
		}
		if err := os.Remove(extra); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(testKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if _, err := Open(dir, testKey, false, s.limits); err == nil {
		t.Fatal("different key")
	}
}

// Simulate a broken producer that restarts its nonce counter for every
// file. The standard GCM tags must verify individually, while the package
// must fail the single cross-file audit before publishing the manifest.
type repeatedNonceFixture struct {
	cipher.AEAD
	writer cipher.AEAD
}

func (f repeatedNonceFixture) Seal(dst, _, plain, aad []byte) []byte {
	nonce := make([]byte, nonceBytes)
	copy(nonce[4:], aad[len(aad)-8:])
	return f.writer.Seal(append(dst, nonce...), nonce, plain, aad)
}

func TestSealRejectsRepeatedAuthenticatedNonces(t *testing.T) {
	dir, s, first := startStore(t)
	secret, err := artifact.Secret(testKey, "package", s.ID)
	if err != nil {
		t.Fatal(err)
	}
	key, err := aes.NewCipher(secret)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := cipher.NewGCM(key)
	if err != nil {
		t.Fatal(err)
	}
	s.key = repeatedNonceFixture{s.key, writer}
	refs := []Ref{first}
	for _, name := range []string{strings.Repeat("a", 64) + ".table", strings.Repeat("b", 64) + ".table"} {
		ref, err := s.WriteJSON(name, []int{len(refs)})
		if err != nil {
			t.Fatal("valid individual tag rejected", err)
		}
		refs = append(refs, ref)
	}
	if _, err := s.Seal(t.Context(), refs, []int{3}, nil); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal("accepted repeated nonce", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, Manifest)); !os.IsNotExist(err) {
		t.Fatal("published a failed audit")
	}
}
