package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/pe"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUploadTarGz(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	u := b.m.all()[0]
	first, err := u.ensureRelease(b.p)
	b.must(err)
	program := []byte("#!/bin/sh\nexit 0\n")
	if runtime.GOOS == "windows" {
		program = samplePE(pe.IMAGE_FILE_MACHINE_I386)
	}
	// Exercise both "tar -czf build.tar.gz -C dist ." and a single wrapper directory.
	pack := func(dir string, extra *tar.Header) []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		write := func(name string, mode int64, content []byte) {
			b.must(tw.WriteHeader(&tar.Header{Name: dir + name, Mode: mode, Size: int64(len(content))}))
			_, err := tw.Write(content)
			b.must(err)
		}
		b.must(tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}))
		write("new-name"+filepath.Ext(b.p.Exe), 0o644, program)
		write("bin/helper", 0o755, []byte("helper"))
		write("static/首页.html", 0o644, []byte("ok"))
		if extra != nil {
			b.must(tw.WriteHeader(extra))
		}
		b.must(tw.Close())
		// GNU tar pads the stream to a record boundary after its end marker.
		_, err := gz.Write(make([]byte, 1024))
		b.must(err)
		b.must(gz.Close())
		return buf.Bytes()
	}
	upload := func(name string, data []byte) (Release, error) {
		return b.m.Upload(b.p.ID, me, bytes.NewReader(data), name, "v2")
	}
	flat := pack("./", nil)
	badCRC := bytes.Clone(flat)
	badCRC[len(badCRC)-8] ^= 1
	for name, bad := range map[string][]byte{
		"raw":       program,
		"truncated": flat[:len(flat)-4],
		"checksum":  badCRC,
		"outside":   pack("./", &tar.Header{Name: "../outside"}),
		"symlink":   pack("./", &tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "bin/helper"}),
		"hardlink":  pack("./", &tar.Header{Name: "link", Typeflag: tar.TypeLink, Linkname: "bin/helper"}),
		"fifo":      pack("./", &tar.Header{Name: "pipe", Typeflag: tar.TypeFifo}),
	} {
		if _, err := upload(name+".tar.gz", bad); err == nil {
			t.Errorf("accepted invalid tar.gz: %s", name)
		}
	}
	if releases := u.loadReleases(); len(releases) != 1 || releases[0].ID != first.ID {
		t.Fatal("failed tar uploads changed the version list")
	}
	for name, data := range map[string][]byte{"build.TAR.GZ": flat, "wrapped.TgZ": pack("site/", nil)} {
		r, err := upload(name, data)
		b.must(err)
		if r.File != name || r.Reused || r.ID == first.ID || b.view().Release != first.ID {
			t.Fatalf("unexpected uploaded or active version: %+v", r)
		}
		path := u.exeIn(b.p, r.ID)
		for file, want := range map[string][]byte{
			filepath.Base(path): program,
			"bin/helper":        []byte("helper"),
			"static/首页.html":    []byte("ok"),
		} {
			f := filepath.Join(filepath.Dir(path), file)
			got, err := os.ReadFile(f)
			b.must(err)
			if !bytes.Equal(got, want) {
				t.Errorf("incorrect contents of %s", file)
			}
			if runtime.GOOS == "linux" {
				st, err := os.Stat(f)
				b.must(err)
				if executable := st.Mode().Perm()&0o100 != 0; executable != (file != "static/首页.html") {
					t.Errorf("unexpected permissions %v for %s", st.Mode(), file)
				}
			}
		}
		again, err := upload("copy.tgz", data)
		b.must(err)
		if !again.Reused || again.ID != r.ID {
			t.Fatalf("duplicate tar.gz upload was not reused: %+v", again)
		}
	}
}

// A large tar entry must be rejected by its header before reading the body.
func TestTarGzOutputBudget(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "large", Size: maxUnpacked + 1}); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	name := filepath.Join(dir, "large.tar.gz")
	if err := os.WriteFile(name, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unpack(name, dir, archiveExt(name)); err == nil || !strings.Contains(err.Error(), "4 GB") {
		t.Fatalf("expected unpacked size limit, got %v", err)
	}
}
