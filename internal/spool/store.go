package spool

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
)

const (
	Version     = 1
	Start       = "start.dbk"
	Manifest    = "manifest.dbk"
	idBytes     = 16
	prefixBytes = len(magic) + 2*idBytes
)

var (
	ErrLimit = errors.New("package exceeds resource limits")
	fileName = regexp.MustCompile(`^(start\.dbk|manifest\.dbk|[a-f0-9]{64}(\.table|-[0-9]{8}\.data))$`)
	tempName = regexp.MustCompile(`^\.dbark-[a-f0-9]{32}\.tmp$`)
)

type Ref struct {
	Name   string `json:"name"`
	Size   int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Limits separates the size of one plaintext JSON document from the
// memory for file names and record nonces and the disk quota for the store.
type Limits struct {
	MaxJSONBytes        int64
	InventoryBytes      int64
	TempDiskBudgetBytes int64
}

// MaxFiles charges 256 bytes per entry for the live and rechecked
// inventories. A generated filename has at most 78 ASCII bytes.
func (l Limits) MaxFiles() int64 { return l.InventoryBytes / 256 }

// Store is write-exclusive during export. A reader never creates, repairs
// or removes a file, even when the original source happens to be online.
type Store struct {
	ID     string
	root   *os.Root
	unlock func() error
	key    cipher.AEAD
	files  map[string]int64
	used   int64
	limits Limits
}

func randomID() string {
	var id [idBytes]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func Open(path, env string, export bool, limits Limits) (*Store, error) {
	root, err := artifact.PrivateRoot(path, export)
	if err != nil {
		return nil, err
	}
	s := &Store{root: root, limits: limits}
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	if export {
		if s.unlock, err = lock(root); err != nil {
			return nil, err
		}
	}
	files, used, temps, err := s.inventory()
	if err != nil {
		return nil, err
	}
	s.files, s.used = files, used
	if export == s.Has(Manifest) || (!export && len(temps) > 0) {
		return nil, artifact.ErrInvalid
	}
	if s.Has(Start) {
		f, err := s.open(Start)
		if err != nil {
			return nil, err
		}
		var prefix [prefixBytes]byte
		_, err = io.ReadFull(f, prefix[:])
		f.Close()
		if err != nil || string(prefix[:len(magic)]) != magic {
			return nil, artifact.ErrInvalid
		}
		s.ID = string(prefix[len(magic):])
		id, err := hex.DecodeString(s.ID)
		if err != nil || hex.EncodeToString(id) != s.ID {
			return nil, artifact.ErrInvalid
		}
	} else if !export || len(files) > 0 {
		return nil, artifact.ErrInvalid
	} else {
		s.ID = randomID()
	}
	s.key, err = artifact.Encryption(env, "package", s.ID)
	if err != nil {
		return nil, err
	}
	if s.Has(Start) {
		if _, err := s.Read(Start, discard); err != nil {
			return nil, err
		}
	}
	// Only a writer holding the directory lock may discard uncommitted work.
	for _, name := range temps {
		if err := root.Remove(name); err != nil {
			return nil, err
		}
	}
	ok = true
	return s, nil
}

func (s *Store) Close() error {
	var err error
	if s.unlock != nil {
		err = s.unlock()
	}
	return errors.Join(err, s.root.Close())
}

func (s *Store) Has(name string) bool { _, ok := s.files[name]; return ok }
func (s *Store) Used() int64          { return s.used }

func (s *Store) open(name string) (*os.File, error) {
	st, err := s.root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, artifact.ErrInvalid
	}
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(st, after) || !artifact.Restricted(f, after) {
		f.Close()
		return nil, artifact.ErrInvalid
	}
	return f, nil
}

// There are no subdirectories, links, absolute names or manifest-selected
// paths. Bound both the number of directory entries and their total size.
func (s *Store) inventory() (map[string]int64, int64, []string, error) {
	files := make(map[string]int64)
	var used int64
	var temps []string
	dir, err := s.root.Open(".")
	if err != nil {
		return nil, 0, nil, err
	}
	defer dir.Close()
	for {
		entries, err := dir.ReadDir(128)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, nil, err
		}
		for _, e := range entries {
			name := e.Name()
			temp := tempName.MatchString(name)
			if !temp && !fileName.MatchString(name) {
				return nil, 0, nil, artifact.ErrInvalid
			}
			if int64(len(files)+len(temps)) >= s.limits.MaxFiles() {
				return nil, 0, nil, ErrLimit
			}
			f, err := s.open(name)
			if err != nil {
				return nil, 0, nil, err
			}
			st, err := f.Stat()
			f.Close()
			if err != nil {
				return nil, 0, nil, err
			}
			if temp {
				temps = append(temps, name)
				continue
			}
			if st.Size() > s.limits.TempDiskBudgetBytes-used {
				return nil, 0, nil, ErrLimit
			}
			used += st.Size()
			files[name] = st.Size()
		}
	}
	return files, used, temps, nil
}

func (s *Store) stream(name string) records {
	return records{key: s.key, domain: []byte(magic + s.ID + name)}
}

func discard(src io.Reader) error { _, err := io.Copy(io.Discard, src); return err }

func (s *Store) read(file, name string, size int64, a *audit, consume func(io.Reader) error) (Ref, error) {
	if size < int64(prefixBytes) || !fileName.MatchString(name) {
		return Ref{}, artifact.ErrInvalid
	}
	f, err := s.open(file)
	if err != nil {
		return Ref{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() != size {
		return Ref{}, artifact.ErrInvalid
	}
	h := sha256.New()
	src := io.TeeReader(f, h)
	var prefix [prefixBytes]byte
	if _, err := io.ReadFull(src, prefix[:]); err != nil || string(prefix[:]) != magic+s.ID {
		return Ref{}, artifact.ErrInvalid
	}
	d := &decoder{records: s.stream(name), src: src, audit: a}
	if err := consume(d); err != nil {
		return Ref{}, err
	}
	if !d.done {
		return Ref{}, artifact.ErrInvalid
	}
	return Ref{Name: name, Size: size, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

func (s *Store) Read(name string, consume func(io.Reader) error) (Ref, error) {
	return s.read(name, name, s.files[name], nil, consume)
}

func (s *Store) ReadJSON(name string, out any) (Ref, error) {
	return s.Read(name, func(src io.Reader) error {
		limit := s.limits.MaxJSONBytes
		data, err := io.ReadAll(io.LimitReader(src, limit+1))
		if err != nil {
			return err
		}
		if int64(len(data)) > limit {
			return ErrLimit
		}
		return artifact.Decode(data, out)
	})
}

type quota struct {
	dst  io.Writer
	left int64
}

func (q *quota) Write(b []byte) (int, error) {
	if int64(len(b)) > q.left {
		return 0, ErrLimit
	}
	n, err := q.dst.Write(b)
	q.left -= int64(n)
	if n != len(b) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

func (s *Store) Write(name string, replace bool, emit func(io.Writer) error) (Ref, error) {
	if name == Manifest {
		return Ref{}, artifact.ErrInvalid
	}
	return s.write(name, replace, emit, func(temp string, ref Ref) error {
		return s.verify(temp, ref, nil)
	})
}

func (s *Store) json(v any) func(io.Writer) error {
	return func(dst io.Writer) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if int64(len(b)) > s.limits.MaxJSONBytes {
			return ErrLimit
		}
		return writeAll(dst, b)
	}
}

func (s *Store) WriteJSON(name string, v any) (Ref, error) {
	return s.Write(name, false, s.json(v))
}

func (s *Store) write(name string, replace bool, emit func(io.Writer) error, verify func(string, Ref) error) (Ref, error) {
	if s.unlock == nil || s.Has(Manifest) || !fileName.MatchString(name) ||
		s.Has(name) && !replace || replace && !strings.HasSuffix(name, ".data") || !s.Has(Start) && name != Start {
		return Ref{}, artifact.ErrInvalid
	}
	if !s.Has(name) && int64(len(s.files)) >= s.limits.MaxFiles() {
		return Ref{}, ErrLimit
	}
	temp := ".dbark-" + randomID() + ".tmp"
	f, err := s.root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return Ref{}, err
	}
	defer s.root.Remove(temp)
	h := sha256.New()
	budget := s.limits.TempDiskBudgetBytes - s.used
	dst := &quota{dst: io.MultiWriter(f, h), left: budget}
	if err = writeAll(dst, []byte(magic+s.ID)); err == nil {
		err = s.stream(name).encode(dst, emit)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return Ref{}, err
	}
	ref := Ref{Name: name, Size: budget - dst.left, SHA256: hex.EncodeToString(h.Sum(nil))}
	if err := verify(temp, ref); err != nil {
		return Ref{}, err
	}
	if _, err := s.root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		if err != nil || !replace || !s.Has(name) {
			return Ref{}, artifact.ErrInvalid
		}
		old, err := s.open(name)
		if err != nil {
			return Ref{}, err
		}
		old.Close()
	}
	if err := s.root.Rename(temp, name); err != nil {
		return Ref{}, err
	}
	if err := artifact.SyncDirectory(s.root); err != nil {
		if name == Manifest {
			return Ref{}, errors.Join(err, s.root.Remove(name), artifact.SyncDirectory(s.root))
		}
		return Ref{}, err
	}
	s.used += ref.Size - s.files[name]
	s.files[name] = ref.Size
	return ref, nil
}

func (s *Store) verify(file string, ref Ref, a *audit) error {
	actual, err := s.read(file, ref.Name, ref.Size, a, discard)
	if err != nil {
		return err
	}
	if actual != ref {
		return artifact.ErrInvalid
	}
	return nil
}

// Release the temporary inventory before allocating the nonce window.
// No repeated file or spare entry is legal.
func (s *Store) checkInventory(ctx context.Context, refs []Ref) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	files, _, temps, err := s.inventory()
	if err != nil {
		return err
	}
	if len(temps) > 0 || len(refs) != len(files) {
		return artifact.ErrInvalid
	}
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ref.Size <= 0 || files[ref.Name] != ref.Size {
			return artifact.ErrInvalid
		}
		delete(files, ref.Name)
	}
	return nil
}

// Every pass authenticates the same file sequence and checks the original
// byte digests. At seal time the pending manifest is part of that sequence
// before its rename. Rechecks of an existing seal include it in refs.
func (s *Store) audit(ctx context.Context, refs []Ref, temp string, manifest Ref) error {
	// Charge 64 bytes per live map entry. Keep this memory bound even
	// when the disk quota permits many more records than fit in one pass.
	a := newAudit(ctx, s.limits.InventoryBytes/64)
	if a.window < 1 {
		return ErrLimit
	}
	for {
		for _, ref := range refs {
			if err := s.verify(ref.Name, ref, a); err != nil {
				return err
			}
		}
		if temp != "" {
			if err := s.verify(temp, manifest, a); err != nil {
				return err
			}
		}
		if !a.advance() {
			return ctx.Err()
		}
	}
}

func (s *Store) Check(ctx context.Context, refs []Ref) error {
	if err := s.checkInventory(ctx, refs); err != nil {
		return err
	}
	return s.audit(ctx, refs, "", Ref{})
}

func (s *Store) Seal(ctx context.Context, refs []Ref, manifest any, guard func() error) (Ref, error) {
	if err := s.checkInventory(ctx, refs); err != nil {
		return Ref{}, err
	}
	return s.write(Manifest, false, s.json(manifest), func(temp string, ref Ref) error {
		if err := s.audit(ctx, refs, temp, ref); err != nil {
			return err
		}
		if guard != nil {
			if err := guard(); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
}
