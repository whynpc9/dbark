// Command probe-builds inspects cross-built executables without running them.
package main

import (
	"debug/buildinfo"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/source"
)

var targetDrivers []profile.Driver

type build struct {
	Platform  string   `json:"platform"`
	Toolchain string   `json:"toolchain"`
	CGO       string   `json:"cgo_enabled"`
	SHA256    string   `json:"executable_sha256"`
	Imports   []string `json:"imported_libraries"`
}

func main() {
	native := flag.String("native-dir", "", "check both staged release executables on this platform")
	flag.Parse()
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if *native != "" {
		programs := map[string]build{}
		for _, name := range []string{"dbark", "adapter-probe"} {
			b, err := inspect(*native, name, runtime.GOOS, runtime.GOARCH)
			if err != nil {
				log.Fatal(err)
			}
			programs[name] = b
		}
		if err := enc.Encode(programs); err != nil {
			log.Fatal(err)
		}
		return
	}
	var builds []build
	for _, platform := range []string{"linux", "windows", "darwin"} {
		for _, arch := range []string{"amd64", "arm64"} {
			b, err := inspect(filepath.Join("bin", platform+"-"+arch), "adapter-probe", platform, arch)
			if err != nil {
				log.Fatal(err)
			}
			builds = append(builds, b)
		}
	}
	if err := enc.Encode(builds); err != nil {
		log.Fatal(err)
	}
}

func inspect(dir, name, platform, arch string) (build, error) {
	var b build
	path := filepath.Join(dir, name)
	if platform == "windows" {
		path += ".exe"
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return b, err
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["GOOS"] != platform || settings["GOARCH"] != arch || settings["CGO_ENABLED"] != "0" {
		return b, fmt.Errorf("unexpected build settings in %s", path)
	}
	for _, kind := range []string{source.Postgres, source.SQLServer} {
		d, _ := source.Driver(kind)
		if !d.Linked(info) {
			return b, fmt.Errorf("%s driver missing or modified in %s", kind, path)
		}
	}
	for _, d := range targetDrivers {
		if !d.Linked(info) {
			return b, fmt.Errorf("%s driver missing or modified in %s", d.Module, path)
		}
	}
	b.Platform, b.Toolchain, b.CGO = platform+"/"+arch, info.GoVersion, settings["CGO_ENABLED"]
	b.SHA256, err = profile.FileSHA256(path)
	if err != nil {
		return b, err
	}
	b.Imports = []string{}
	switch platform {
	case "linux":
		f, err := elf.Open(path)
		if err != nil {
			return b, err
		}
		defer f.Close()
		libs, err := f.ImportedLibraries()
		if err != nil || len(libs) != 0 || f.Section(".interp") != nil {
			return b, fmt.Errorf("expected static ELF for %s, got %v, %v", path, libs, err)
		}
	case "windows":
		f, err := pe.Open(path)
		if err != nil {
			return b, err
		}
		defer f.Close()
		// debug/pe.ImportedLibraries is a stub. Use the import symbols.
		symbols, err := f.ImportedSymbols()
		if err != nil || len(symbols) == 0 {
			return b, fmt.Errorf("cannot inspect PE imports in %s", path)
		}
		for _, s := range symbols {
			_, lib, ok := strings.Cut(s, ":")
			if !ok || lib == "" {
				return b, fmt.Errorf("bad PE import in %s", path)
			}
			b.Imports = append(b.Imports, lib)
		}
	case "darwin":
		f, err := macho.Open(path)
		if err != nil {
			return b, err
		}
		defer f.Close()
		b.Imports, err = f.ImportedLibraries()
		if err != nil || len(b.Imports) == 0 {
			return b, fmt.Errorf("cannot inspect Mach-O imports in %s", path)
		}
	}
	slices.Sort(b.Imports)
	b.Imports = slices.Compact(b.Imports)
	return b, nil
}
