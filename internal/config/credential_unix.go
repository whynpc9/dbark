//go:build unix

package config

import (
	"os"
	"syscall"
)

func privateFile(_ *os.File, info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Geteuid()) && (info.Mode().Perm() == 0400 || info.Mode().Perm() == 0600)
}
