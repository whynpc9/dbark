package multiset

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/value"
)

func spool(t *testing.T) *os.Root {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private", "tmp")
	root, err := OpenSpool(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
		if files, err := os.ReadDir(path); err != nil || len(files) != 0 {
			t.Error("temporary files leaked", err)
		}
	})
	return root
}

func TestExternalMultiset(t *testing.T) {
	root := spool(t)
	ctx := t.Context()
	var schema value.Hash
	for i := range schema {
		schema[i] = byte(i)
	}
	rows := []byte{0xfe, 1, 0x41, 0x40, 1, 0xf0, 0xfe, 0xfe}
	compute := func(page int, ids []byte, bits int) Summary {
		t.Helper()
		s, err := newSorter(root, page, 4096)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := s.close(); err != nil {
				t.Error(err)
			}
		}()
		for _, id := range ids {
			if err := s.add(ctx, value.Hash(bytes.Repeat([]byte{id}, 32))); err != nil {
				t.Fatal(err)
			}
		}
		result, err := digest(ctx, s, schema, bits)
		if err != nil {
			t.Fatal(err)
		}
		var hashes []value.Hash
		for _, id := range ids {
			hashes = append(hashes, value.Hash(bytes.Repeat([]byte{id}, 32)))
		}
		memory, err := InMemory(schema, hashes, bits)
		if err != nil || memory.Evidence != result.Evidence || !slices.Equal(memory.Buckets, result.Buckets) {
			t.Fatal("in-memory fixture digest differs from the external sort", err)
		}
		return result
	}
	const golden = "4a548a32a7f80e6751d498b9652ad9e53a2c01fffa0fd26b2809a8c1fe471d4a"
	want := []string{
		"43105b806edac8ad5ea19d9f367dfe819d517402edcd5dd10195f1b93adcdbfd",
		"e20b14e913e0e5216de4c4793df8881c2c01522029a606f02bf931277e1985d0",
		"b2ff81a2f6671a02e1adfd0ab97fc51f723698a89c2b4a94b2c88466e33be46e",
		"fa162704c0523c2773c1813374776ab134a291901a0dd02c8138d4d10d294993",
	}
	for _, n := range []int{1, 2, 3, 5, 8, 20} {
		slices.Reverse(rows)
		result := compute(n, rows, 2)
		if result.Digest != golden || result.Scanned != 8 {
			t.Fatal("incorrect multiset", n)
		}
		for i, b := range result.Buckets {
			if b.Count != []int64{2, 2, 0, 4}[i] || hex.EncodeToString(b.Digest[:]) != want[i] {
				t.Fatal("wrong bucket", i)
			}
		}
	}
	if empty := compute(1, nil, 2); empty.Scanned != 0 || empty.Digest != "4f8bf51a40d077246acb47b3e1f39be2f5faa2ac5c69bd99f864bac640f02e7c" {
		t.Fatal("missing empty-table evidence")
	}
	rows[0] = 1 // same distinct values and total count, different multiplicities
	if compute(3, rows, 2).Digest == golden {
		t.Fatal("lost a repeated row")
	}
	if got := compute(3, rows, 16); len(got.Buckets) != 65536 || got.Buckets[257].Count != 3 {
		t.Fatal("ignored bucket bits")
	}
}

func TestMergeMatchesIndependentSort(t *testing.T) {
	root := spool(t)
	ctx := t.Context()
	r := rand.New(rand.NewPCG(9, 21))
	for _, length := range []int{1, 2, 3, 9, 31, 128, 501, 12001} {
		s, err := newSorter(root, 29, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		var input, output []value.Hash
		for range length {
			h := value.Hash{byte(r.UintN(8)), byte(r.UintN(15))}
			input = append(input, h)
			if err := s.add(ctx, h); err != nil {
				t.Fatal(err)
			}
		}
		slices.SortFunc(input, func(a, b value.Hash) int { return bytes.Compare(a[:], b[:]) })
		err = s.sorted(ctx, func(v value.Hash) error { output = append(output, v); return nil })
		if err != nil || !slices.Equal(input, output) {
			t.Fatal("bad merge", length, err)
		}
		if err := s.close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSpoolFailsClosed(t *testing.T) {
	root := spool(t)
	for _, scenario := range []string{"quota", "merge_quota", "cancel", "changed", "short", "extra"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			limit := int64(1024)
			if scenario == "quota" {
				limit = 59
			}
			if scenario == "merge_quota" {
				limit = 239
			}
			s, err := newSorter(root, 1, limit)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := s.close(); err != nil {
					t.Error(err)
				}
			}()
			h := value.Hash(bytes.Repeat([]byte{0xaa}, 32))
			err = s.add(ctx, h)
			if scenario == "quota" {
				if !errors.Is(err, ErrBudget) || s.peak != 0 {
					t.Fatal("failed to charge authentication overhead")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = s.add(ctx, h); err != nil {
				t.Fatal(err)
			}
			data := make([]byte, s.current.bytes)
			_, err = s.current.file.ReadAt(data, 0)
			if err != nil || bytes.Contains(data, h[:]) || bytes.Equal(data[:60], data[60:]) {
				t.Fatal("temporary streams must be encrypted")
			}
			if runtime.GOOS != "windows" && s.current.name != "" {
				t.Fatal("a crashed transfer would leak this scratch file")
			}
			switch scenario {
			case "cancel":
				cancel()
			case "changed":
				_, err = s.current.file.WriteAt(data[60:], 0)
			case "short":
				err = s.current.file.Truncate(119)
			case "extra":
				_, err = s.current.file.WriteAt([]byte{1}, 120)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = digest(ctx, s, value.Hash{}, 1); err == nil || s.peak > limit ||
				scenario == "merge_quota" && !errors.Is(err, ErrBudget) || scenario == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("accepted unsafe sorted output", err)
			}
		})
	}
}

func TestSpoolRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink privilege")
	}
	base := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	if r, err := OpenSpool(filepath.Join(base, "link", "dir")); !errors.Is(err, artifact.ErrInvalid) {
		if r != nil {
			r.Close()
		}
		t.Fatal("accepted redirected spool")
	}
}
