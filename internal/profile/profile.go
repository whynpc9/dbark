// Package profile records capability claims and the observations behind them.
// A capability inherits the environment and evidence bundle of its profile.
package profile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"
)

const FormatVersion = 1

type State string

const (
	Supported   State = "supported"
	Unsupported State = "unsupported"
	Unverified  State = "unverified"
)

type Driver struct {
	Module  string `json:"module"`
	Version string `json:"version"`
	SHA256  string `json:"zip_sha256"`
	Sum     string `json:"go_sum"`
}

type Environment struct {
	Adapter        string            `json:"adapter"`
	Role           string            `json:"role"`
	ProductVersion string            `json:"product_version"`
	Mode           string            `json:"mode"`
	Settings       map[string]string `json:"settings"`
	Driver         Driver            `json:"driver"`
	Toolchain      string            `json:"toolchain"`
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	CGO            string            `json:"cgo_enabled"`
}

type Capability struct {
	State         State  `json:"state"`
	Provenance    string `json:"provenance"`
	Limitation    string `json:"limitation"`
	VerifiedBytes int64  `json:"verified_bytes,omitempty"`
	VerifiedCount int64  `json:"verified_count,omitempty"`
}

type Profile struct {
	FormatVersion          int                   `json:"format_version"`
	ID                     string                `json:"profile_id"`
	Environment            Environment           `json:"environment"`
	EnvironmentFingerprint string                `json:"environment_fingerprint"`
	EvidenceFile           string                `json:"evidence_file"`
	EvidenceSHA256         string                `json:"evidence_sha256"`
	Capabilities           map[string]Capability `json:"capabilities"`
	// Absent in profiles published before the program probe. Omitting it
	// keeps their canonical form, and therefore their identity, unchanged.
	Programs *Programs `json:"programs,omitempty"`
}

type Evidence struct {
	FormatVersion          int               `json:"format_version"`
	ObservedAt             time.Time         `json:"observed_at"`
	EnvironmentFingerprint string            `json:"environment_fingerprint"`
	ExecutableSHA256       string            `json:"executable_sha256"`
	Observations           map[string]string `json:"observations"`
}

type Report struct {
	Profile   Profile
	Evidence  Evidence
	Functions *Functions
}

func (d Driver) Linked(info *debug.BuildInfo) bool {
	for _, dep := range info.Deps {
		if dep.Path == d.Module && dep.Version == d.Version && dep.Sum == d.Sum && dep.Replace == nil {
			return true
		}
	}
	return false
}

func New(adapter, role string, driver Driver) (*Report, error) {
	// Never borrow the recorded archive hash for a local replacement or an
	// unreviewed upgrade. The lock is checked against the actual zip in CI.
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil, errors.New("missing build information")
	}
	if !driver.Linked(info) {
		return nil, errors.New("driver does not match archive lock")
	}
	env := Environment{
		Adapter: adapter, Role: role, Driver: driver,
		Toolchain: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		ProductVersion: "unverified", Mode: "unverified", Settings: make(map[string]string),
	}
	for _, s := range info.Settings {
		if s.Key == "CGO_ENABLED" {
			env.CGO = s.Value
		}
	}
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	sum, err := FileSHA256(path)
	if err != nil {
		return nil, err
	}
	return &Report{
		Profile: Profile{FormatVersion: FormatVersion, Environment: env,
			EvidenceFile: "evidence.json", Capabilities: make(map[string]Capability)},
		Evidence: Evidence{FormatVersion: FormatVersion, ObservedAt: time.Now().UTC(),
			ExecutableSHA256: sum, Observations: make(map[string]string)},
	}, nil
}

// Record accepts only fixed, non-sensitive observations. Driver errors,
// connection strings, SQL text and row contents must not be forwarded.
func (r *Report) Record(name string, state State, limit, observation string) {
	provenance := "tested"
	if state == Unverified {
		provenance = "documented"
	}
	r.Profile.Capabilities[name] = Capability{State: state, Provenance: provenance, Limitation: limit}
	r.Evidence.Observations[name] = observation
}

func (r *Report) VerifiedBytes(name string, n int64) {
	c := r.Profile.Capabilities[name]
	if c.State == Supported {
		c.VerifiedBytes = n
		r.Profile.Capabilities[name] = c
	}
}

func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Publish creates a fresh directory. The profile is the last file and binds
// the exact evidence bytes. The empty profile_id is used for its self hash.
func (r *Report) Publish(dir string) error {
	p := &r.Profile
	env, err := json.Marshal(p.Environment)
	if err != nil {
		return err
	}
	p.EnvironmentFingerprint = digest(env)
	r.Evidence.EnvironmentFingerprint = p.EnvironmentFingerprint
	data, err := json.MarshalIndent(r.Evidence, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	p.EvidenceSHA256 = digest(data)
	var functions []byte
	if p.Programs != nil {
		*p.Programs = Programs{Version: ProgramsVersion, Restrictions: r.restrictions(r.Functions != nil)}
		p.Programs.Restricted = len(p.Programs.Restrictions) > 0
		if f := r.Functions; f != nil {
			f.EnvironmentFingerprint = p.EnvironmentFingerprint
			if functions, err = json.MarshalIndent(f, "", "  "); err != nil {
				return err
			}
			functions = append(functions, '\n')
			p.Programs.FunctionsSHA256, p.Programs.FunctionCount = digest(functions), f.count()
		}
	}
	p.ID = ""
	canonical, err := json.Marshal(p)
	if err != nil {
		return err
	}
	p.ID = digest(canonical)
	document, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(dir, p.EvidenceFile), data); err != nil {
		return err
	}
	if functions != nil {
		if err := writeNew(filepath.Join(dir, functionsFile), functions); err != nil {
			return err
		}
	}
	return writeNew(filepath.Join(dir, "profile.json"), append(document, '\n'))
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
