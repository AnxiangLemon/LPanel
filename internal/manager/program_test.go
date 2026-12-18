package manager

import (
	"debug/elf"
	"debug/pe"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Minimal headers and empty tables. These fixtures are inspected, never run.
func samplePE(machine uint16) []byte {
	b := make([]byte, 512)
	le := binary.LittleEndian
	copy(b, "MZ")
	le.PutUint32(b[60:], 128)
	h := b[128:]
	copy(h, "PE\x00\x00")
	le.PutUint16(h[4:], machine)
	le.PutUint16(h[6:], 1)
	le.PutUint16(h[22:], pe.IMAGE_FILE_EXECUTABLE_IMAGE)
	if machine == pe.IMAGE_FILE_MACHINE_I386 {
		le.PutUint16(h[20:], 224)
		le.PutUint16(h[24:], 0x10b)
	} else {
		le.PutUint16(h[20:], 240)
		le.PutUint16(h[24:], 0x20b)
	}
	return b
}

func sampleELF(machine elf.Machine) []byte {
	b := make([]byte, 120)
	le := binary.LittleEndian
	copy(b, "\x7fELF\x02\x01\x01")
	le.PutUint16(b[16:], uint16(elf.ET_DYN)) // position independent executable
	le.PutUint16(b[18:], uint16(machine))
	le.PutUint32(b[20:], 1)
	if machine == elf.EM_386 || machine == elf.EM_ARM {
		b[4] = byte(elf.ELFCLASS32)
		le.PutUint32(b[28:], 52)
		le.PutUint16(b[40:], 52)
		le.PutUint16(b[42:], 32)
		le.PutUint16(b[44:], 1)
	} else {
		le.PutUint64(b[32:], 64)
		le.PutUint16(b[52:], 64)
		le.PutUint16(b[54:], 56)
		le.PutUint16(b[56:], 1)
	}
	return b
}

func TestInspectProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := inspectProgram(self); err != nil || got != runtime.GOOS+"/"+runtime.GOARCH {
		t.Fatalf("own binary on %s: got %q, %v", HostPlatform(), got, err)
	}
	if _, err := inspectProgram(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing file must remain distinguishable:", err)
	}
}

func TestProgramHeaders(t *testing.T) {
	win := samplePE(pe.IMAGE_FILE_MACHINE_AMD64)
	linux := sampleELF(elf.EM_X86_64)
	badOffset := samplePE(pe.IMAGE_FILE_MACHINE_AMD64)
	binary.LittleEndian.PutUint32(badOffset[60:], ^uint32(0))
	dll := samplePE(pe.IMAGE_FILE_MACHINE_AMD64)
	binary.LittleEndian.PutUint16(dll[128+22:], pe.IMAGE_FILE_EXECUTABLE_IMAGE|pe.IMAGE_FILE_DLL)
	badTable := sampleELF(elf.EM_X86_64)
	binary.LittleEndian.PutUint64(badTable[32:], ^uint64(0))
	dir := t.TempDir()
	for _, c := range []struct {
		name, host string
		body       []byte
		want, fail string
	}{
		{"site.exe", "windows/amd64", win, "windows/amd64", ""},
		{"portable.exe", "windows/amd64", samplePE(pe.IMAGE_FILE_MACHINE_I386), "windows/386", ""},
		{"emulated.exe", "windows/arm64", win, "windows/amd64", ""},
		{"batch.cmd", "windows/amd64", []byte("@echo off"), "windows/script", ""},
		{"site", "linux/amd64", linux, "linux/amd64", ""},
		{"arm64", "linux/arm64", sampleELF(elf.EM_AARCH64), "linux/arm64", ""},
		{"arm32", "linux/arm64", sampleELF(elf.EM_ARM), "linux/arm", ""},
		{"x86", "linux/amd64", sampleELF(elf.EM_386), "linux/386", ""},
		{"script", "linux/arm64", []byte("#!/bin/sh\n"), "linux/script", ""},
		{"badcpu.exe", "windows/amd64", samplePE(pe.IMAGE_FILE_MACHINE_ARM64), "", "windows/arm64"},
		{"badcpu", "linux/arm64", linux, "", "linux/amd64"},
		{"wrongos", "linux/amd64", win, "", "windows/amd64"},
		{"wrongos.cmd", "windows/amd64", linux, "", "linux/amd64"},
		{"dos.exe", "windows/amd64", win[:2], "", "损坏"},
		{"offset.exe", "windows/amd64", badOffset, "", "损坏"},
		{"library.exe", "windows/amd64", dll, "", "直接启动"},
		{"table.exe", "windows/amd64", win[:200], "", "不完整"},
		{"truncated", "linux/amd64", linux[:12], "", "损坏"},
		{"badtable", "linux/amd64", badTable, "", "损坏"},
		{"empty", "linux/amd64", nil, "", "无法识别"},
		{"noshell", "linux/amd64", []byte("#!\n"), "", "解释器"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(dir, c.name)
			if err := os.WriteFile(path, c.body, 0o600); err != nil {
				t.Fatal(err)
			}
			system, cpu, _ := strings.Cut(c.host, "/")
			got, err := inspectFor(path, system, cpu)
			if c.fail == "" {
				if err != nil || got != c.want {
					t.Fatalf("got %q, %v, want %q", got, err, c.want)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.fail) || !strings.Contains(err.Error(), c.host) {
				t.Fatalf("got %q, %v, want error naming %q and %q", got, err, c.fail, c.host)
			}
		})
	}
}
