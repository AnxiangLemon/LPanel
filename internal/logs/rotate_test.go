package logs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRotateWithLiveWriter(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.out.log")
	prefix := strings.Repeat("line\n", 300000) // cross a copy chunk boundary
	write(t, p, prefix)
	live, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	writer, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	// The writer has advanced beyond the size seen at the start of rotation.
	if _, err = writer.WriteString("tail\n"); err != nil {
		t.Fatal(err)
	}
	if err = copyAndTruncate(t.Context(), live, int64(len(prefix)), 2); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p + ".1"); err != nil || string(b) != prefix+"tail\n" {
		t.Fatalf("bad archive: %d bytes, %v", len(b), err)
	}
	if _, err = writer.WriteString("next\n"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "next\n" {
		t.Fatalf("writer lost its output: %q, %v", b, err)
	}
}

func TestRotationAbortsBeforeShifting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.out.log")
	data := strings.Repeat("L", 2<<20)
	write(t, p, data)
	write(t, p+".1", "previous")
	live, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = copyAndTruncate(ctx, live, int64(len(data)), 2); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// The writer added more than the catch-up budget during staging.
	if err = copyAndTruncate(t.Context(), live, 100, 2); err == nil {
		t.Fatal("unbounded log growth during rotation")
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != data {
		t.Fatal("active log changed", err)
	}
	if b, err := os.ReadFile(p + ".1"); err != nil || string(b) != "previous" {
		t.Fatal("old archive changed", err)
	}
	if files, err := os.ReadDir(filepath.Dir(p)); err != nil || len(files) != 2 {
		t.Fatal("left temporary files", files, err)
	}
}

func TestRotationFailurePreservesLiveFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.out.log")
	write(t, p, "keep me")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := RotateContext(ctx, p, 1, 2); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	write(t, filepath.Join(p+".1", "blocked"), "blocked")
	if err := Rotate(p, 1, 2); err == nil {
		t.Fatal("archive creation should fail")
	}
	if b, err := os.ReadFile(filepath.Join(p+".1", "blocked")); err != nil || string(b) != "blocked" {
		t.Fatal("unexpected change to unrelated directory", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "keep me" {
		t.Fatal(string(b), err)
	}
}

func TestRotationBlockedArchive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.out.log")
	write(t, p, "active")
	write(t, p+".1", "previous")
	write(t, filepath.Join(p+".2", "blocked"), "blocked")
	if err := Rotate(p, 1, 3); err == nil {
		t.Fatal("archive shift should fail")
	}
	if b, err := os.ReadFile(p + ".1"); err != nil || string(b) != "previous" {
		t.Fatal("overwrote an archive that could not be moved", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "active" {
		t.Fatal("truncated active file", err)
	}
}

func TestTrimConsoleArchives(t *testing.T) {
	dir := t.TempDir()
	names := map[string]bool{"a.out.log": true, "b.out.log": true}
	path := func(name string) string { return filepath.Join(dir, name) }
	untouched := []string{"a.out.log", "b.out.log", "a.out.log.0", "a.out.log.01", "a.out.log.1.gz",
		"panel.log.1", "gate.log.1", "removed.out.log.1", "custom.log", "a.out.log.2/other"}
	for _, name := range untouched {
		write(t, path(name), "12345")
	}
	write(t, path("a.out.log.1"), "12345")
	write(t, path("b.out.log.3"), "12345")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path("b.out.log.3"), old, old); err != nil {
		t.Fatal(err)
	}
	trim := func(max int64, wantOver bool) {
		t.Helper()
		if over, err := TrimArchives(t.Context(), dir, names, max); err != nil || over != wantOver {
			t.Fatalf("max=%d, over=%t, err=%v", max, over, err)
		}
	}
	trim(0, false)
	trim(20, false)
	if _, err := os.Stat(path("b.out.log.3")); err != nil {
		t.Fatal(err)
	}
	trim(15, false)
	if _, err := os.Stat(path("b.out.log.3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oldest archive not removed")
	}
	if _, err := os.Stat(path("a.out.log.1")); err != nil {
		t.Fatal("removed more than necessary", err)
	}
	trim(9, true)
	if _, err := os.Stat(path("a.out.log.1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("last archive not removed")
	}
	for _, name := range untouched {
		if b, err := os.ReadFile(path(name)); err != nil || string(b) != "12345" {
			t.Fatalf("unexpected change to %s: %v", name, err)
		}
	}
}
