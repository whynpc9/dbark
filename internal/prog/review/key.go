package review

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"

	"github.com/whynpc9/dbark/internal/artifact"
)

// TerminalKey authenticates interactive confirmations. An agent that can
// rewrite meta.json still cannot manufacture a TTY decision by flipping a bit.
func TerminalKey(env, runID string) (ed25519.PrivateKey, error) {
	seed, err := artifact.Secret(env, "prog-tty", runID)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	return ed25519.NewKeyFromSeed(seed), nil
}

// ReadKey accepts a single Base64 Ed25519 seed in a private directory.
// PrivateRoot pins every component and ReadPrivateAt rejects extra links.
// Check ancestors by identity too, for systems with case-insensitive paths.
func ReadKey(file string, prog *os.Root) (ed25519.PrivateKey, error) {
	dir, err := prog.Stat(".")
	if err != nil || !filepath.IsAbs(file) || filepath.Clean(file) != file {
		return nil, artifact.ErrInvalid
	}
	parent, name := filepath.Dir(file), filepath.Base(file)
	root, err := artifact.PrivateRoot(parent, false)
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	defer root.Close()
	for p := parent; ; p = filepath.Dir(p) {
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || os.SameFile(st, dir) {
			return nil, artifact.ErrInvalid
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	st, err := root.Lstat(name)
	if err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0400 && st.Mode().Perm() != 0600 {
		return nil, artifact.ErrInvalid
	}
	raw, err := artifact.ReadPrivateAt(root, name, 128)
	if err != nil {
		return nil, artifact.ErrInvalid
	}
	defer clear(raw)
	data := bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte("\n")), []byte("\r"))
	if len(data) != base64.StdEncoding.EncodedLen(ed25519.SeedSize) || bytes.ContainsAny(data, "\r\n") {
		return nil, artifact.ErrInvalid
	}
	seed := make([]byte, base64.StdEncoding.DecodedLen(len(data)))
	defer clear(seed)
	n, err := base64.StdEncoding.Strict().Decode(seed, data)
	if err != nil || n != ed25519.SeedSize {
		return nil, artifact.ErrInvalid
	}
	return ed25519.NewKeyFromSeed(seed[:n]), nil
}
