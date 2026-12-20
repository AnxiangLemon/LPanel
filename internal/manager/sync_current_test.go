package manager

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSyncCurrentExe(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	b.must(b.m.Start(p.ID, me))
	v1 := b.until("v1", routed)
	v2 := b.upload(ver("v2", "aaaa", "ok"), "v2")
	b.must(b.m.Deploy(p.ID, me, v2))
	live := b.until("v2", func(v View) bool {
		return routed(v) && v.Release == v2 && v.Update.Status == "done"
	})
	syncCurrent := func() error {
		return b.m.SyncCurrentExe(p.ID, me, v2, p.Exe, live.PID, live.Started)
	}
	if live.ExeSync != nil || syncCurrent() == nil {
		t.Fatal("sync was available before opt-in")
	}
	cfgPath := filepath.Join(p.Workdir, "config.json")
	b.must(os.WriteFile(cfgPath, []byte("local"), 0o600))
	p.Update.SyncExe = true
	_, err := b.m.Put(p, me)
	b.must(err)
	v3 := b.upload(ver("v3", "aaaa", "ok"), "v3")
	if s := b.view().ExeSync; s == nil || !s.CanSync || s.Status != "pending" {
		t.Fatalf("expected manual sync to be available: %+v", s)
	}
	for _, c := range []struct {
		release, target string
		pid             int
		started         int64
	}{
		{v1.Release, p.Exe, live.PID, live.Started},
		{v3, p.Exe, live.PID, live.Started},
		{v2, cfgPath, live.PID, live.Started},
		{v2, "", 0, 0},
		{v2, p.Exe, live.PID + 1, live.Started},
		{v2, p.Exe, live.PID, live.Started + 1},
	} {
		if err := b.m.SyncCurrentExe(p.ID, me, c.release, c.target, c.pid, c.started); err == nil {
			t.Fatalf("accepted confirmation for another release, path or process: %+v", c)
		}
	}
	if !same(v1.Exe, p.Exe) {
		t.Fatal("saving settings, uploading or a stale confirmation overwrote v1")
	}
	check := func() {
		t.Helper()
		v := b.until("synced", func(v View) bool {
			return v.ExeSync != nil && v.ExeSync.Status == "synced" && v.ExeSync.CanSync
		})
		if !routed(v) || v.PID != live.PID || v.Started != live.Started || v.Release != v2 || !same(live.Exe, p.Exe) {
			t.Fatalf("expected only the standalone copy to change: %+v", v)
		}
		if got, _, err := b.get("/"); err != nil || got != "v2" {
			t.Fatalf("unexpected live response: %s, %v", got, err)
		}
		if got, err := os.ReadFile(cfgPath); err != nil || string(got) != "local" {
			t.Fatalf("manual sync changed config: %s, %v", got, err)
		}
	}
	b.must(syncCurrent())
	check()

	// A previous success does not prevent a new request or recovery from a failed copy.
	b.must(os.Remove(p.Exe))
	b.must(os.Mkdir(p.Exe, 0o755))
	b.must(syncCurrent())
	failed := b.until("copy failure", func(v View) bool { return v.ExeSync != nil && v.ExeSync.Status == "failed" })
	b.must(os.Remove(p.Exe))
	if !failed.ExeSync.Manual || !failed.ExeSync.CanSync || b.m.RetryExeSync(p.ID, me, v2) == nil {
		t.Fatal("a manual retry must require fresh confirmation of the running version")
	}
	b.must(syncCurrent())
	check()

	b.must(b.m.Deploy(p.ID, me, v3))
	b.until("checking v3", func(v View) bool { return v.Update.Step == stepReady })
	allowed := b.view().ExeSync.CanSync
	err = syncCurrent()
	b.must(b.m.Cancel(p.ID))
	b.until("cancelled", func(v View) bool { return routed(v) && v.Update.Status == "failed" })
	if allowed || err == nil {
		t.Fatal("manual sync was available during a switch")
	}
}

func TestSyncCurrentExeRequiresTraffic(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "never"))
	p := b.p
	p.Update.SyncExe = true
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	unready := b.until("unrouted process", running)
	reject := func(v View) {
		t.Helper()
		if v.Routed || v.ExeSync == nil || v.ExeSync.CanSync ||
			b.m.SyncCurrentExe(p.ID, me, v.Release, p.Exe, unready.PID, unready.Started) == nil {
			t.Fatalf("manual sync available without traffic: %+v", v)
		}
	}
	reject(unready)
	b.must(b.m.Stop(p.ID, me))
	reject(b.until("stopped", func(v View) bool { return v.Phase == Stopped && v.Task == nil }))
}
