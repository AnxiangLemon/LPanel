package manager

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"

	"lpanel/internal/process"
)

// Read the kernel's interpreter path without invoking the uploaded program
// or its loader. A plain (non-release) project may be execute-only.
func checkInterpreter(s *process.Spec) error {
	if st, err := os.Stat(s.Exe); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("找不到可执行文件：%s", s.Exe)
	}
	f, err := os.Open(s.Exe)
	if os.IsPermission(err) {
		return nil // leave execute-only programs to the account's X_OK check
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var head [256]byte
	n, err := f.ReadAt(head[:], 0)
	if err != nil && err != io.EOF {
		return err
	}
	var path string
	if string(head[:2]) == "#!" {
		s.ReadFiles = append(s.ReadFiles, s.Exe) // the interpreter reads the script
		line, _, _ := bytes.Cut(head[2:n], []byte{'\n'})
		line = bytes.TrimLeft(line, " \t")
		if i := bytes.IndexAny(line, " \t"); i >= 0 {
			line = line[:i]
		}
		path = string(line)
	} else if n >= 64 && string(head[:4]) == elf.ELFMAG {
		le := binary.LittleEndian
		off, count, size := le.Uint64(head[32:]), le.Uint16(head[56:]), 56
		if head[elf.EI_CLASS] == byte(elf.ELFCLASS32) {
			off, count, size = uint64(le.Uint32(head[28:])), le.Uint16(head[44:]), 32
		}
		if int(count)*size > 65536 {
			return fmt.Errorf("Linux 程序头过大，无法启动")
		}
		table := make([]byte, int(count)*size)
		if _, err := f.ReadAt(table, int64(off)); err != nil {
			return err
		}
		for ; len(table) > 0; table = table[size:] {
			if le.Uint32(table) != uint32(elf.PT_INTERP) {
				continue
			}
			var start, length uint64
			if size == 32 {
				start, length = uint64(le.Uint32(table[4:])), uint64(le.Uint32(table[16:]))
			} else {
				start, length = le.Uint64(table[8:]), le.Uint64(table[32:])
			}
			if length < 2 || length > 4096 {
				return fmt.Errorf("Linux 动态加载器路径无效")
			}
			buf := make([]byte, length)
			if _, err := f.ReadAt(buf, int64(start)); err != nil || buf[length-1] != 0 {
				return fmt.Errorf("Linux 动态加载器路径不完整")
			}
			path = string(buf[:length-1])
			break
		}
	}
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.Dir, path)
	}
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
		return fmt.Errorf("依赖的解释器或动态加载器不存在或不可执行：%q", path)
	}
	s.Interpreter = path
	return nil
}

func diskAvailable(dir string) (uint64, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return 0, err
	}
	// Exclude blocks reserved for the system.
	return fs.Bavail * uint64(fs.Bsize), nil
}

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
