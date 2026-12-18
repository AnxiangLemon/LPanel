package manager

import (
	"runtime"

	"golang.org/x/sys/unix"
)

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
