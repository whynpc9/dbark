// Package multiset compares independently scanned, complete logical tables.
package multiset

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/value"
)

var ErrBudget = errors.New("verification memory or temporary disk budget exceeded")

// Each run contains whole encrypted pages, except for the very last page.
// The leading bits of a row hash are its bucket number. Sorting the complete
// hash therefore partitions by bucket first and sorts within each bucket.
// This keeps the number of open files constant even with 65,536 buckets.
type sorter struct {
	root              *os.Root
	aead              cipher.AEAD
	page              []value.Hash
	current           *pass
	limit, used, peak int64
}

type pass struct {
	file                        *os.File
	name                        string
	number, blocks, bytes, last int64
}

// Descend one directory at a time, creating absent components privately.
// Never follow a configured symlink or use a process-wide fallback directory.
func OpenSpool(path string) (*os.Root, error) {
	if path == "" {
		return nil, artifact.ErrInvalid
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	base := filepath.VolumeName(path) + string(os.PathSeparator)
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, base), string(os.PathSeparator)) {
		if part == "" {
			continue
		}
		st, err := root.Lstat(part)
		if errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir(part, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				root.Close()
				return nil, err
			}
			st, err = root.Lstat(part)
		}
		if err != nil || !st.IsDir() {
			root.Close()
			return nil, artifact.ErrInvalid
		}
		child, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		opened, err := child.Stat(".")
		if err != nil || !os.SameFile(st, opened) {
			child.Close()
			return nil, artifact.ErrInvalid
		}
		root = child
	}
	return root, nil
}

func newSorter(root *os.Root, pageRows int, disk int64) (*sorter, error) {
	if pageRows < 1 || disk < 1 {
		return nil, ErrBudget
	}
	// No key is persisted. This table side has a fresh key of its own.
	key := make([]byte, 32)
	rand.Read(key)
	block, err := aes.NewCipher(key)
	clear(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	s := &sorter{root: root, aead: aead, page: make([]value.Hash, 0, pageRows), limit: disk}
	s.current, err = s.create(0)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (s *sorter) create(number int64) (*pass, error) {
	name := ".dbark-verify-" + rand.Text()
	f, err := s.root.OpenFile(name, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	// No reader reopens a pass. On Unix the descriptor keeps it alive
	// until close, even when an interrupted transfer never runs defers.
	if runtime.GOOS != "windows" {
		if err := s.root.Remove(name); err != nil {
			return nil, errors.Join(err, f.Close())
		}
		name = ""
	}
	return &pass{file: f, name: name, number: number}, nil
}

func (s *sorter) remove(p *pass) error {
	err := p.file.Close()
	if p.name != "" {
		err = errors.Join(err, s.root.Remove(p.name))
	}
	if err == nil {
		s.used -= p.bytes
	}
	return err
}

func (s *sorter) close() error { return s.remove(s.current) }

func (p *pass) aad(index int64) []byte {
	b := binary.BigEndian.AppendUint64(nil, uint64(p.number))
	return binary.BigEndian.AppendUint64(b, uint64(index))
}

func (s *sorter) add(ctx context.Context, row value.Hash) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.page = append(s.page, row)
	if len(s.page) == cap(s.page) {
		return s.flush(s.current, true)
	}
	return nil
}

func (s *sorter) flush(p *pass, sortPage bool) error {
	if len(s.page) == 0 {
		return nil
	}
	n := len(s.page) * sha256.Size
	charge := int64(n + s.aead.Overhead())
	if charge > s.limit-s.used {
		return ErrBudget
	}
	if sortPage {
		slices.SortFunc(s.page, func(a, b value.Hash) int { return bytes.Compare(a[:], b[:]) })
	}
	data := make([]byte, 0, n+s.aead.Overhead())
	for i := range s.page {
		data = append(data, s.page[i][:]...)
	}
	sealed := s.aead.Seal(data[:0], nil, data, p.aad(p.blocks))
	if _, err := p.file.Write(sealed); err != nil {
		return err
	}
	p.bytes += charge
	p.last = charge
	p.blocks++
	s.used += charge
	s.peak = max(s.peak, s.used)
	s.page = s.page[:0]
	return nil
}

// A cursor holds one page. Expected page count and final length are retained
// in memory so neither a short read nor an appended ciphertext is EOF.
type cursor struct {
	s          *sorter
	index, end int64
	data       []byte
}

func (c *cursor) next(ctx context.Context) (value.Hash, bool, error) {
	if len(c.data) == 0 {
		if c.index == c.end {
			return value.Hash{}, false, nil
		}
		if err := ctx.Err(); err != nil {
			return value.Hash{}, false, err
		}
		p := c.s.current
		stride := int64(cap(c.s.page)*sha256.Size + c.s.aead.Overhead())
		size := stride
		if c.index == p.blocks-1 {
			size = p.last
		}
		buf := make([]byte, size)
		if _, err := p.file.ReadAt(buf, c.index*stride); err != nil {
			return value.Hash{}, false, err
		}
		data, err := c.s.aead.Open(buf[:0], nil, buf, p.aad(c.index))
		if err != nil {
			return value.Hash{}, false, artifact.ErrInvalid
		}
		c.data = data
		c.index++
	}
	h := value.Hash(c.data[:sha256.Size])
	c.data = c.data[sha256.Size:]
	return h, true, nil
}

// Merge two adjacent sorted runs at a time. Retain both passes against
// the quota until the old pass is closed and removed successfully.
func (s *sorter) merge(ctx context.Context, span int64) (err error) {
	in := s.current
	out, err := s.create(in.number + 1)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.remove(out))
		}
	}()
	for i := int64(0); i < in.blocks; i += span * 2 {
		mid := min(i+span, in.blocks)
		left := cursor{s: s, index: i, end: mid}
		right := cursor{s: s, index: mid, end: min(i+span*2, in.blocks)}
		a, haveA, err := left.next(ctx)
		if err != nil {
			return err
		}
		b, haveB, err := right.next(ctx)
		if err != nil {
			return err
		}
		for haveA || haveB {
			if !haveB || haveA && bytes.Compare(a[:], b[:]) <= 0 {
				s.page = append(s.page, a)
				a, haveA, err = left.next(ctx)
			} else {
				s.page = append(s.page, b)
				b, haveB, err = right.next(ctx)
			}
			if err != nil {
				return err
			}
			if len(s.page) == cap(s.page) {
				if err := s.flush(out, false); err != nil {
					return err
				}
			}
		}
	}
	if err := s.flush(out, false); err != nil {
		return err
	}
	if out.bytes != in.bytes || out.blocks != in.blocks {
		return artifact.ErrInvalid
	}
	if err := s.remove(in); err != nil {
		return err
	}
	s.current = out
	return nil
}

func (s *sorter) sorted(ctx context.Context, visit func(value.Hash) error) error {
	if err := s.flush(s.current, true); err != nil {
		return err
	}
	for span := int64(1); ; span *= 2 {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := s.current
		st, err := p.file.Stat()
		if err != nil || st.Size() != p.bytes {
			return artifact.ErrInvalid
		}
		if span >= p.blocks {
			break
		}
		if err := s.merge(ctx, span); err != nil {
			return err
		}
	}
	c := cursor{s: s, end: s.current.blocks}
	for {
		h, ok, err := c.next(ctx)
		if err != nil || !ok {
			return err
		}
		if err := visit(h); err != nil {
			return err
		}
	}
}
