package manager

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreflightRechecksSelectedFiles(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p, u := b.p, b.m.all()[0]
	b.must(b.m.Start(p.ID, me))
	old := b.until("serving original version", routed)
	rid := b.upload(ver("v2", "aaaa", "ok"), "second")
	p.Update.RequiredFiles = []string{"data/index.html"}
	_, err := b.m.Put(p, me)
	b.must(err)
	if b.view().Pending {
		t.Fatal("changing required files should not restart the current program")
	}
	// Neither the working directory nor another release may satisfy the check.
	path := filepath.Join(filepath.Dir(u.exeIn(p, rid)), "data", "index.html")
	for _, dir := range []string{p.Workdir, filepath.Dir(u.exeIn(p, old.Release))} {
		b.must(os.MkdirAll(filepath.Join(dir, "data"), 0o755))
		b.must(os.WriteFile(filepath.Join(dir, "data", "index.html"), nil, 0o644))
	}
	if _, err := b.m.Preflight(p.ID, rid); err == nil || !strings.Contains(err.Error(), "data/index.html") {
		t.Fatalf("missing dependency: %v", err)
	}
	b.must(os.MkdirAll(filepath.Dir(path), 0o755))
	b.must(os.WriteFile(path, nil, 0o644))
	report, err := b.m.Preflight(p.ID, rid)
	b.must(err)
	if !strings.Contains(report.Summary, "磁盘") || report.Warnings == nil {
		t.Fatalf("missing preflight report: %+v", report)
	}
	b.must(os.Remove(path))
	if err := b.m.Deploy(p.ID, me, rid); err == nil || !strings.Contains(err.Error(), "data/index.html") {
		t.Fatalf("file vanished after preview, got %v", err)
	}
	if v := b.view(); v.PID != old.PID || v.Release != old.Release || !routed(v) || v.Update != nil {
		t.Fatalf("failed deployment changed live version: %+v", v)
	}
	if v, _, err := b.get("/"); err != nil || v != "v1" {
		t.Fatalf("expected original traffic, got %q: %v", v, err)
	}
}

func TestPreflightDoesNotSelectIncompleteRelease(t *testing.T) {
	b := newBench(t)
	b.add(true, "")
	p, u := b.p, b.m.all()[0]
	p.Update.RequiredFiles = []string{"settings.toml"}
	_, err := b.m.Put(p, me)
	b.must(err)
	if _, err := u.ensureRelease(p); err == nil || !strings.Contains(err.Error(), "完整压缩包") {
		t.Fatalf("incomplete first import: %v", err)
	}
	if _, err := b.m.Preflight(p.ID, "missing"); err == nil {
		t.Fatal("accepted unknown release")
	}
	rid := b.upload(ver("v2", "aaaa", "ok"), "second")
	b.must(os.Mkdir(filepath.Join(filepath.Dir(u.exeIn(p, rid)), "settings.toml"), 0o755))
	if err := b.m.Deploy(p.ID, me, rid); err == nil || !strings.Contains(err.Error(), "settings.toml") {
		t.Fatalf("accepted directory as dependency: %v", err)
	}
	if v := b.view(); v.Release != "" || v.PID != 0 || v.Task != nil {
		t.Fatalf("selected invalid release: %+v", v)
	}
}

func TestPreflightResources(t *testing.T) {
	if err := checkSpace(100, 101); err == nil || !strings.Contains(err.Error(), "空间不足") {
		t.Fatalf("unexpected space result %v", err)
	}
	if err := checkSpace(100, 100); err != nil {
		t.Fatal(err)
	}
	budget := diskBudget{dir: t.TempDir()}
	if err := budget.reserve(^uint64(0)); err == nil {
		t.Fatal("disk budget did not query the staging filesystem")
	}
	s := &SystemView{CPU: 95, MemTotal: 1 << 30, MemUsed: 800 << 20}
	if r := resourceReport(s, 300<<20, 32<<20, nil); len(r.Warnings) != 3 || !strings.Contains(r.Summary, "224 MiB") {
		t.Fatalf("missing warnings: %+v", r)
	}
	if r := resourceReport(nil, 0, 0, errors.New("not supported")); len(r.Warnings) != 1 {
		t.Fatalf("missing unavailable info: %+v", r)
	}
}

func TestUploadSizedRejectsBeforeReceiving(t *testing.T) {
	b := newBench(t)
	b.add(true, "")
	source := bytes.NewBufferString("untouched")
	if _, err := b.m.UploadSized(b.p.ID, me, source, "release.tar.gz", "", maxUpload+1); err == nil ||
		!strings.Contains(err.Error(), "2 GB") || source.String() != "untouched" {
		t.Fatalf("unexpected upload: %v, remaining %q", err, source.String())
	}
	if _, err := b.m.UploadSized(b.p.ID, me, source, "release.tgz", "", -1); err == nil || source.Len() != 0 {
		t.Fatalf("unknown size was not handled by normal upload: %v", err)
	}
}
