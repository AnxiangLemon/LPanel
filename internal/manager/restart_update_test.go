package manager

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"lpanel/internal/config"
)

func (b *bench) deployDirect(rid, status string) View {
	b.t.Helper()
	b.must(b.m.Deploy(b.p.ID, me, rid))
	v := b.until("restart deployment", func(v View) bool {
		return v.Task == nil && v.Update != nil && v.Update.Release == rid && v.Update.Status != "running"
	})
	if v.Update.Status != status || v.Updates || v.Routed || len(v.Slots) > 0 || v.Pending {
		b.t.Fatalf("expected %s without a gate: %+v update=%+v", status, v, v.Update)
	}
	return v
}

func (b *bench) servingDirect(version string) View {
	b.t.Helper()
	return b.until(version+" on the original port", func(v View) bool {
		if !running(v) || v.Port != b.p.Port || v.Routed {
			return false
		}
		got, _, err := b.get("/")
		return err == nil && got == version
	})
}

func TestRestartUpdateExistingProject(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("v1", "aaaa", "ok"))
	p := b.p
	original, err := os.ReadFile(p.Exe)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	first := b.servingDirect("v1")
	b.reopen() // An already running project needs no edits or preliminary restart.
	next := b.upload(ver("v2", "aaaa", "ok"), "v2")
	_, err = b.m.Preflight(p.ID, next)
	b.must(err)
	exe := b.m.all()[0].exeIn(p, next)
	b.must(os.Rename(exe, exe+".tmp"))
	if err := b.m.Deploy(p.ID, me, next); err == nil {
		t.Fatal("accepted a candidate removed after preflight")
	}
	b.must(os.Rename(exe+".tmp", exe))
	if v := b.view(); !running(v) || v.PID != first.PID || v.Exe != p.Exe || v.Release != "" {
		t.Fatalf("failed preflight changed the original process: %+v", v)
	}
	v := b.deployDirect(next, "done")
	if !running(v) || v.PID == first.PID || v.Release != next || v.Label != "v2" || v.Exe != exe {
		t.Fatalf("did not switch to the selected release: %+v", v)
	}
	b.reopen()
	if adopted := b.servingDirect("v2"); adopted.PID != v.PID || adopted.Release != next {
		t.Fatalf("did not adopt the running release: %+v", adopted)
	}
	b.must(b.m.Restart(p.ID, me))
	restarted := b.servingDirect("v2")
	if restarted.PID == v.PID || restarted.Release != next || restarted.Exe != exe {
		t.Fatalf("restart lost the selected release: %+v", restarted)
	}
	bad := b.upload(ver("v3", "aaaa", "crash"), "v3")
	back := b.deployDirect(bad, "failed")
	if !running(back) || back.PID == restarted.PID || back.Release != next || back.Exe != exe {
		t.Fatalf("did not restart the last good release: %+v", back)
	}
	b.servingDirect("v2")
	releases, err := b.m.Releases(p.ID)
	b.must(err)
	states := map[string]Release{}
	var previous Release
	for _, r := range releases {
		states[r.ID] = r
		if r.State == "previous" {
			previous = r
		}
	}
	if states[next].State != "current" || states[next].Deployed.IsZero() || states[bad].ID == "" ||
		!states[bad].Deployed.IsZero() || states[bad].State != "" || previous.Label != "首次导入" {
		t.Fatalf("incorrect deployment history: %+v", releases)
	}
	b.deployDirect(previous.ID, "done")
	if v := b.servingDirect("v1"); v.Release != previous.ID || v.Exe == p.Exe {
		t.Fatalf("could not roll back to the imported original: %+v", v)
	}
	current, err := b.m.Project(p.ID)
	b.must(err)
	data, err := os.ReadFile(p.Exe)
	b.must(err)
	if !reflect.DeepEqual(current, p) || !bytes.Equal(data, original) {
		t.Fatal("restart deployment modified the original configuration or executable")
	}
}

func TestRestartUpdateInterrupted(t *testing.T) {
	for _, mode := range []string{"never", "stubborn"} {
		t.Run(mode, func(t *testing.T) {
			b := newBench(t)
			b.add(false, ver("v1", "aaaa", "ok"))
			p := b.p
			// Race-instrumented fixture processes can spend a second exiting.
			p.Stop.Timeout, p.Update.StartTimeout = 3, 4
			p.Health = config.Health{Type: "http", Path: "/_in/ready", Body: `^{{pid}} (\w+)$`}
			_, err := b.m.Put(p, me)
			b.must(err)
			good := b.upload(ver("v2", "aaaa", "ok"), "v2")
			live := b.deployDirect(good, "done")
			bad := b.upload(ver("bad", "bbbb", mode), "bad")
			b.must(b.m.Deploy(p.ID, me, bad))
			waiting := func(v View) bool {
				return v.Phase == Stopping && v.Overdue && v.Task != nil && v.Task.CanKill
			}
			candidate := b.until("unconfirmed candidate", func(v View) bool {
				if v.PID == 0 || v.PID == live.PID || v.Update == nil || v.Update.Status != "running" {
					return false
				}
				if mode == "stubborn" {
					return waiting(v)
				}
				_, _, err := b.get("/")
				return err != nil && strings.Contains(err.Error(), "503")
			})
			if candidate.Release != good || candidate.Saved != "aaaa" {
				t.Fatalf("premature commit: %+v", candidate)
			}
			b.reopen()
			if mode == "stubborn" {
				v := b.until("waiting for the rejected process again", waiting)
				if v.PID != candidate.PID || v.Release != good || v.Update == nil || v.Update.Status != "running" {
					t.Fatalf("lost the pending rollback: %+v", v)
				}
				if err := b.m.KillIf(p.ID, me, false, &KillTarget{v.PID, v.Started + 1}); err == nil {
					t.Fatal("accepted stale confirmation for a rejected candidate")
				}
				b.must(b.m.KillIf(p.ID, me, false, &KillTarget{v.PID, v.Started}))
			}
			back := b.servingDirect("v2")
			if back.Release != good || back.Exe != live.Exe || back.Saved != "aaaa" || back.Overdue ||
				back.Update == nil || back.Update.Status != "failed" || back.Update.Release != bad {
				t.Fatalf("lost the previous release after interruption: %+v update=%+v", back, back.Update)
			}
			r, err := b.m.all()[0].release(bad)
			b.must(err)
			if !r.Deployed.IsZero() {
				t.Fatal("marked the interrupted candidate as deployed")
			}
		})
	}
}

func TestRestartUpdateOldProcessRefusesStop(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("v1", "aaaa", "stubborn"))
	p := b.p
	p.Stop.Timeout = 1
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	old := b.servingDirect("v1")
	next := b.upload(ver("v2", "aaaa", "ok"), "v2")
	v := b.deployDirect(next, "failed")
	if !running(v) || v.PID != old.PID || v.Started != old.Started || v.Release != "" || !v.Overdue {
		t.Fatalf("changed the old process after stop timeout: %+v", v)
	}
	b.servingDirect("v1")
	out, err := os.ReadFile(filepath.Join(b.dir, "logs", p.ID+".out.log"))
	b.must(err)
	if !bytes.Contains(out, []byte("starting v1")) || bytes.Contains(out, []byte("starting v2")) {
		t.Fatalf("unexpected program starts: %s", out)
	}
}

func TestRestartUpdateManualHTTP(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("v1", "aaaa", "ok"))
	p := b.p
	p.Mode = config.Manual
	p.Env = map[string]string{"LPANEL_APP": "1", "PORT": strconv.Itoa(p.Port)}
	p.Health = config.Health{Type: "http", Path: "/"}
	p.Update.StartTimeout = 3
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	first := b.servingDirect("v1")
	bad := b.upload(ver("bad", "aaaa", "never"), "503")
	v := b.deployDirect(bad, "failed")
	if !running(v) || v.PID == first.PID || v.Exe != p.Exe || v.Release != "" ||
		!strings.Contains(v.Update.Message, "回退") && !strings.Contains(v.Update.Message, "恢复") {
		t.Fatalf("failed HTTP check did not restore the original program: %+v update=%+v", v, v.Update)
	}
	b.servingDirect("v1")
}

func TestRestartUpdateWithoutPort(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	p := b.p
	p.Port = 0
	p.Env = map[string]string{"LPANEL_APP": "1", "PORT": "0"}
	_, err := b.m.Put(p, me)
	b.must(err)
	first := b.upload(ver("v1", "aaaa", "ok"), "v1")
	second := b.upload(ver("v2", "aaaa", "ok"), "v2")
	for _, rid := range []string{first, second, first} {
		if v := b.deployDirect(rid, "done"); !running(v) || v.Release != rid || v.Port != 0 {
			t.Fatalf("could not select release %s without a port: %+v", rid, v)
		}
	}
	b.must(b.m.Stop(p.ID, me))
	b.until("stopped", func(v View) bool { return v.Phase == Stopped && v.Task == nil })
	bad := b.upload(ver("bad", "aaaa", "crash"), "bad")
	v := b.deployDirect(bad, "failed")
	if v.Phase != Stopped || v.PID != 0 || v.Release != first {
		t.Fatalf("failed deployment changed a stopped project's selection or state: %+v", v)
	}
	b.reopen()
	if v := b.view(); v.Phase != Stopped || v.Release != first {
		t.Fatalf("lost the restored selection on panel restart: %+v", v)
	}
}

func TestRestartUpdateWatch(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	rid := b.upload(ver("v2", "aaaa", "ok"), "v2")
	p := b.p
	p.Mode = config.Watch
	_, err := b.m.Put(p, me)
	b.must(err)
	f, err := os.Open(p.Exe)
	b.must(err)
	defer f.Close()
	if _, err := b.m.Upload(p.ID, me, f, "up.exe", "v1"); err == nil {
		t.Fatal("accepted upload in watch mode")
	}
	if _, err := b.m.Preflight(p.ID, rid); err == nil {
		t.Fatal("accepted preflight in watch mode")
	}
	if err := b.m.Deploy(p.ID, me, rid); err == nil {
		t.Fatal("accepted deployment in watch mode")
	}
}
