package manager

import (
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// A panel running as root should not take a private executable away from
// the account that runs it independently.
func setExePermissions(f *os.File, old os.FileInfo, mode os.FileMode) error {
	if old != nil {
		if owner, ok := old.Sys().(*syscall.Stat_t); ok {
			if err := f.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
				return err
			}
		}
	}
	return f.Chmod(mode)
}

func hostArch() string {
	var u unix.Utsname
	if unix.Uname(&u) == nil {
		switch unix.ByteSliceToString(u.Machine[:]) {
		case "x86_64":
			return "amd64"
		case "aarch64":
			return "arm64"
		}
	}
	return runtime.GOARCH
}
