package manager

import (
	"os"
	"runtime"

	"golang.org/x/sys/windows"

	"lpanel/internal/process"
)

func checkInterpreter(*process.Spec) error { return nil }

func diskAvailable(dir string) (uint64, error) {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var available uint64
	err = windows.GetDiskFreeSpaceEx(path, &available, nil, nil)
	return available, err
}

// Keep the temporary copy writable so it can be discarded if a rename fails.
func setExePermissions(*os.File, os.FileInfo, os.FileMode) error { return nil }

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
