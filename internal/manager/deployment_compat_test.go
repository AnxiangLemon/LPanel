package manager

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"lpanel/internal/config"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

func TestStoppedRolloutRestoresSelection(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	p.Update.StartTimeout, p.Update.SyncExe = 3, true
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	old := b.until("first import", routed)
	b.must(b.m.Stop(p.ID, me))
	b.until("stopped", func(v View) bool { return v.Task == nil && v.Phase == Stopped })
	b.must(os.Remove(p.Exe))
	bad := b.upload(ver("bad", "aaaa", "never"), "unhealthy")
	b.must(b.m.Deploy(p.ID, me, bad))
	v := b.until("restored selection", func(v View) bool {
		return v.Task == nil && v.Update != nil && v.Update.Status == "failed"
	})
	if v.Release != old.Release || v.PID != 0 || v.Routed || v.Phase != Stopped || v.Saved != old.Saved {
		t.Fatalf("did not restore the stopped project: %+v", v)
	}
	b.reopen()
	b.must(b.m.Deploy(p.ID, me, old.Release))
	v = b.until("same version", func(v View) bool { return routed(v) && v.Task == nil })
	if _, err := os.Stat(p.Exe); !os.IsNotExist(err) || v.ExeSync == nil || v.ExeSync.Status != "pending" {
		t.Fatalf("reselecting the same version must not sync the executable: %+v, %v", v.ExeSync, err)
	}
}

func TestDirectIgnoresOldRollingSelection(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("original", "aaaa", "ok"))
	stale := b.upload(ver("stale", "aaaa", "ok"), "stale")
	// Old panels left their last rolling release in state even after opting out.
	u := b.m.all()[0]
	b.m.Close()
	b.must(store.WriteJSON(u.statePath(), state{Desired: wantStopped, Release: stale}))
	b.open()
	b.must(b.m.Start(b.p.ID, me))
	v := b.servingDirect("original")
	if v.Release != "" || v.Exe != b.p.Exe {
		t.Fatalf("resurrected a stale rolling selection: %+v", v)
	}
	next := b.upload(ver("new", "aaaa", "ok"), "new")
	b.deployDirect(next, "done")
	b.must(os.Remove(b.p.Exe))
	p := b.p
	p.Name = "New name"
	_, err := b.m.Put(p, me)
	b.must(err)
	p.Exe = filepath.Join(b.dir, "missing", filepath.Base(p.Exe))
	p.Update = config.Update{Enabled: true, Slots: freePorts(t, 2)}
	if _, err := b.m.Put(p, me); err == nil {
		t.Fatal("a different direct executable path needs a new source file")
	}
}

func TestDistributionBinDirectory(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "package", "bin")
	b := func(name string) {
		t.Helper()
		bp := filepath.Join(bin, name)
		if err := os.MkdirAll(filepath.Dir(bp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bp, []byte("file"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b("app")
	b("../README.md")
	if dir, err := locate(root, "app"); err != nil || dir != bin {
		t.Fatalf("unexpected application directory %q: %v", dir, err)
	}
	if _, err := locate(root, "different"); err == nil {
		t.Fatal("guessed a program under bin")
	}
	b(platformFilename("worker"))
	if dir, err := locate(root, "worker"); err != nil || dir != bin {
		t.Fatalf("did not recognize platform-suffixed program: %q %v", dir, err)
	}
	if _, err := os.Stat(filepath.Join(bin, "worker")); err != nil {
		t.Fatal(err)
	}
	b("../app")
	if dir, err := locate(root, "app"); err != nil || dir != filepath.Dir(bin) {
		t.Fatalf("ignored top-level program: %q %v", dir, err)
	}
}

func TestRecoveryDuringManualShutdown(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("original", "aaaa", "stubborn"))
	p := b.p
	p.Mode = config.Manual
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	first := b.servingDirect("original")
	u := b.m.all()[0]
	u.mu.Lock()
	old := u.proc
	u.mu.Unlock()
	next := b.upload(ver("next", "aaaa", "ok"), "next")
	b.must(b.m.Deploy(p.ID, me, next))
	b.until("shutdown in progress", func(v View) bool { return v.Phase == Stopping && v.PID == first.PID })
	b.reopen()
	if v := b.view(); v.Task == nil || v.PID != first.PID || v.Update == nil || v.Update.Status != "running" {
		t.Fatalf("forgot the shutdown in progress: %+v", v)
	}
	// Finish the fixture's delayed exit after the replacement panel attached.
	b.must(old.Kill())
	back := b.servingDirect("original")
	if back.PID == first.PID || back.Release != "" || back.Update == nil || back.Update.Status != "failed" {
		t.Fatalf("did not restore the manual launch: %+v", back)
	}
}

func TestRecoveryWaitsForLauncherChild(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("original", "aaaa", "ok"))
	b.must(b.m.Start(b.p.ID, me))
	b.servingDirect("original")
	rid := b.upload(ver("rejected", "aaaa", "launcher"), "launcher")
	b.must(b.m.Deploy(b.p.ID, me, rid))
	b.until("rejected child still booting", func(v View) bool {
		_, err := os.Stat(filepath.Join(b.p.Workdir, "child-ready"))
		return err == nil && v.WaitingChild && v.Update != nil && v.Update.Status == "running"
	})
	raw, err := os.ReadFile(filepath.Join(b.p.Workdir, "listener.pid"))
	b.must(err)
	pid, err := strconv.Atoi(string(raw))
	b.must(err)
	child, err := process.Observe(pid)
	b.must(err)
	testChild, err := process.Attach(child.Identity)
	b.must(err)
	t.Cleanup(func() { testChild.Kill() })
	b.reopen()
	v := b.until("resumed child wait", func(v View) bool {
		return v.Update != nil && strings.Contains(v.Update.Message, strconv.Itoa(pid))
	})
	if v.PID != 0 || v.Task == nil {
		t.Fatalf("started while a child was still running: %+v", v)
	}
	b.must(testChild.Kill())
	back := b.servingDirect("original")
	if back.Release != "" || back.Update == nil || back.Update.Status != "failed" {
		t.Fatalf("did not restore original after child exited: %+v", back)
	}
}
