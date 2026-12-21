package manager

import (
	"debug/elf"
	"encoding/binary"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"lpanel/internal/config"
	"lpanel/internal/process"
)

func TestLinuxPlainScriptAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("changing UID needs root")
	}
	if u, err := user.Lookup("nobody"); err != nil || u.Uid == "0" {
		t.Skip("no unprivileged nobody user")
	}
	dir, err := os.MkdirTemp("", "lpanel-script-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "app")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0o711); err != nil {
		t.Fatal(err)
	}
	cfg := config.Project{Exe: exe, Workdir: dir, Linux: config.Linux{User: "nobody"}}
	if err := checkLaunchAccess(cfg, exe); err == nil || !strings.Contains(err.Error(), "读取") {
		t.Fatalf("accepted unreadable script: %v", err)
	}
	if err := os.Chmod(exe, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkLaunchAccess(cfg, exe); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxInterpreter(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "app")
	write := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(exe, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write([]byte("#!/bin/sh\nexit 0\n"))
	check := func() error { return checkInterpreter(&process.Spec{Exe: exe, Dir: dir}) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	write([]byte("#! ./absent -x\nexit 0\n"))
	if err := check(); err == nil || !strings.Contains(err.Error(), "absent") {
		t.Fatalf("accepted missing script interpreter: %v", err)
	}
	for _, machine := range []elf.Machine{elf.EM_386, elf.EM_X86_64} {
		data := sampleELF(machine)
		le := binary.LittleEndian
		path := []byte("./loader\x00")
		if machine == elf.EM_386 {
			le.PutUint32(data[52:], uint32(elf.PT_INTERP))
			le.PutUint32(data[56:], uint32(len(data)))
			le.PutUint32(data[68:], uint32(len(path)))
		} else {
			le.PutUint32(data[64:], uint32(elf.PT_INTERP))
			le.PutUint64(data[72:], uint64(len(data)))
			le.PutUint64(data[96:], uint64(len(path)))
		}
		write(append(data, path...))
		if err := check(); err == nil || !strings.Contains(err.Error(), "loader") {
			t.Fatalf("missing %s loader: %v", machine, err)
		}
		loader := filepath.Join(dir, "loader")
		if err := os.WriteFile(loader, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := check(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(loader); err != nil {
			t.Fatal(err)
		}
	}
}
