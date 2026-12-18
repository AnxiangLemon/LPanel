package manager

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPruneWhileStartingRelease(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	u := b.m.all()[0]
	candidate := b.upload(ver("v2", "aaaa", "ok"), "v2")
	current, err := u.ensureRelease(b.p)
	b.must(err)

	// A second deployment can begin before cleanup from the first one runs.
	// Between deploy and spawn the candidate only exists in the update task.
	u.mu.Lock()
	u.cfg.Update.Keep = 1
	u.update = &UpdateView{Release: candidate, Status: "running", Step: stepStart}
	u.mu.Unlock()
	u.prune()
	if _, err := os.Stat(u.exeIn(b.p, candidate)); err != nil {
		t.Fatalf("cleanup removed a starting version: %v", err)
	}
	if err := b.m.DeleteRelease(b.p.ID, me, candidate); err == nil {
		t.Fatal("manual removal accepted a starting version")
	}

	u.mu.Lock()
	u.update = nil
	u.mu.Unlock()
	u.prune()
	list, err := b.m.Releases(b.p.ID)
	b.must(err)
	if len(list) != 1 || list[0].ID != current.ID {
		t.Fatalf("expected only the current version after cleanup, got %+v", list)
	}
}

func TestReleasePlatform(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	id, u := b.p.ID, b.m.all()[0]
	want := runtime.GOOS + "/" + runtime.GOARCH
	first, err := u.ensureRelease(b.p)
	b.must(err)
	initial := b.view().ReleasesRev
	raw, err := os.ReadFile(b.p.Exe)
	b.must(err)
	same, err := b.m.Upload(id, me, bytes.NewReader(raw), "renamed.bin", "copy")
	b.must(err)
	if first.Platform != want || !same.Reused || same.ID != first.ID || same.Platform != want {
		t.Fatalf("imported %+v, reused %+v, want %s", first, same, want)
	}
	if initial == 0 || b.view().ReleasesRev != initial {
		t.Fatal("an identical upload should not change the release list")
	}

	// The executable inside one top-level folder determines the ZIP's platform.
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	f, err := z.CreateHeader(&zip.FileHeader{Name: "site/" + filepath.Base(b.p.Exe), Method: zip.Store})
	b.must(err)
	_, err = f.Write(raw)
	b.must(err)
	b.must(z.Close())
	upload := func() (Release, error) {
		return b.m.Upload(id, me, bytes.NewReader(data.Bytes()), "site.zip", "zip")
	}
	r, err := upload()
	b.must(err)
	uploaded := b.view().ReleasesRev
	if uploaded == initial {
		t.Fatal("other viewers would miss the new release")
	}
	if r.Platform != want || r.Reused {
		t.Fatalf("unexpected ZIP release: %+v", r)
	}
	// The metadata still looks compatible. Neither deduplication nor selecting
	// a release while stopped should trust it over the actual file.
	b.must(os.WriteFile(u.exeIn(b.p, r.ID), []byte("broken"), 0o755))
	if copy, err := upload(); err == nil && copy.Reused {
		t.Fatal("reused a broken program")
	}
	before, err := os.ReadFile(u.statePath())
	b.must(err)
	if err := b.m.Deploy(id, me, r.ID); err == nil {
		t.Fatal("accepted a broken release while stopped")
	}
	after, err := os.ReadFile(u.statePath())
	b.must(err)
	saved, err := u.release(r.ID)
	b.must(err)
	if !bytes.Equal(before, after) || b.view().Release != first.ID || !saved.Deployed.IsZero() {
		t.Fatal("failed check changed selected release or deployment history")
	}
	b.must(b.m.DeleteRelease(id, me, r.ID))
	if b.view().ReleasesRev == uploaded {
		t.Fatal("other viewers would miss the deletion")
	}
}

func TestReleaseTimeoutsWithoutRestart(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p, u := b.p, b.m.all()[0]
	b.must(b.m.Start(p.ID, me))
	initial := b.until("traffic", routed)
	p.Update.StartTimeout, p.Update.DrainTimeout = 15, 120
	_, err := b.m.Put(p, me)
	b.must(err)
	if v := b.view(); v.Pending || v.PID != initial.PID || v.DrainTimeout != 120 {
		t.Fatalf("timeout-only edit should apply without restarting: %+v", v)
	}

	// Releases saved by an older panel have no platform field.
	next := b.upload(ver("v2", "aaaa", "ok"), "legacy")
	r, err := u.release(next)
	b.must(err)
	r.Platform = ""
	b.must(u.saveRelease(r))
	b.must(b.m.Deploy(p.ID, me, next))
	b.until("legacy release", func(v View) bool { return v.Release == next && v.Update.Status == "done" && v.Task == nil })
	// The first import remains a rollback even after it is no longer "previous".
	third := b.upload(ver("v3", "aaaa", "ok"), "v3")
	b.must(b.m.Deploy(p.ID, me, third))
	b.until("third release", func(v View) bool { return v.Release == third && v.Update.Status == "done" && v.Task == nil })
	first, err := u.release(initial.Release)
	b.must(err)
	if first.Deployed.IsZero() {
		t.Fatal("first import looks like an unused upload after two upgrades")
	}
	p.Args = append(p.Args, "--new-option")
	_, err = b.m.Put(p, me)
	b.must(err)
	if !b.view().Pending {
		t.Fatal("startup argument changes still require restart")
	}
}
