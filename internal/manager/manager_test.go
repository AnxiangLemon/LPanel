package manager

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/store"
)

func TestGuardAndAdopt(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	id := b.p.ID
	b.must(b.m.Start(id, me))
	first := b.until("start", running).PID
	b.until("listening", func(View) bool { _, _, err := b.get("/"); return err == nil })

	if err := b.m.Start(id, me); err == nil {
		t.Fatal("started twice")
	}
	b.reopen()
	if v := b.view(); v.PID != first || v.Phase != Running {
		t.Fatalf("not adopted after a panel restart: %+v", v)
	}
	b.get("/die")
	v := b.until("automatic restart", func(v View) bool { return running(v) && v.PID != first })
	if v.Failures != 1 {
		t.Fatalf("failures = %d", v.Failures)
	}

	b.until("listening again", func(View) bool { _, _, err := b.get("/"); return err == nil })
	b.must(b.m.Stop(id, me))
	b.until("stop", func(v View) bool { return v.Phase == Stopped && v.Task == nil })
	out, _ := os.ReadFile(filepath.Join(b.dir, "logs", id+".out.log"))
	if !bytes.Contains(out, []byte("bye")) {
		t.Fatal("not a graceful stop")
	}
	b.reopen()
	time.Sleep(1500 * time.Millisecond)
	if v := b.view(); v.Phase != Stopped {
		t.Fatalf("a stopped project came back: %+v", v)
	}
	acts := ""
	for _, e := range b.m.Audit.Recent(id, 50) {
		acts = e.Action + "," + acts
	}
	if acts != "添加项目,启动,意外退出,自动重启,停止," {
		t.Fatal(acts)
	}
}

func TestBackoffAndPortConflict(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("x", "a", "crash"))
	b.must(b.m.Start(b.p.ID, me))
	v := b.until("second failure", func(v View) bool { return v.Phase == Backoff && v.Failures == 2 })
	if d := v.RetryAt - time.Now().UnixMilli(); d < 1000 || d > 2100 || !strings.Contains(v.Reason, "退出代码 7") {
		t.Fatalf("retry in %d ms, %s", d, v.Reason)
	}
	b.must(b.m.Stop(b.p.ID, me)) // must cancel the pending retry
	b.until("stop", func(v View) bool { return v.Phase == Stopped })
	time.Sleep(2500 * time.Millisecond)
	if v := b.view(); v.Phase != Stopped || v.RetryAt != 0 {
		t.Fatalf("retry was not cancelled: %+v", v)
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(b.p.Port))
	b.must(err)
	defer l.Close()
	b.must(b.m.Start(b.p.ID, me))
	v = b.until("conflict", func(v View) bool { return v.Phase == Backoff })
	if !strings.Contains(v.Reason, "占用，进程号 "+strconv.Itoa(os.Getpid())) {
		t.Fatal(v.Reason)
	}
	b.m.Stop(b.p.ID, me)
}

func TestManualWaitAndOverdue(t *testing.T) {
	b := newBench(t)
	b.add(false, ver("x", "a", "stubborn"))
	dep := freePorts(t, 1)[0]
	p := b.p
	p.Mode, p.WaitFor, p.Stop.Timeout = config.Manual, []string{"127.0.0.1:" + strconv.Itoa(dep)}, 1
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	b.until("waiting", func(v View) bool { return v.Phase == Waiting && v.Task != nil && v.Task.Cancel })
	b.must(b.m.Stop(p.ID, me)) // cancels the wait
	b.until("cancelled", func(v View) bool { return v.Phase == Stopped && v.Task == nil })
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(dep))
	b.must(err)
	defer l.Close()
	b.must(b.m.Start(p.ID, me))
	b.until("start", running)
	b.until("listening", func(View) bool { _, _, err := b.get("/"); return err == nil })
	b.must(b.m.Stop(p.ID, me))
	v := b.until("overdue", func(v View) bool { return v.Overdue && v.Task == nil })
	if v.Phase != Running {
		t.Fatal("must not pretend it stopped:", v.Phase)
	}
	b.must(b.m.Kill(p.ID, me, false))
	b.until("killed", func(v View) bool { return v.Phase == Stopped })
}

func TestUpdateUnderLoad(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	id := b.p.ID
	b.must(b.m.Start(id, me))
	b.until("traffic", routed)
	if v, _, err := b.get("/"); v != "v1" || err != nil {
		t.Fatal(v, err)
	}
	if _, _, err := b.get("/_in/ready"); err == nil {
		t.Fatal("internal path is public")
	}
	v1 := b.view().Release
	v2 := b.upload(ver("v2", "aaaa", "ok"), "v2")

	var good, bad atomic.Int64
	seen := sync.Map{}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			c := &http.Client{Transport: &http.Transport{}}
			for {
				select {
				case <-stop:
					return
				default:
				}
				r, err := c.Post(fmt.Sprintf("http://127.0.0.1:%d/", b.p.Port), "text/plain", strings.NewReader("hello"))
				if err != nil {
					bad.Add(1)
					continue
				}
				body, _ := io.ReadAll(r.Body)
				r.Body.Close()
				if r.StatusCode != 200 || string(body) != "hello" {
					bad.Add(1)
				} else {
					good.Add(1)
					seen.Store(r.Header.Get("X-Version"), true)
				}
			}
		})
	}
	slow := make(chan string, 1)
	go func() { _, s, err := b.get("/slow"); slow <- fmt.Sprint(s, err) }()
	b.must(b.m.Deploy(id, me, v2))
	if err := b.m.Restart(id, me); err == nil {
		t.Error("another operation was accepted during an update")
	}
	b.until("update", func(v View) bool { return v.Update != nil && v.Update.Status == "done" })
	if s := <-slow; s != "v1<nil>" {
		t.Errorf("a request in progress was cut off: %s", s)
	}
	if v, _, _ := b.get("/"); v != "v2" {
		t.Errorf("serving %s", v)
	}
	// Older panels didn't record a deployment time for the first import.
	u := b.m.all()[0]
	first, err := u.release(v1)
	b.must(err)
	first.Deployed = time.Time{}
	b.must(u.saveRelease(first))
	b.must(b.m.Deploy(id, me, v1)) // roll back
	b.until("rollback", func(v View) bool { return v.Update.Status == "done" && v.Release == v1 && v.Task == nil })
	close(stop)
	wg.Wait()
	if entries := b.m.Audit.Recent(id, 1); len(entries) != 1 || !entries[0].OK || entries[0].Action != "回退到 首次导入" {
		t.Errorf("missing rollback record: %+v", entries)
	}
	_, s1 := seen.Load("v1")
	_, s2 := seen.Load("v2")
	if bad.Load() != 0 || good.Load() < 200 || !s1 || !s2 {
		t.Errorf("good=%d bad=%d v1=%v v2=%v", good.Load(), bad.Load(), s1, s2)
	}
	t.Logf("%d requests, %d failed", good.Load(), bad.Load())
	if left, _ := filepath.Glob(filepath.Join(b.dir, "releases", id, "*", "stop-*")); len(left) != 0 {
		t.Error("stop files left behind", left)
	}
}

func TestWebsiteUpdate(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	p.Health = config.Health{Type: "http"} // GET /, status 200, no body rule
	p.ArgsIfSaved = nil
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	initial := b.until("traffic", routed)

	// The port is open but the homepage returns 503.
	b.must(b.m.Deploy(p.ID, me, b.upload(ver("down", "aaaa", "never"), "down")))
	v := b.until("homepage check", func(v View) bool { return v.Task == nil })
	if v.Update.Status != "failed" || v.Update.Step != stepReady || !strings.Contains(v.Update.Message, "503") {
		t.Fatalf("unavailable homepage: %+v", v.Update)
	}
	if got, _, err := b.get("/"); err != nil || got != "v1" || v.PID != initial.PID {
		t.Fatalf("expected original process to keep serving, got %q: %v", got, err)
	}

	// This candidate passes the direct check but fails through the gate.
	bad := b.upload(ver("v2", "aaaa", "badconfirm"), "v2")
	good := b.upload(ver("v3", "aaaa", "ok"), "v3")
	b.must(b.m.Deploy(p.ID, me, bad))
	b.until("public check", func(v View) bool { return v.Update.Step == stepConfirm })
	client := http.Client{Timeout: 20 * time.Second}
	download, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/download", p.Port))
	b.must(err)
	defer download.Body.Close()
	if download.Header.Get("X-Version") != "v2" {
		t.Fatal("download did not start on the candidate")
	}
	v = b.until("reverted traffic", func(v View) bool {
		return v.Update.Status == "failed" && v.Task == nil
	})
	if got, _, err := b.get("/"); err != nil || got != "v1" || v.PID != initial.PID || v.Release != initial.Release {
		t.Fatalf("expected original version after revert, got %q: %v", got, err)
	}
	if v.Slots[1].State != "drain" || v.Slots[1].PID == 0 {
		t.Fatalf("candidate must finish the download before stopping: %+v", v.Slots)
	}
	var saved state
	b.must(store.ReadJSON(b.m.all()[0].statePath(), &saved))
	if saved.Next != nil || saved.Old == nil || saved.Old.Release != bad {
		t.Fatalf("draining candidate not saved: %+v", saved)
	}
	if _, err := os.Stat(saved.Old.StopFile); !os.IsNotExist(err) {
		t.Fatalf("unexpected stop during the download: %v", err)
	}
	p.Name = "Renamed site"
	_, err = b.m.Put(p, me)
	b.must(err)
	changed := p
	changed.Port = freePorts(t, 1)[0]
	if _, err := b.m.Put(changed, me); err == nil {
		t.Fatal("changed the entry port while draining")
	}
	changed = p
	changed.Update.Enabled = false
	if _, err := b.m.Put(changed, me); err == nil {
		t.Fatal("disabled updates while draining")
	}
	b.reopen() // The panel may restart while the candidate is draining.
	if got := b.view(); got.Name != p.Name || got.Port != p.Port || !got.Updates {
		t.Fatalf("unexpected settings after restart: %+v", got)
	}
	if err := b.m.Deploy(p.ID, me, good); err == nil {
		t.Fatal("reused a slot that was still draining")
	}
	res, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/finish", v.Slots[1].Port))
	b.must(err)
	res.Body.Close()
	body, err := io.ReadAll(download.Body)
	if err != nil || string(body) != "start-complete" {
		t.Fatalf("interrupted download: %q %v", body, err)
	}
	b.until("candidate stopped", func(v View) bool { return v.Slots[1].State == "free" })
	b.must(b.m.Deploy(p.ID, me, good))
	b.until("next deployment", func(v View) bool { return v.Update.Status == "done" && v.Release == good })
	if got, _, err := b.get("/"); err != nil || got != "v3" {
		t.Fatalf("new version: %q %v", got, err)
	}
}

func TestBadVersionsAreRefused(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	id := b.p.ID
	b.must(b.m.Start(id, me))
	pid := b.until("traffic", routed).PID
	for _, c := range []struct{ text, want string }{
		{ver("bad", "aaaa", "crash"), "退出代码 7）"},
		{ver("slow", "aaaa", "never"), "没有就绪"},
		{ver("other", "bbbb", "ok"), "旧版继续服务"},
	} {
		b.must(b.m.Deploy(id, me, b.upload(c.text, "bad")))
		v := b.until("failure", func(v View) bool { return v.Update.Status == "failed" && v.Task == nil })
		if !strings.Contains(v.Update.Message, c.want) || v.PID != pid || !v.Routed {
			t.Errorf("%s: %s, %+v", c.text, v.Update.Message, v)
		}
		if got, _, err := b.get("/"); got != "v1" || err != nil {
			t.Errorf("not served by v1: %s %v", got, err)
		}
		if busy := portFree(b.p.Update.Slots[1]); busy != nil {
			t.Error("the refused version is still running")
		}
	}
	// Programs that cannot check the database themselves are caught here.
	p, _ := b.m.Project(id)
	p.ArgsIfSaved = nil
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Restart(id, me))
	b.until("restart", func(v View) bool { return routed(v) && v.PID != pid })
	b.must(b.m.Deploy(id, me, b.upload(ver("other2", "cccc", "ok"), "bad")))
	v := b.until("failure", func(v View) bool {
		return v.Update.Status == "failed" && strings.Contains(v.Update.Message, "标识不一致")
	})
	if _, err := b.m.Upload(id, me, strings.NewReader("not a program"), "x.exe", ""); err == nil {
		t.Error("a text file was accepted as a program")
	}
	_ = v
}

// The panel can disappear at any step; the next one must end in one clear state.
func TestPanelDiesDuringUpdate(t *testing.T) {
	for _, c := range []struct {
		step int
		want string
	}{{stepReady, "v1"}, {stepSwitch, "v1"}, {stepConfirm, "v2"}} {
		t.Run(strconv.Itoa(c.step), func(t *testing.T) {
			b := newBench(t)
			b.add(true, ver("v1", "aaaa", "ok"))
			b.must(b.m.Start(b.p.ID, me))
			b.until("traffic", routed)
			v2 := b.upload(ver("v2", "aaaa", "ok"), "v2")
			reached := make(chan struct{})
			testStep = func(n int) {
				if n == c.step {
					close(reached)
					runtime.Goexit() // the old panel is gone from here on
				}
			}
			b.must(b.m.Deploy(b.p.ID, me, v2))
			<-reached
			testStep = nil
			b.reopen()
			b.until("one version", func(v View) bool {
				got, _, err := b.get("/")
				busy := 0
				for _, p := range b.p.Update.Slots {
					if portFree(p) != nil {
						busy++
					}
				}
				u := b.m.all()[0]
				u.mu.Lock()
				clean := u.st.Next == nil && u.st.Old == nil
				u.mu.Unlock()
				return err == nil && got == c.want && busy == 1 && routed(v) && clean
			})
		})
	}
}

func TestGateCrash(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	b.must(b.m.Start(b.p.ID, me))
	pid := b.until("traffic", routed).PID
	st, err := b.m.gate.Status(context.Background())
	b.must(err)
	g, err := os.FindProcess(st.PID)
	b.must(err)
	g.Kill()
	b.until("recovery", func(v View) bool {
		got, _, err := b.get("/")
		st2, e2 := b.m.gate.Status(context.Background())
		return err == nil && got == "v1" && e2 == nil && st2.PID != st.PID
	})
	if v := b.view(); v.PID != pid {
		t.Fatal("the program was restarted too")
	}
	b.must(b.m.RestartGate(me))
	if got, _, err := b.get("/"); got != "v1" {
		t.Fatal(got, err)
	}
}

func TestSwitchUpdateOffAndOn(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	id := b.p.ID
	b.must(b.m.Start(id, me))
	b.until("traffic", routed)
	p, _ := b.m.Project(id)
	p.Update.Enabled = false
	_, err := b.m.Put(p, me)
	b.must(err)
	if !b.view().Pending {
		t.Fatal("should ask for a restart")
	}
	b.must(b.m.Restart(id, me))
	b.until("direct", func(v View) bool { got, _, _ := b.get("/"); return running(v) && !v.Pending && got == "v1" })
	p.Update.Enabled = true
	_, err = b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Restart(id, me))
	b.until("behind the gate again", routed)
	if err := b.m.Remove(id, me); err == nil {
		t.Fatal("removed while running")
	}
	b.must(b.m.Stop(id, me))
	b.until("stop", func(v View) bool { return v.Phase == Stopped && v.Task == nil })
	b.must(b.m.Remove(id, me))
	if portFree(b.p.Port) != nil {
		t.Fatal("entry port still open")
	}
}

func TestUnfinishedUploadsAreDropped(t *testing.T) {
	b := newBench(t)
	left := filepath.Join(b.dir, "releases", "p-1", ".upload-123")
	kept := filepath.Join(b.dir, "releases", "p-1", "r-1")
	for _, d := range []string{left, kept} {
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "app.exe"), []byte("x"), 0o644)
	}
	b.reopen()
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatal("unfinished upload is still there:", err)
	}
	if _, err := os.Stat(filepath.Join(kept, "app.exe")); err != nil {
		t.Fatal("a real version was touched:", err)
	}
}

func TestSame(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, b, 0o644)
		return p
	}
	big := bytes.Repeat([]byte("lpanel "), 30000) // more than one read
	other := bytes.Clone(big)
	other[len(other)-1] = '!'
	a, b, c := write("a", big), write("b", bytes.Clone(big)), write("c", other)
	if !same(a, b) || same(a, c) || same(a, filepath.Join(dir, "missing")) || same(a, write("d", big[:10])) {
		t.Fatal("wrong answer")
	}
}

func TestProjectIDDuringConfigure(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	id := b.p.ID
	rid := b.upload(ver("v2", "aaaa", "ok"), "v2")
	u := b.m.all()[0]

	// Project lookup and the release directory must stay stable while the
	// settings struct is being replaced, even if the ID itself never changes.
	var wg sync.WaitGroup
	wg.Go(func() {
		p := b.p
		for range 100 {
			p.Update.DrainTimeout++
			if err := u.configure(p, func() error { return nil }); err != nil {
				t.Error(err)
				return
			}
		}
	})
	for range 10 {
		rs, err := b.m.Releases(id)
		if err != nil || len(rs) != 1 || rs[0].ID != rid {
			t.Errorf("unexpected releases: %+v, %v", rs, err)
			break
		}
	}
	wg.Wait()
}

// Trusted proxies come from config.toml, which only changes while the panel is
// stopped: the running gate must pick up the new list when the panel returns.
func TestGateTrustFollowsConfig(t *testing.T) {
	b := newBench(t)
	b.trust = []string{"127.0.0.1"}
	b.reopen()
	b.add(true, ver("v1", "aaaa", "ok"))
	b.must(b.m.Start(b.p.ID, me))
	b.until("traffic", routed)
	trust := func() []string {
		st, err := b.m.gate.Status(context.Background())
		b.must(err)
		return st.Routes[0].Trust
	}
	if got := trust(); !slices.Equal(got, b.trust) {
		t.Fatal("route was set without the configured trust:", got)
	}
	b.trust = []string{"10.0.0.0/8"}
	b.reopen()
	if got := trust(); !slices.Equal(got, b.trust) {
		t.Fatal("restarted panel kept the old trust:", got)
	}
	if got, _, err := b.get("/"); got != "v1" {
		t.Fatal("traffic was disturbed:", got, err)
	}
}
