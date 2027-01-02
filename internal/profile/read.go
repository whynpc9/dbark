package profile

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
)

// Read checks the same bindings as Publish. A missing profile or
// evidence file leaves all capabilities unverified. A present but corrupt
// file is an integrity failure. Never follow a path supplied by the profile.
func Read(path string) (Report, error) {
	const limit = 4 << 20
	if path == "" {
		return Report{}, nil
	}
	data, err := artifact.ReadFile(path, limit)
	if errors.Is(err, os.ErrNotExist) {
		return Report{}, nil
	}
	var p Profile
	if err != nil || artifact.Decode(data, &p) != nil || p.FormatVersion != FormatVersion || p.EvidenceFile != "evidence.json" {
		return Report{}, artifact.ErrInvalid
	}
	fingerprint, err := artifact.Hash(p.Environment)
	if err != nil || fingerprint != p.EnvironmentFingerprint {
		return Report{}, artifact.ErrInvalid
	}
	id := p.ID
	p.ID = ""
	sum, err := artifact.Hash(p)
	if err != nil || id != sum {
		return Report{}, artifact.ErrInvalid
	}
	p.ID = id

	data, err = artifact.ReadFile(filepath.Join(filepath.Dir(path), "evidence.json"), limit)
	if errors.Is(err, os.ErrNotExist) {
		return Report{Profile: p}, nil
	}
	var e Evidence
	if err != nil || artifact.SHA256(data) != p.EvidenceSHA256 || artifact.Decode(data, &e) != nil ||
		e.FormatVersion != FormatVersion || e.EnvironmentFingerprint != fingerprint || e.ObservedAt.IsZero() {
		return Report{}, artifact.ErrInvalid
	}
	if b, err := hex.DecodeString(e.ExecutableSHA256); err != nil || len(b) != 32 {
		return Report{}, artifact.ErrInvalid
	}
	r := Report{Profile: p, Evidence: e}
	if !r.validPrograms() {
		return Report{}, artifact.ErrInvalid
	}
	if err := r.readFunctions(filepath.Dir(path), limit); err != nil {
		return Report{}, err
	}
	return r, nil
}

func (r Report) Tested(name string) bool {
	c := r.Profile.Capabilities[name]
	observation := strings.TrimSpace(r.Evidence.Observations[name])
	return c.State == Supported && c.Provenance == "tested" &&
		observation != "" && observation != "not reached" && observation != "not tested"
}
