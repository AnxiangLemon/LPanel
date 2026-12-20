package manager

import "testing"

func TestForgetAcrossChecksAndDeployment(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	id := b.p.ID
	b.p.Health.Interval = 1
	_, err := b.m.Put(b.p, me)
	b.must(err)
	b.must(b.m.Start(id, me))
	first := b.until("first data mark", func(v View) bool { return routed(v) && v.Saved == "aaaa" })
	b.must(b.m.Forget(id, me))

	check := func() {
		t.Helper()
		v := b.until("next successful check", func(v View) bool { return v.Health.LastOK > first.Health.LastOK })
		if v.PID != first.PID || !routed(v) || v.Saved != "" || !v.MarkCleared {
			t.Fatalf("after clearing, pid=%d routed=%v saved=%q cleared=%v", v.PID, v.Routed, v.Saved, v.MarkCleared)
		}
	}
	check()
	b.reopen()
	check()

	// The fixture refuses to start if -deploy-db still names the old database.
	next := b.upload(ver("v2", "bbbb", "ok"), "v2")
	b.must(b.m.Deploy(id, me, next))
	v := b.until("switch to new database", func(v View) bool { return v.Update.Status != "running" && v.Task == nil })
	if !routed(v) || v.Release != next || v.Saved != "bbbb" || v.MarkCleared {
		t.Fatalf("switch: saved=%q cleared=%v update=%+v", v.Saved, v.MarkCleared, v.Update)
	}

	// The new mark must protect subsequent deployments again.
	b.must(b.m.Deploy(id, me, first.Release))
	v = b.until("reject old database", func(v View) bool { return v.Task == nil })
	if !routed(v) || v.Update.Status != "failed" || v.Release != next || v.Saved != "bbbb" {
		t.Fatalf("rollback: saved=%q update=%+v", v.Saved, v.Update)
	}
}

func TestForgetAndRestart(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	id := b.p.ID
	b.must(b.m.Start(id, me))
	first := b.until("first data mark", func(v View) bool { return routed(v) && v.Saved == "aaaa" })

	b.must(b.m.Deploy(id, me, b.upload(ver("v2", "aaaa", "never"), "v2")))
	if err := b.m.Forget(id, me); err == nil || b.view().Saved != "aaaa" {
		t.Error("clearing the data mark during deployment must be refused")
	}
	b.must(b.m.Cancel(id))
	b.until("cancelled deployment", func(v View) bool { return v.Task == nil })

	b.must(b.m.Forget(id, me))
	if b.view().Saved != "" {
		t.Fatal("data mark was not cleared")
	}
	b.must(b.m.Restart(id, me))
	v := b.until("project restart", func(v View) bool { return routed(v) && v.PID != first.PID })
	if v.Saved != "aaaa" || v.MarkCleared {
		t.Fatalf("new run: saved=%q cleared=%v", v.Saved, v.MarkCleared)
	}
}
