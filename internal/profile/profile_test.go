package profile_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
	"time"

	"github.com/whynpc9/dbark/internal/profile"
)

func TestProfileBindsEvidenceAndEnvironment(t *testing.T) {
	report := profile.Report{
		Profile: profile.Profile{
			FormatVersion: 1, Environment: profile.Environment{Adapter: "fixture", ProductVersion: "1"},
			EvidenceFile: "evidence.json", Capabilities: make(map[string]profile.Capability),
		},
		Evidence: profile.Evidence{FormatVersion: 1, ObservedAt: time.Unix(1234, 0).UTC(), Observations: make(map[string]string)},
	}
	report.Record("decimal", profile.Supported, "synthetic", "matched")
	report.Record("streaming", profile.Unverified, "bounded", "untested")
	report.VerifiedBytes("streaming", 100)
	dir := filepath.Join(t.TempDir(), "evidence")
	if err := report.Publish(dir); err != nil {
		t.Fatal(err)
	}
	first := report.Profile
	if first.Capabilities["streaming"].VerifiedBytes != 0 || first.Capabilities["streaming"].Provenance == "tested" {
		t.Fatal("claimed measurements on an untested capability")
	}
	bytes, err := os.ReadFile(filepath.Join(dir, "evidence.json"))
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(bytes)) != first.EvidenceSHA256 {
		t.Fatal("evidence digest")
	}
	p := first
	p.ID = ""
	data, err := json.Marshal(p)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != first.ID {
		t.Fatal("profile digest")
	}
	if err := report.Publish(dir); err == nil {
		t.Fatal("overwrote existing evidence")
	}
	report.Record("decimal", profile.Unsupported, "synthetic", "changed")
	if err := report.Publish(dir + "-2"); err != nil {
		t.Fatal(err)
	}
	second := report.Profile
	if second.ID == first.ID || second.EvidenceSHA256 == first.EvidenceSHA256 || second.EnvironmentFingerprint != first.EnvironmentFingerprint {
		t.Fatal("observation changes must affect the profile, preserving the environment")
	}
	report.Profile.Environment.ProductVersion = "2"
	if err := report.Publish(dir + "-3"); err != nil {
		t.Fatal(err)
	}
	if report.Profile.EnvironmentFingerprint == first.EnvironmentFingerprint {
		t.Fatal("product version missing from environment fingerprint")
	}
}

func TestRejectReplacementDriver(t *testing.T) {
	d := profile.Driver{Module: "example.org/driver", Version: "v1.0.0", Sum: "h1:fixture"}
	mod := &debug.Module{Path: d.Module, Version: d.Version, Sum: d.Sum}
	info := &debug.BuildInfo{Deps: []*debug.Module{mod}}
	if !d.Linked(info) {
		t.Fatal("matching driver rejected")
	}
	mod.Replace = &debug.Module{Path: "../local"}
	if d.Linked(info) {
		t.Fatal("replacement claimed the locked driver identity")
	}
	mod.Replace = nil
	mod.Sum = "h1:other"
	if d.Linked(info) {
		t.Fatal("different module checksum accepted")
	}
}
