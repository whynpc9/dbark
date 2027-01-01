package main

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/profile"
)

// The live observation must identify the very binary inspected for this
// platform. Cross builds alone say nothing about real server behavior.
func TestPublishedTargetBuilds(t *testing.T) {
	for _, target := range []string{"kingbasees", "oceanbase_mysql"} {
		t.Run(target, func(t *testing.T) {
			root := filepath.Join("../../../evidence/targets", target)
			report, err := profile.Read(filepath.Join(root, "profile.json"))
			if err != nil {
				t.Fatal(err)
			}
			env := report.Profile.Environment
			raw, err := os.ReadFile(filepath.Join(root, "builds.json"))
			if err != nil {
				t.Fatal(err)
			}
			var builds []build
			if err := artifact.Decode(raw, &builds); err != nil {
				t.Fatal(err)
			}
			want := map[string]bool{"linux/amd64": true, "linux/arm64": true, "windows/amd64": true, "windows/arm64": true, "darwin/amd64": true, "darwin/arm64": true}
			live := env.OS + "/" + env.Arch
			if env.Adapter != target || !want[live] || env.CGO != "0" {
				t.Fatal("unrecognized target environment")
			}
			for _, b := range builds {
				sum, err := hex.DecodeString(b.SHA256)
				if err != nil || len(sum) != 32 || !want[b.Platform] || b.CGO != env.CGO || b.Toolchain != env.Toolchain {
					t.Fatal("invalid or duplicate platform", b.Platform)
				}
				if b.Platform == live && b.SHA256 != report.Evidence.ExecutableSHA256 {
					t.Fatal("probe differs from the measured binary", live)
				}
				delete(want, b.Platform)
			}
			if len(want) != 0 {
				t.Fatal("missing target builds", want)
			}
		})
	}
}
