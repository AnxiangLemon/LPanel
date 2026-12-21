package manager

import (
	"strings"
	"testing"
)

func TestRestartKeepsLiveReleaseOnMissingFile(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	b.must(b.m.Start(p.ID, me))
	old := b.until("serving", routed)
	p.Update.RequiredFiles = []string{"missing.json"}
	_, err := b.m.Put(p, me)
	b.must(err)
	if err := b.m.Restart(p.ID, me); err == nil || !strings.Contains(err.Error(), "missing.json") {
		t.Fatalf("required file must prevent restart: %v", err)
	}
	if v := b.view(); !routed(v) || v.PID != old.PID || v.Release != old.Release {
		t.Fatalf("failed check changed live process: %+v", v)
	}
	if got, _, err := b.get("/"); got != "v1" || err != nil {
		t.Fatalf("original version unavailable: %q, %v", got, err)
	}
}
