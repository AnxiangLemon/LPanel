package manager

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/process"
)

// Use an unmanaged copy of the same executable. A path alone must never
// identify the instance the user agreed to stop.
func (b *bench) externalListener() *process.Proc {
	b.t.Helper()
	p, err := process.Start(process.Spec{
		Exe: b.p.Exe, Dir: b.p.Workdir,
		Env: []string{"LPANEL_APP=1", "PORT=" + strconv.Itoa(b.p.Port)},
	})
	b.must(err)
	b.t.Cleanup(func() {
		if !p.Exited() {
			p.Kill()
		}
		select {
		case <-p.Done():
		case <-time.After(5 * time.Second):
			b.t.Error("temporary listener did not exit")
		}
	})
	b.until("external listener", func(View) bool {
		id, err := process.InspectListener(b.p.Port)
		return err == nil && id.PID == p.PID
	})
	return p
}

func TestResolvePausedConflict(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	p := b.externalListener()
	b.must(b.m.Start(b.p.ID, me))
	v := b.until("retry", func(v View) bool { return v.Phase == Backoff })
	c := v.Conflict
	if c == nil || c.PID != p.PID || c.Port != b.p.Port || !filepath.IsAbs(c.Exe) || c.Token == "" || c.Blocked != "" {
		t.Fatalf("missing confirmation details: %+v", c)
	}
	v = b.until("paused", func(v View) bool { return v.Phase == Failed })
	if v.Conflict == nil || *v.Conflict != *c || p.Exited() {
		t.Fatal("automatic retries invalidated an unchanged confirmation or terminated the listener")
	}
	b.must(b.m.ResolvePort(b.p.ID, me, c.Token))
	v = b.until("new listener", func(v View) bool {
		return running(v) && p.Exited() && process.Owns(v.PID, b.p.Port)
	})
	if v.Conflict != nil || v.PortConflict || v.RetryAt != 0 || v.Failures != 0 {
		t.Fatal("conflict persisted after restart", v)
	}
}

func TestResolveStaleConflict(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	b.p.Mode = config.Manual
	_, err := b.m.Put(b.p, me)
	b.must(err)
	first := b.externalListener()
	b.must(b.m.Start(b.p.ID, me))
	c := b.until("conflict", func(v View) bool { return v.Conflict != nil }).Conflict
	b.must(first.Kill())
	<-first.Done()
	replacement := b.externalListener()
	reject := func(token string) {
		t.Helper()
		if token == "" || b.m.ResolvePort(b.p.ID, me, token) == nil || replacement.Exited() {
			t.Fatal("stale confirmation accepted")
		}
	}
	reject(c.Token)
	v := b.view()
	if v.Phase != Failed || v.RetryAt != 0 || v.Conflict == nil || v.Conflict.PID != replacement.PID ||
		v.Conflict.Token == c.Token || v.Conflict.Exe != c.Exe {
		t.Fatal("replacement listener was not shown for a fresh confirmation", v.Conflict)
	}
	b.p.Name = "renamed"
	_, err = b.m.Put(b.p, me)
	b.must(err)
	reject(v.Conflict.Token)
	c = b.view().Conflict
	if c == nil || c.Token == "" {
		t.Fatal("edited project lost its conflict")
	}
	// A second project may have registered the port while the dialog was open.
	watch, err := b.m.Put(config.Project{Name: "Observed", Mode: config.Watch, Port: b.p.Port}, me)
	b.must(err)
	defer b.m.Remove(watch, me)
	if x := b.view().Conflict; x == nil || x.Token != "" || !strings.Contains(x.Blocked, "Observed") {
		t.Fatal("offered to terminate a monitored listener", x)
	}
	reject(c.Token)
	id, err := process.InspectListener(b.p.Port)
	if err != nil || id.PID != replacement.PID {
		t.Fatal("monitored process was disturbed", err)
	}
}

func TestProtectOtherProjectsChild(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("v1", "a", "wrapper"))
	// The wrapper's project does not declare a port. Its child still belongs
	// to the project, even if the child's actual port appears to be unclaimed.
	parent := b.p
	parent.Name, parent.Port = "Wrapper", 0
	parent.Env = map[string]string{"LPANEL_APP": "1", "PORT": strconv.Itoa(b.p.Port)}
	_, err := b.m.Put(parent, me)
	b.must(err)
	b.must(b.m.Start(parent.ID, me))
	b.until("wrapper child", func(v View) bool {
		_, _, err := b.get("/")
		return running(v) && err == nil
	})
	target := b.p
	target.ID, target.Mode = "", config.Manual
	id, err := b.m.Put(target, me)
	b.must(err)
	b.must(b.m.Start(id, me))
	b.until("protected child", func(View) bool {
		return b.m.Snapshot().Projects[1].Phase == Failed
	})
	c := b.m.Snapshot().Projects[1].Conflict
	if c == nil || c.PID == b.view().PID || c.Token != "" || !strings.Contains(c.Blocked, parent.Name) {
		t.Fatalf("offered to terminate another project's child: %+v", c)
	}
	// Even a request that knows the internal token must pass the final check.
	u, err := b.m.find(id)
	b.must(err)
	u.mu.Lock()
	token := u.conflict.token
	u.mu.Unlock()
	if token == "" || b.m.ResolvePort(id, me, token) == nil {
		t.Fatal("did not recheck listener ownership")
	}
	_, _, err = b.get("/")
	b.must(err)
}
