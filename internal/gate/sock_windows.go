package gate

import (
	"os"
	"path/filepath"
	"syscall"
)

// exclusive stops another program from sharing the entry port, which Windows
// allows by default for more specific addresses.
func exclusive(_, _ string, c syscall.RawConn) (err error) {
	const soExclusiveAddrUse = ^syscall.SO_REUSEADDR
	if cerr := c.Control(func(fd uintptr) {
		err = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, soExclusiveAddrUse, 1)
	}); cerr != nil {
		return cerr
	}
	return err
}

// sharedTemp is the same for the service account and the desktop user.
func sharedTemp() string { return filepath.Join(os.Getenv("SystemRoot"), "Temp") }
