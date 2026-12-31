package spool

import (
	"os"
	"strings"

	"github.com/whynpc9/dbark/internal/artifact"
	"golang.org/x/sys/windows"
)

func lock(root *os.Root) (func() error, error) {
	name, err := windows.UTF16PtrFromString("Local\\DBArkExport-" + artifact.SHA256([]byte(strings.ToUpper(root.Name()))))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateMutex(nil, false, name)
	if err != nil {
		if handle != 0 {
			windows.CloseHandle(handle)
		}
		return nil, err
	}
	return func() error { return windows.CloseHandle(handle) }, nil
}
