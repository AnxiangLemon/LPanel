package manager

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"lpanel/internal/config"
)

func TestRolloutWithoutOriginalProgram(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	b.must(b.m.Start(p.ID, me))
	first := b.until("first import", routed)
	b.must(os.Remove(p.Exe))
	p.Name = "Renamed"
	_, err := b.m.Put(p, me)
	b.must(err)

	switchTo := func(id, version string) {
		t.Helper()
		b.must(b.m.Deploy(p.ID, me, id))
		b.until(version, func(v View) bool {
			return routed(v) && v.Release == id && v.Update != nil && v.Update.Status == "done"
		})
		if got, _, err := b.get("/"); err != nil || got != version {
			t.Fatalf("expected %s through the gate, got %s: %v", version, got, err)
		}
	}
	next := b.upload(ver("v2", "aaaa", "ok"), "second")
	switchTo(next, "v2")
	b.reopen()
	saved, err := b.m.Project(p.ID)
	b.must(err)
	if saved.Name != p.Name || saved.Workdir != p.Workdir || saved.Exe != p.Exe {
		t.Fatalf("unexpected saved settings: %+v", saved)
	}
	pid := b.until("adopt v2", routed).PID
	b.must(b.m.Restart(p.ID, me))
	b.until("restart v2", func(v View) bool { return routed(v) && v.Release == next && v.PID != pid })
	if got, _, err := b.get("/"); err != nil || got != "v2" {
		t.Fatalf("restart lost the selected version: %s, %v", got, err)
	}
	switchTo(first.Release, "v1")
	// A stopped rollback counts for retention too, even with copying disabled.
	u := b.m.all()[0]
	old, err := u.release(next)
	b.must(err)
	b.must(b.m.Stop(p.ID, me))
	b.until("stopped", func(v View) bool { return v.Phase == Stopped && v.Task == nil })
	b.must(b.m.Deploy(p.ID, me, next))
	b.until("selected v2", func(v View) bool { return routed(v) && v.Release == next })
	recent, err := u.release(next)
	b.must(err)
	if !recent.Deployed.After(old.Deployed) {
		t.Fatal("explicit deployment while stopped did not refresh retention")
	}
	if _, err := os.Stat(p.Exe); !os.IsNotExist(err) {
		t.Fatalf("unexpected write to original path: %v", err)
	}
}

func TestRolloutProgramValidation(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p, u := b.p, b.m.all()[0]
	reject := func(p config.Project, want string) {
		t.Helper()
		if _, err := b.m.Put(p, me); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %q, got %v", want, err)
		}
	}
	// An unselected upload cannot stand in for the first import.
	b.upload(ver("v2", "aaaa", "ok"), "staged")
	backup := p.Exe + ".bak"
	b.must(os.Rename(p.Exe, backup))
	reject(p, "找不到可执行文件")
	b.must(os.Rename(backup, p.Exe))
	r, err := u.ensureRelease(p)
	b.must(err)
	b.must(os.Rename(p.Exe, backup))
	_, err = b.m.Put(p, me)
	b.must(err)

	changed := p
	changed.Update.Enabled = false
	reject(changed, "找不到可执行文件")
	changed = p
	changed.Exe = filepath.Join(p.Workdir, "other.exe")
	reject(changed, "找不到可执行文件")
	changed = p
	changed.Workdir = filepath.Join(p.Workdir, "missing")
	reject(changed, "工作目录不存在")

	// An orphaned copy or a missing executable is not a usable release.
	meta := filepath.Join(u.releaseRoot(), r.ID+".json")
	b.must(os.Rename(meta, meta+".bak"))
	reject(p, "找不到可执行文件")
	b.must(os.Rename(meta+".bak", meta))
	b.must(os.Remove(u.exeIn(p, r.ID)))
	reject(p, "找不到可执行文件")
	b.must(os.Rename(backup, p.Exe))
	_, err = b.m.Put(p, me)
	b.must(err)
}

func TestRolloutSyncTargetValidation(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p, u := b.p, b.m.all()[0]
	r, err := u.ensureRelease(p)
	b.must(err)
	b.must(os.Remove(p.Exe))
	p.Update.SyncExe = true
	_, err = b.m.Put(p, me)
	b.must(err)
	p.Exe = u.exeIn(p, r.ID)
	if _, err := b.m.Put(p, me); err == nil {
		t.Fatal("allowed syncing over a managed release")
	}
}

func TestRolloutSyncClash(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "app.exe")
	a := config.Project{Name: "A", Exe: exe, Update: config.Update{Enabled: true}}
	b := config.Project{Name: "B", Exe: exe}
	if err := clash(a, b); err != nil {
		t.Fatalf("read-only sharing should still work: %v", err)
	}
	a.Update.SyncExe = true
	reject := func(path string) {
		t.Helper()
		b.Exe = path
		if clash(a, b) == nil || clash(b, a) == nil {
			t.Fatalf("allowed syncing to shared executable %s", path)
		}
	}
	reject(exe)
	if runtime.GOOS == "windows" {
		reject(strings.ToUpper(exe))
	}
	b.Exe = filepath.Join(t.TempDir(), "app.exe")
	if err := clash(a, b); err != nil {
		t.Fatalf("same filename in independent directories: %v", err)
	}
	if err := os.WriteFile(exe, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "other.exe")
	if err := os.Link(exe, link); err == nil {
		reject(link)
	}
}
