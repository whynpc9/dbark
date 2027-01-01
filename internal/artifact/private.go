package artifact

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Descend one directory at a time, creating absent components privately.
// Never follow a configured symlink or use a process-wide fallback directory.
func PrivateRoot(path string, create bool) (*os.Root, error) {
	return privateRoot(path, create, false)
}

// NewPrivateRoot reserves a fresh state directory without following any
// link in its path, including a concurrently created final component.
func NewPrivateRoot(path string) (*os.Root, error) { return privateRoot(path, true, true) }

func privateRoot(path string, create, fresh bool) (*os.Root, error) {
	if path == "" {
		return nil, ErrInvalid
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
	if path == base {
		root.Close()
		return nil, ErrInvalid
	}
	parts := strings.Split(strings.TrimPrefix(path, base), string(os.PathSeparator))
	for i, part := range parts {
		if part == "" {
			continue
		}
		st, err := root.Lstat(part)
		last := fresh && i == len(parts)-1
		if last && !errors.Is(err, os.ErrNotExist) {
			root.Close()
			return nil, ErrInvalid
		}
		if create && (!fresh || last) && errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir(part, 0700); err != nil && (last || !errors.Is(err, os.ErrExist)) {
				root.Close()
				return nil, err
			}
			if err := SyncDirectory(root); err != nil {
				root.Close()
				return nil, err
			}
			st, err = root.Lstat(part)
		}
		if err != nil || !st.IsDir() {
			root.Close()
			return nil, ErrInvalid
		}
		child, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		opened, err := child.Stat(".")
		if err != nil || !os.SameFile(st, opened) {
			child.Close()
			return nil, ErrInvalid
		}
		root = child
	}
	f, err := root.Open(".")
	if err == nil {
		defer f.Close()
		st, e := f.Stat()
		if e == nil && st.IsDir() && Restricted(f, st) {
			return root, nil
		}
	}
	root.Close()
	return nil, ErrInvalid
}

// ReadPrivate reads one owner-only run file from a pinned directory.
func ReadPrivate(dir, name string, limit int64) ([]byte, error) {
	root, err := PrivateRoot(dir, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return ReadPrivateAt(root, name, limit)
}

// ReadPrivateAt shares a pinned run directory across review and removal.
func ReadPrivateAt(root *os.Root, name string, limit int64) ([]byte, error) {
	st, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, ErrInvalid
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(info, st) || !Restricted(f, info) {
		return nil, ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, ErrInvalid
	}
	return data, nil
}
