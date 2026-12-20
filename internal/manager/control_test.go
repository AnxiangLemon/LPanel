package manager

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/store"
)

func (b *bench) occupy() net.Listener {
	b.t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(b.p.Port))
	b.must(err)
	b.t.Cleanup(func() { l.Close() })
	return l
}

func TestPersistentPortConflict(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	b.p.AutoStart = true
	_, err := b.m.Put(b.p, me)
	b.must(err)
	l := b.occupy()
	id := b.p.ID
	b.must(b.m.Start(id, me))
	v := b.until("pause on persistent conflict", func(v View) bool { return v.Phase == Failed })
	if v.PID != 0 || !v.PortConflict || v.Failures != 3 || v.RetryAt != 0 || !strings.Contains(v.Reason, strconv.Itoa(os.Getpid())) {
		t.Fatalf("conflict not explained or retries not bounded: %+v", v)
	}
	if err := b.m.Kill(id, me, false); err == nil {
		t.Fatal("an external listener must never be a kill target")
	}
	b.reopen()
	if v = b.view(); v.Phase != Stopped || v.Task != nil || v.RetryAt != 0 {
		t.Fatalf("conflict restarted after panel reopen: %+v", v)
	}
	b.must(l.Close())
	b.must(b.m.Start(id, me))
	v = b.until("manual retry", running)
	if v.Failures != 0 || v.PortConflict || v.Reason != "" || b.m.ClearFailure(id, me) == nil {
		t.Fatal("a stale confirmation can stop a new run or the failure was not reset")
	}
}

func TestEditAndRemoveInRetry(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	l := b.occupy()
	id := b.p.ID
	b.must(b.m.Start(id, me))
	b.until("scheduled retry", func(v View) bool { return v.RetryAt > 0 })
	u := b.m.all()[0]
	p := b.p
	p.Mode = config.Manual
	if err := u.configure(p, func() error { return errors.New("save failed") }); err == nil {
		t.Fatal("accepted a failed edit")
	}
	if v := b.view(); v.Mode != config.Guard || v.RetryAt == 0 {
		t.Fatal("failed edit lost the scheduled retry")
	}
	// The retry can change from a countdown to waiting for a dependency
	// while an editor or a confirmation dialog is already open.
	p = b.p
	p.WaitFor = []string{"127.0.0.1:" + strconv.Itoa(freePorts(t, 1)[0])}
	_, err := b.m.Put(p, me)
	b.must(err)
	waiting := func(v View) bool { return v.Phase == Waiting && v.Task != nil && v.Task.Retry }
	b.until("retry waiting on dependency", waiting)
	p.Name = "edited"
	_, err = b.m.Put(p, me)
	b.must(err)
	if v := b.until("retry after edit", waiting); v.Name != p.Name {
		t.Fatal(v.Name)
	}
	b.must(b.m.Remove(id, me))
	b.reopen()
	if len(b.m.Snapshot().Projects) != 0 {
		t.Fatal("removed project returned")
	}
	if _, err := os.Stat(u.statePath()); !os.IsNotExist(err) {
		t.Fatal("state file survived removal", err)
	}
	if conn, err := net.DialTimeout("tcp", l.Addr().String(), time.Second); err != nil {
		t.Fatal("removal disturbed the external listener", err)
	} else {
		conn.Close()
	}
}

func TestRetryModeAndStaleTimer(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	u := b.m.all()[0]
	u.mu.Lock()
	u.st.Desired = wantRunning
	u.failures = failLimit - 1
	u.retry("crash")
	stale := u.retryAt
	u.schedule(time.Minute)
	u.mu.Unlock()
	u.autoStart("stale", stale)
	if v := b.view(); v.Phase != Failed || v.RetryAt == 0 || v.Task != nil {
		t.Fatal("superseded timer started a program", v)
	}
	p := b.p
	p.Mode, p.AutoStart = config.Manual, true
	_, err := b.m.Put(p, me)
	b.must(err)
	if v := b.view(); v.RetryAt != 0 || v.Phase != Stopped || v.Failures != 0 {
		t.Fatal("manual mode kept the guard retry", v)
	}
	var st state
	b.must(store.ReadJSON(u.statePath(), &st))
	if st.Desired != wantStopped {
		t.Fatal("cancelled retry would resume after panel restart")
	}
}

func TestFailedStopAndConfirmedKill(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	b.p.Stop = config.Stop{Method: "file", File: filepath.Join(b.dir, "missing", "stop"), Timeout: 1}
	_, err := b.m.Put(b.p, me)
	b.must(err)
	id := b.p.ID
	b.must(b.m.Start(id, me))
	b.until("server", func(v View) bool { _, _, err := b.get("/"); return running(v) && err == nil })
	b.must(b.m.Stop(id, me))
	v := b.until("failed stop", func(v View) bool { return v.Overdue && v.Task == nil })
	if !running(v) || !strings.Contains(v.Reason, "写入停止文件") {
		t.Fatal(v)
	}
	b.reopen()
	v = b.view()
	if !v.Overdue || v.PID == 0 {
		t.Fatal("lost control after failed stop", v)
	}
	for _, wrong := range []KillTarget{{v.PID + 1, v.Started}, {v.PID, v.Started + 1}} {
		if b.m.KillIf(id, me, false, &wrong) == nil || !running(b.view()) {
			t.Fatal("killed a different instance")
		}
	}
	b.must(b.m.KillIf(id, me, false, &KillTarget{v.PID, v.Started}))
	if v := b.view(); v.Phase != Stopped || v.RetryAt != 0 || v.Overdue {
		t.Fatal("kill did not leave a clean stop", v)
	}
	b.occupy()
}

func TestLauncherChild(t *testing.T) {
	for _, mode := range []string{"launcher", "manual", "wrapper", "restart"} {
		t.Run(mode, func(t *testing.T) {
			b := newBench(t)
			app := mode
			if mode == "manual" {
				app = "launcher"
			}
			b.add(false, ver("v1", "a", app))
			if mode == "manual" {
				b.p.Mode = config.Manual
				b.p.Stop = config.Stop{Method: "file", File: filepath.Join(b.dir, "stop-{{pid}}")}
				_, err := b.m.Put(b.p, me)
				b.must(err)
			}
			id := b.p.ID
			b.must(b.m.Start(id, me))
			var listener int
			b.until("launcher started child", func(v View) bool {
				raw, _ := os.ReadFile(filepath.Join(b.p.Workdir, "listener.pid"))
				listener, _ = strconv.Atoi(string(raw))
				return listener != 0
			})
			if mode == "wrapper" {
				b.until("listening", func(v View) bool { _, _, err := b.get("/"); return running(v) && err == nil })
				b.must(b.m.Stop(id, me))
			} else {
				if mode == "restart" {
					// Restart while the parent is alive, but the child has
					// not bound the port yet. Do not start a second copy.
					b.until("child ready", func(v View) bool {
						_, err := os.Stat(filepath.Join(b.p.Workdir, "child-ready"))
						return running(v) && err == nil
					})
					b.must(b.m.Restart(id, me))
				}
				b.until("waiting for listener", func(v View) bool { return v.WaitingChild })
				for _, op := range []func(string, store.Actor) error{b.m.Start, b.m.Restart, b.m.Remove} {
					if err := op(id, me); !errors.Is(err, errChildPending) {
						t.Fatalf("did not protect pending child: %v", err)
					}
				}
				if mode == "launcher" {
					time.Sleep(1500 * time.Millisecond) // longer than the first automatic retry
				}
				b.must(os.WriteFile(filepath.Join(b.p.Workdir, "listen-now"), nil, 0o600))
			}
			v := b.until("adopted child", func(v View) bool { return running(v) && v.PID == listener })
			if v.Overdue != (mode == "wrapper") || v.RetryAt != 0 || v.Failures != 0 {
				t.Fatalf("wrong child state: %+v", v)
			}
			if mode == "manual" {
				var st state
				b.must(store.ReadJSON(b.m.all()[0].statePath(), &st))
				if st.Cur == nil || st.Cur.StopFile != filepath.Join(b.dir, "stop-"+strconv.Itoa(listener)) {
					t.Fatal("stop file does not identify the listener")
				}
			}
			b.reopen()
			if v = b.view(); v.PID != listener || v.Overdue != (mode == "wrapper") {
				t.Fatal("did not retain the child", v)
			}
			b.must(b.m.Kill(id, me, false))
			b.occupy()
		})
	}
}

func TestKillBlocksTraffic(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "a", "ok"))
	b.must(b.m.Start(b.p.ID, me))
	b.until("routed", routed)
	// The gate is still serving the old address. A pending, occupied entry
	// port must not be bound in order to stop the current instance.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	b.must(err)
	defer l.Close()
	next := b.p
	next.Port = l.Addr().(*net.TCPAddr).Port
	_, err = b.m.Put(next, me)
	b.must(err)
	b.reopen()
	b.must(b.m.Kill(b.p.ID, me, false))
	resp, err := http.Get("http://" + b.p.Listen() + "/")
	b.must(err)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatal("gate kept forwarding after force stop", resp.Status)
	}
}

func TestEscalateGracefulStop(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("v1", "a", "stubborn"))
	id := b.p.ID
	b.must(b.m.Start(id, me))
	b.until("listening", func(v View) bool { _, _, err := b.get("/"); return running(v) && err == nil })
	b.must(b.m.Stop(id, me))
	v := b.until("waiting for exit", func(v View) bool { return v.Phase == Stopping && v.Task != nil && v.Task.CanKill })
	b.must(b.m.KillIf(id, me, false, &KillTarget{v.PID, v.Started}))
	if v := b.view(); v.Phase != Stopped || v.Task != nil || v.Overdue || v.PID != 0 {
		t.Fatalf("escalation did not complete the stop: %+v", v)
	}
	b.occupy()
}
