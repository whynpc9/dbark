//go:build windows

package config

import (
	"os"

	"github.com/whynpc9/dbark/internal/artifact"
)

func privateFile(f *os.File, st os.FileInfo) bool { return artifact.Restricted(f, st) }
