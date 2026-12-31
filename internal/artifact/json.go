// Package artifact implements the JSON and file boundary for sealed documents.
package artifact

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"unicode/utf8"
)

var ErrInvalid = errors.New("invalid artifact")

func SHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Hash uses the field order of the versioned Go wire type, compact JSON and
// sorted map keys. Callers normalize unordered collections before hashing.
func Hash(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return SHA256(data), nil
}

// Decode requires exactly the keys and types of the wire format, including
// exact field name case. A typed round trip also rejects missing required
// fields, nulls, and numbers that would change representation. Never use
// float64 to compare a decimal or large integer.
func Decode(data []byte, dst any) error {
	if !utf8.Valid(data) || !json.Valid(data) {
		return ErrInvalid
	}
	reader := json.NewDecoder(bytes.NewReader(data))
	reader.UseNumber()
	input, err := value(reader, 0)
	if err != nil || json.Unmarshal(data, dst) != nil {
		return ErrInvalid
	}
	canonical, err := json.Marshal(dst)
	if err != nil {
		return ErrInvalid
	}
	reader = json.NewDecoder(bytes.NewReader(canonical))
	reader.UseNumber()
	var output any
	if reader.Decode(&output) != nil || !reflect.DeepEqual(input, output) {
		return ErrInvalid
	}
	return nil
}

// encoding/json otherwise silently keeps the last of duplicate keys, even
// when two different escape sequences decode to the same key.
func value(d *json.Decoder, depth int) (any, error) {
	if depth > 64 {
		return nil, ErrInvalid
	}
	token, err := d.Token()
	if err != nil || token == nil {
		return nil, ErrInvalid
	}
	switch token {
	case json.Delim('{'):
		fields := make(map[string]any)
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if _, exists := fields[name]; err != nil || !ok || exists {
				return nil, ErrInvalid
			}
			v, err := value(d, depth+1)
			if err != nil {
				return nil, err
			}
			fields[name] = v
		}
		_, err := d.Token()
		return fields, err
	case json.Delim('['):
		items := []any{}
		for d.More() {
			v, err := value(d, depth+1)
			if err != nil {
				return nil, err
			}
			items = append(items, v)
		}
		_, err := d.Token()
		return items, err
	default:
		return token, nil
	}
}

func ReadFile(path string, limit int64) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > limit {
		return nil, ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		return nil, ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, ErrInvalid
	}
	return data, nil
}

func WriteNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	return writeDocument(f, data)
}

// WriteNewAt keeps the caller's checked parent pinned through publication.
func WriteNewAt(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	return writeDocument(f, data)
}

func writeDocument(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ReplaceJSON publishes a mutable status document in a private run directory.
// Sealed approval artifacts must always use WriteNew instead.
func ReplaceJSON(path string, v any) error {
	doc, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ErrInvalid
	}
	return Replace(path, append(doc, '\n'))
}

// Replace atomically publishes a mutable file in a private run directory.
func Replace(path string, data []byte) error {
	temp := filepath.Join(filepath.Dir(path), ".dbark-"+rand.Text())
	if err := WriteNew(temp, data); err != nil {
		return ErrInvalid
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		return ErrInvalid
	}
	return nil
}
