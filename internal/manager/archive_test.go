package manager

import (
	"bytes"
	"debug/pe"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// testdata/site.7z is a solid LZMA2 archive of the three files below in site/.
// Built once with 7z a -m0=LZMA2 -ms=on -mtm=off site.7z site. No 7-Zip
// installation is needed to run the test. The sample programs are never run.
func TestUpload7z(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	u := b.m.all()[0]
	first, err := u.ensureRelease(b.p)
	b.must(err)
	data, err := os.ReadFile(filepath.Join("testdata", "site.7z"))
	b.must(err)
	files := map[string][]byte{
		"app":            []byte("#!/bin/sh\nexit 0\n"),
		"app.exe":        samplePE(pe.IMAGE_FILE_MACHINE_I386),
		"config/设置.toml": []byte("debug = false\n"),
	}
	want, other := "linux/script", "app.exe"
	if runtime.GOOS == "windows" {
		want, other = "windows/386", "app"
	}

	// Neither a truncated archive nor a raw executable named .7z is valid.
	for _, bad := range [][]byte{data[:32], files[filepath.Base(b.p.Exe)]} {
		if _, err := b.m.Upload(b.p.ID, me, bytes.NewReader(bad), "bad.7z", ""); err == nil {
			t.Fatal("accepted an invalid 7z archive")
		}
	}
	// Even a byte-for-byte match with the existing program needs archive checks.
	raw, err := os.ReadFile(b.p.Exe)
	b.must(err)
	if r, err := b.m.Upload(b.p.ID, me, bytes.NewReader(raw), "renamed.7z", ""); err == nil {
		t.Fatalf("accepted the original program as a 7z archive: %+v", r)
	}
	// A directory or a foreign program with the registered name must not
	// silently fall back to a different program in the same archive.
	for name, reason := range map[string]string{"config": "目录", other: "本机是"} {
		cfg := b.p
		cfg.Exe = filepath.Join(cfg.Workdir, name)
		if _, err := u.importFile(cfg, bytes.NewReader(data), "site.7z", ""); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected %q for %s, got %v", reason, name, err)
		}
	}
	if list := u.loadReleases(); len(list) != 1 || list[0].ID != first.ID {
		t.Fatalf("failed uploads changed the version list: %+v", list)
	}

	r, err := b.m.Upload(b.p.ID, me, bytes.NewReader(data), "site.7Z", "v2")
	b.must(err)
	if r.Platform != want || r.Reused || r.ID == first.ID || b.view().Release != first.ID {
		t.Fatalf("unexpected release or active version after upload: %+v", r)
	}
	dir := filepath.Dir(u.exeIn(b.p, r.ID))
	for name, content := range files {
		got, err := os.ReadFile(filepath.Join(dir, name))
		b.must(err)
		if !bytes.Equal(got, content) {
			t.Errorf("wrong extracted contents of %s", name)
		}
	}
	again, err := b.m.Upload(b.p.ID, me, bytes.NewReader(data), "copy.7z", "")
	b.must(err)
	if !again.Reused || again.ID != r.ID {
		t.Fatalf("duplicate upload was not reused: %+v", again)
	}
}

func TestArchiveExtraction(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	dst := extraction{root: root, left: 5}
	open := func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("ok")), nil
	}
	crc := crc32.ChecksumIEEE([]byte("ok"))
	if err := dst.add("first", 0, 2, crc, open); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		mode os.FileMode
		size uint64
		crc  uint32
	}{
		{`..\outside`, 0, 2, crc},
		{"link", os.ModeSymlink, 2, crc},
		{"wrong-crc", 0, 2, ^crc},
		{"long-read", 0, 1, 0},
		{"short-read", 0, 3, 0},
		{"first", 0, 2, crc}, // existing files must not be overwritten
	} {
		if err := dst.add(c.name, c.mode, c.size, c.crc, open); err == nil {
			t.Errorf("accepted invalid entry %q", c.name)
		}
	}
	if err := dst.add("last", 0, 2, crc, open); err != nil {
		t.Fatal(err)
	}
	if err := dst.add("too-many-bytes", 0, 2, crc, open); err == nil {
		t.Error("ignored cumulative unpacked size")
	}
}
