package capture

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/failure"
)

func TestPreflightBoundsDuringScan(t *testing.T) {
	// One NULL, one unchanged non-NULL, and one transformed non-NULL.
	sealed := Domain{Checked: 3, NonNull: 2, Affected: 1}
	for _, tc := range []struct {
		name    string
		got     Domain
		exceeds bool
	}{
		{"empty", Domain{}, false},
		{"null_first", Domain{Checked: 1}, false},
		{"transformed_first", Domain{Checked: 1, NonNull: 1, Affected: 1}, false},
		{"both_non_null", Domain{Checked: 2, NonNull: 2, Affected: 1}, false},
		{"complete", sealed, false},
		{"extra_null", Domain{Checked: 2}, true},
		{"extra_unchanged", Domain{Checked: 2, NonNull: 2}, true},
		{"extra_transformed", Domain{Checked: 2, NonNull: 2, Affected: 2}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, purpose := range []scanPurpose{preflightRows, compareRows, transferRows} {
				s := scanEvidence{purpose, []Domain{{}, tc.got}, []Domain{sealed, sealed}}
				if s.exceedsPreflight() != (purpose != preflightRows && tc.exceeds) {
					t.Fatalf("incorrect bound for scan purpose %d", purpose)
				}
			}
		})
	}
}

func TestAuditorMustCoverWholeEpoch(t *testing.T) {
	p, m := sample(t, nil, 1)
	f := m.Epoch.Evidence
	p.Source.ServerFingerprint, p.Source.Database = f.ServerFingerprint, f.Database
	p.Policy.Consistency = "immutable_source"
	f.Level = p.Policy.Consistency
	at := f.FrozenAt.Add(time.Minute)
	if _, err := checkEvidence(f, p, at); err == nil {
		t.Fatal("v1 assertion cannot identify a fixed copy")
	}
	f.FormatVersion = 2
	f.AuditID = "grant"
	expires := at.Add(time.Minute)
	f.ValidUntil = &expires
	a := Audit{FormatVersion: 1, ID: f.AuditID, Epoch: f.Description, DatabaseGUID: "11111111-2222-3333-4444-555555555555", Since: f.FrozenAt, ValidUntil: expires, State: "unchanged"}
	if _, err := checkEvidence(f, p, at); err != nil || !a.covers(f, at) {
		t.Fatal("valid audit rejected", err)
	}
	if a.covers(f, expires) || (*Audit)(nil).covers(f, at) {
		t.Fatal("missing or expired evidence accepted")
	}
	for _, mutate := range []func(*Audit){
		func(a *Audit) { a.Since = f.FrozenAt.Add(time.Nanosecond) },
		func(a *Audit) { a.Since = time.Time{} },
		func(a *Audit) { a.ID += "2" },
		func(a *Audit) { a.Epoch += "2" },
		func(a *Audit) { a.DatabaseGUID = "00000000-0000-0000-0000-000000000000" },
		func(a *Audit) { a.State = "revoked" },
		func(a *Audit) { a.FormatVersion++ },
	} {
		other := a
		mutate(&other)
		if other.covers(f, at) {
			t.Fatal("invalid lifecycle evidence accepted")
		}
	}
	f.ValidUntil = nil
	if _, err := checkEvidence(f, p, at); err == nil {
		t.Fatal("unbounded lifecycle accepted")
	}
}

func TestOpenRunRecordsRevocationBeforeOpeningDatabases(t *testing.T) {
	p, m := sample(t, nil, 1)
	dir := filepath.Join(t.TempDir(), "run")
	root, err := artifact.NewPrivateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	root.Close()
	var c config.Config
	c.Source.Kind, c.Target.Kind = "sqlserver", "dm8"
	c.Source.AuditFile = filepath.Join(dir, "audit.json")
	c.Target.ProfileFile = filepath.Join(dir, "missing-profile.json")
	p.Target.ProfileID = "approved-profile"
	f := m.Epoch.Evidence
	p.Source.Kind, p.Target.Kind, p.Policy.Consistency = c.Source.Kind, c.Target.Kind, f.Level
	p.Source.ServerFingerprint, p.Source.Database = f.ServerFingerprint, f.Database
	now := time.Now().UTC()
	until := now.Add(time.Hour)
	f.FormatVersion, f.AuditID, f.FrozenAt, f.ValidUntil = 2, "grant", now.Add(-time.Hour), &until
	m.Epoch.Evidence = f
	m.Epoch.EvidenceHash, _ = artifact.Hash(f)
	a := Audit{FormatVersion: 1, ID: f.AuditID, Epoch: f.Description, DatabaseGUID: "11111111-2222-3333-4444-555555555555", Since: f.FrozenAt, ValidUntil: until, State: "unchanged"}
	m.Epoch.Audit = &a
	proof := filepath.Join(dir, "freeze.json")
	write := func(path string, v any) {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(proof, f)
	check := func(current Audit, want error) {
		t.Helper()
		write(c.Source.AuditFile, current)
		if _, err := OpenRun(t.Context(), c, p, proof, dir, m.Epoch); !errors.Is(err, want) {
			t.Fatalf("open run got %v, want %v", err, want)
		}
	}
	// A local profile error must not poison an intact source.
	check(a, artifact.ErrInvalid)
	revoked := a
	revoked.State = "revoked"
	check(revoked, ErrFreeze)
	check(a, failure.ErrContinuity)
}

func TestContinuityLatch(t *testing.T) {
	p, m := sample(t, nil, 1)
	p.Policy.Consistency = "frozen_writes"
	f := m.Epoch.Evidence
	f.FrozenAt = time.Now().UTC().Add(-time.Hour)
	p.Source.ServerFingerprint, p.Source.Database = f.ServerFingerprint, f.Database
	m.Epoch.Evidence = f
	m.Epoch.EvidenceHash, _ = artifact.Hash(f)
	dir := filepath.Join(t.TempDir(), "run")
	root, err := artifact.NewPrivateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	root.Close()
	path := filepath.Join(dir, "freeze.json")
	data, _ := json.Marshal(f)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	r := Reader{Plan: p, path: path, Epoch: m.Epoch}
	if err := r.TrackSource(dir); err != nil {
		t.Fatal(err)
	}
	copy := r
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(r.sourceError(ctx, driver.ErrBadConn), driver.ErrBadConn) || copy.CheckFreeze() != nil {
		t.Fatal("user cancellation poisoned the source epoch")
	}
	expired, stop := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer stop()
	timeout := &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}
	if r.sourceError(expired, timeout) != timeout || copy.CheckFreeze() != nil {
		t.Fatal("caller deadline poisoned the source epoch")
	}
	if !errors.Is(r.sourceError(t.Context(), driver.ErrBadConn), failure.ErrContinuity) || !errors.Is(copy.CheckFreeze(), failure.ErrContinuity) {
		t.Fatal("worker did not see disconnect")
	}
	// A replacement process cannot clear a witnessed break by presenting
	// the very same externally valid assertion, even without a run cache.
	restart := Reader{Plan: p, path: path, Epoch: m.Epoch}
	if !errors.Is(restart.TrackSource(dir), failure.ErrContinuity) {
		t.Fatal("resumed across an observed disconnect")
	}
	if err := os.WriteFile(filepath.Join(dir, "grant.json"), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAudit(filepath.Join(dir, "grant.json"), f); err == nil {
		t.Fatal("a configured auditor cannot silently become absent")
	}
}
