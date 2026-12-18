package manager

import (
	"bytes"
	"debug/elf"
	"debug/pe"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var nativeArch = hostArch()

// HostPlatform describes the server, which can differ from the panel build.
func HostPlatform() string { return runtime.GOOS + "/" + nativeArch }

func inspectProgram(path string) (string, error) {
	return inspectFor(path, runtime.GOOS, nativeArch)
}

// Inspect fixed-size headers only. Never run an upload or load its sections.
// The readiness check still decides whether dependencies and runtimes work.
func inspectFor(path, system, cpu string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	var head [64]byte
	n, readErr := f.ReadAt(head[:], 0)
	if readErr != nil && readErr != io.EOF {
		return "", readErr
	}
	target := system + "/" + cpu
	var format, arch string
	switch {
	case string(head[:2]) == "MZ":
		format = "windows"
		arch, err = inspectPE(f, info.Size(), head[:])
	case string(head[:4]) == elf.ELFMAG:
		format = "linux"
		arch, err = inspectELF(head[:n], info.Size())
	case string(head[:2]) == "#!":
		interpreter, _, _ := bytes.Cut(head[2:n], []byte{'\n'})
		if len(bytes.TrimSpace(interpreter)) == 0 {
			return "", fmt.Errorf("脚本没有指定解释器，请选择适用于 %s 的程序", target)
		}
		format, arch = "linux", "script"
	case n > 0 && system == "windows" && !strings.EqualFold(filepath.Ext(path), ".exe"):
		// Keep existing non-EXE launchers, including .bat and .cmd.
		format, arch = "windows", "script"
	default:
		return "", fmt.Errorf("无法识别程序文件，请选择适用于 %s 的可执行文件", target)
	}
	if err != nil {
		return "", fmt.Errorf("%w，请选择适用于 %s 的可执行文件", err, target)
	}
	platform := format + "/" + arch
	if format != system || !compatibleCPU(system, cpu, arch) {
		return "", fmt.Errorf("程序适用于 %s，本机是 %s，请选择匹配的版本", platform, target)
	}
	return platform, nil
}

func compatibleCPU(system, host, program string) bool {
	// Allow potentially supported configurations such as .NET AnyCPU (I386)
	// and 32-bit Linux programs. Their runtime support varies by machine.
	return program == "script" || program == host ||
		host == "amd64" && program == "386" ||
		host == "arm64" && (program == "arm" || system == "windows" && (program == "amd64" || program == "386"))
}

func peArch(machine uint16) string {
	switch machine {
	case pe.IMAGE_FILE_MACHINE_AMD64:
		return "amd64"
	case pe.IMAGE_FILE_MACHINE_I386:
		return "386"
	case pe.IMAGE_FILE_MACHINE_ARM64, 0xa641, 0xa64e: // ARM64EC and ARM64X
		return "arm64"
	case pe.IMAGE_FILE_MACHINE_ARM, pe.IMAGE_FILE_MACHINE_ARMNT:
		return "arm"
	}
	return ""
}

func inspectPE(f io.ReaderAt, size int64, dos []byte) (string, error) {
	le := binary.LittleEndian
	bad := errors.New("Windows 程序头部损坏或不完整")
	if size < 64 {
		return "", bad
	}
	offset := int64(le.Uint32(dos[60:]))
	var h [26]byte // PE signature, COFF header and optional header magic
	if offset < 64 || offset > size-int64(len(h)) {
		return "", bad
	}
	if _, err := f.ReadAt(h[:], offset); err != nil || string(h[:4]) != "PE\x00\x00" {
		return "", bad
	}
	flags := le.Uint16(h[22:])
	if flags&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 || flags&pe.IMAGE_FILE_DLL != 0 {
		return "", errors.New("该 Windows 文件不是可直接启动的程序")
	}
	machine := le.Uint16(h[4:])
	arch := peArch(machine)
	if arch == "" {
		return "", fmt.Errorf("不支持该 Windows 程序的处理器类型 0x%04x", machine)
	}
	sections, opt := int64(le.Uint16(h[6:])), int64(le.Uint16(h[20:]))
	magic := le.Uint16(h[24:])
	if sections == 0 || offset+24+opt+40*sections > size {
		return "", bad
	}
	if arch == "amd64" || arch == "arm64" {
		if magic != 0x20b || opt < 112 {
			return "", bad
		}
	} else if magic != 0x10b || opt < 96 {
		return "", bad
	}
	return arch, nil
}

func inspectELF(h []byte, size int64) (string, error) {
	bad := errors.New("Linux 程序头部损坏或不完整")
	le := binary.LittleEndian
	if len(h) < 64 || h[elf.EI_VERSION] != 1 || h[elf.EI_DATA] != byte(elf.ELFDATA2LSB) || le.Uint32(h[20:]) != 1 {
		return "", bad
	}
	switch elf.OSABI(h[elf.EI_OSABI]) {
	case elf.ELFOSABI_NONE, elf.ELFOSABI_LINUX, elf.ELFOSABI_ARM:
	default:
		return "", errors.New("该 ELF 文件不适用于 Linux")
	}
	if t := elf.Type(le.Uint16(h[16:])); t != elf.ET_EXEC && t != elf.ET_DYN {
		return "", errors.New("该 ELF 文件不是可直接启动的程序")
	}
	var arch string
	switch machine := elf.Machine(le.Uint16(h[18:])); machine {
	case elf.EM_X86_64:
		arch = "amd64"
	case elf.EM_386:
		arch = "386"
	case elf.EM_AARCH64:
		arch = "arm64"
	case elf.EM_ARM:
		arch = "arm"
	default:
		return "", fmt.Errorf("不支持该 Linux 程序的处理器类型 0x%04x", uint16(machine))
	}
	// Check the declared program header table fits without allocating it.
	var off uint64
	var header, entry int
	switch elf.Class(h[elf.EI_CLASS]) {
	case elf.ELFCLASS32:
		header, entry, off = 52, 32, uint64(le.Uint32(h[28:]))
	case elf.ELFCLASS64:
		if arch == "386" || arch == "arm" {
			return "", bad
		}
		header, entry, off = 64, 56, le.Uint64(h[32:])
	default:
		return "", bad
	}
	table := h[header-12:]
	count := uint64(le.Uint16(table[4:]))
	if int(le.Uint16(table)) != header || int(le.Uint16(table[2:])) != entry ||
		count == 0 || off < uint64(header) || off > uint64(size) || count*uint64(entry) > uint64(size)-off {
		return "", bad
	}
	return arch, nil
}
