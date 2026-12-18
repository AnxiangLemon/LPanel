//go:build !windows

package gate

import (
	"os"
	"syscall"
)

func exclusive(_, _ string, _ syscall.RawConn) error { return nil }

func sharedTemp() string { return os.TempDir() }
