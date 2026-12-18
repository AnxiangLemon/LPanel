//go:build !windows

package store

import (
	"os"
	"syscall"
)

// PrivateDir creates a directory only the current account can open.
func PrivateDir(path string) error { return os.MkdirAll(path, 0o700) }

// Lock keeps a second panel from managing the same directory. The lock ends
// with the process.
func Lock(path string) (*os.File, bool) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, false
	}
	return f, true
}
