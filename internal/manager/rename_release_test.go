package manager

import (
	"archive/zip"
	"bytes"
	"debug/pe"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestArchiveProgramName(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	u := b.m.all()[0]
	_, err := u.ensureRelease(b.p)
	b.must(err)
	b.must(os.Remove(b.p.Exe))
	exe := filepath.Base(b.p.Exe)
	name := "new-version"
	program := []byte("#!/bin/sh\nexit 0\n")
	if runtime.GOOS == "windows" {
		name = "new-version.EXE"
		program = samplePE(pe.IMAGE_FILE_MACHINE_I386)
	}
	upload := func(files map[string][]byte) (Release, error) {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for path, data := range files {
			f, err := z.Create(path)
			b.must(err)
			_, err = f.Write(data)
			b.must(err)
		}
		b.must(z.Close())
		return b.m.Upload(b.p.ID, me, &buf, "build.zip", "")
	}
	for _, c := range []struct {
		files map[string][]byte
		want  string
	}{
		{map[string][]byte{"settings.json": []byte("{}"), "lib.dll": program, "lib.so.1": program}, "没有找到"},
		{map[string][]byte{"bin/inner/" + name: program}, "没有找到"},
		{map[string][]byte{name: program, "helper-" + name: program}, "多个"},
		{map[string][]byte{exe: []byte("not a program"), name: program}, "无法识别"},
		{map[string][]byte{exe + "/config": []byte("test"), name: program}, "目录"},
	} {
		if _, err := upload(c.files); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("expected %q, got %v", c.want, err)
		}
	}
	if len(u.loadReleases()) != 1 {
		t.Fatal("invalid archives added a release")
	}
	helper := append(bytes.Clone(program), "helper"...)
	r, err := upload(map[string][]byte{exe: program, name: helper})
	b.must(err)
	got, err := os.ReadFile(u.exeIn(b.p, r.ID))
	b.must(err)
	if !bytes.Equal(got, program) {
		t.Fatal("exact name did not take precedence")
	}
	r, err = upload(map[string][]byte{"site/" + name: program, "site/config.json": []byte("{}")})
	b.must(err)
	path := u.exeIn(b.p, r.ID)
	got, err = os.ReadFile(path)
	b.must(err)
	cfg, err := os.ReadFile(filepath.Join(filepath.Dir(path), "config.json"))
	b.must(err)
	if !bytes.Equal(got, program) || string(cfg) != "{}" || r.File != "build.zip" {
		t.Fatal("automatic rename changed the program, config or upload name")
	}
	for _, file := range []string{b.p.Exe, filepath.Join(filepath.Dir(path), name)} {
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected file %s: %v", file, err)
		}
	}
}

func TestRename7zProgram(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	u := b.m.all()[0]
	cfg := b.p
	cfg.Exe = filepath.Join(cfg.Workdir, "registered"+filepath.Ext(cfg.Exe))
	data, err := os.ReadFile(filepath.Join("testdata", "site.7z"))
	b.must(err)
	r, err := u.importFile(cfg, bytes.NewReader(data), "another-name.7z", "")
	b.must(err)
	if _, err := inspectProgram(u.exeIn(cfg, r.ID)); err != nil {
		t.Fatal("missing registered program:", err)
	}
	if _, err := os.Stat(u.exeIn(b.p, r.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expected a rename, not two copies:", err)
	}
}
