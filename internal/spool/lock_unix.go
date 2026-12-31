//go:build unix

package spool

import (
	"os"

	"golang.org/x/sys/unix"
)

func lock(root *os.Root) (func() error, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f.Close, nil
}
