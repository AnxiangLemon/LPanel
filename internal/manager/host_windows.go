package manager

import (
	"runtime"

	"golang.org/x/sys/windows"
)

func hostArch() string {
	// The panel itself may be running under WOW64 or x64 emulation.
	var process, native uint16
	if windows.IsWow64Process2(windows.CurrentProcess(), &process, &native) == nil {
		if arch := peArch(native); arch != "" {
			return arch
		}
	}
	return runtime.GOARCH
}
