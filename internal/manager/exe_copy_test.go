package manager

import (
	"context"
	"debug/pe"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPrepareExeCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "releases", "site", "v2", "site.exe")
	dest := filepath.Join(dir, "app", "site.exe")
	for _, p := range []string{src, dest} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	body := []byte("#!/bin/sh\nexit 0\n")
	if runtime.GOOS == "windows" {
		body = samplePE(pe.IMAGE_FILE_MACHINE_I386)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(src, body)
	write(dest, []byte("old"))
	tmp, err := prepareExeCopy(t.Context(), dir, src, dest)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(tmp) != filepath.Dir(dest) || !same(src, tmp) {
		t.Fatal("did not stage the full program beside the destination")
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "old" {
		t.Fatal("destination changed before commit")
	}
	if err := os.Rename(tmp, dest); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(dest); err != nil || st.Mode().Perm() != 0o700 {
			t.Fatal("lost executable permissions")
		}
	}
	if tmp, err := prepareExeCopy(t.Context(), dir, src, dest); err != nil || tmp != "" {
		t.Fatalf("unexpected rewrite of identical file: %q, %v", tmp, err)
	}
	write(src, []byte("broken"))
	if _, err := prepareExeCopy(t.Context(), dir, src, dest); err == nil {
		t.Fatal("accepted invalid source")
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != string(body) {
		t.Fatal("failed copy changed the standalone program")
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	write(src, body)
	if tmp, err := prepareExeCopy(t.Context(), dir, src, dest); err != nil || !same(src, tmp) {
		t.Fatalf("could not recreate deleted standalone program: %v", err)
	}
}

// Cancel once the staging file exists, without racing a background timer.
type cancelStagedCopy struct {
	context.Context
	cancel context.CancelFunc
	dir    string
}

func (c cancelStagedCopy) Err() error {
	if entries, err := os.ReadDir(c.dir); err == nil && len(entries) > 1 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestCancelExeCopy(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "app.exe")
	if err := os.WriteFile(dest, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tmp, err := prepareExeCopy(cancelStagedCopy{ctx, cancel, dir}, dir, src, dest)
	if !errors.Is(err, context.Canceled) || tmp != "" {
		t.Fatalf("expected cancelled copy, got %q, %v", tmp, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("staging file left behind: %v, %v", entries, err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "old" {
		t.Fatal("cancelled copy changed the standalone program")
	}
	if sameContext(ctx, src, src) {
		t.Fatal("comparison ignored cancellation")
	}
}

func TestValidateExeTarget(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"app", "releases", "data", "bin", "logs"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := validateExeTarget(dir, self); err == nil {
		t.Error("accepted running panel")
	}
	for _, name := range []string{
		"app", "missing/app.exe", "releases/app.exe", "data/app.exe", "bin/app.exe", "logs/app.exe",
		"config.toml", "projects.toml", "projects.toml.bak",
	} {
		if err := validateExeTarget(dir, filepath.Join(dir, name)); err == nil {
			t.Errorf("accepted protected or invalid path %q", name)
		}
	}
	if runtime.GOOS == "windows" {
		if err := validateExeTarget(dir, filepath.Join(dir, "ReLeAsEs", "app.exe")); err == nil {
			t.Error("accepted case variant of releases")
		}
	}
	t.Run("hardlink", func(t *testing.T) {
		config := filepath.Join(dir, "projects.toml")
		if err := os.WriteFile(config, []byte("project"), 0o600); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(dir, "app", "other.exe")
		if err := os.Link(config, alias); err != nil {
			t.Skip(err)
		}
		if err := validateExeTarget(dir, alias); err == nil {
			t.Error("accepted alias of projects.toml")
		}
	})
	t.Run("links", func(t *testing.T) {
		alias := filepath.Join(dir, "app", "alias")
		if err := os.Symlink(filepath.Join(dir, "releases"), alias); err != nil {
			t.Skip(err)
		}
		if err := validateExeTarget(dir, filepath.Join(alias, "app.exe")); err == nil {
			t.Error("accepted alias of releases")
		}
		link := filepath.Join(dir, "app", "site.exe")
		if err := os.Symlink(filepath.Join(dir, "missing"), link); err != nil {
			t.Fatal(err)
		}
		if err := validateExeTarget(dir, link); err == nil {
			t.Error("accepted dangling symlink")
		}
	})
}
