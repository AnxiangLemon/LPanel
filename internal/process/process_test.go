package process

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as the managed program and as the Ctrl+C helper.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == InterruptCommand {
		os.Exit(RunInterrupt(os.Args[2]))
	}
	if f := os.Getenv("LPANEL_LAUNCHER"); f != "" {
		if os.Getenv("LPANEL_PARENT_LISTEN") == "1" {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				os.Exit(4)
			}
			defer l.Close()
			os.WriteFile(f+".port", fmt.Appendf(nil, "%d", l.Addr().(*net.TCPAddr).Port), 0o600)
		}
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "LPANEL_LAUNCHER=", "LPANEL_READY="+f)
		if err := cmd.Start(); err != nil {
			os.Exit(5)
		}
		for range 1000 {
			if _, err := os.Stat(f + ".exit"); err == nil {
				os.Exit(0)
			}
			time.Sleep(10 * time.Millisecond)
		}
		os.Exit(6)
	}
	if os.Getenv("LPANEL_CHILD") == "1" {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		port := 0
		if a := os.Getenv("LISTEN"); a != "" {
			l, err := net.Listen("tcp", a)
			if err != nil {
				os.Exit(4)
			}
			defer l.Close()
			port = l.Addr().(*net.TCPAddr).Port
		}
		if f := os.Getenv("LPANEL_READY"); f != "" {
			os.WriteFile(f, fmt.Appendf(nil, "%d %d\n", os.Getpid(), port), 0o600)
		}
		for i := range 2000 {
			select {
			case <-c:
				fmt.Println("bye")
				os.Exit(0)
			case <-time.After(5 * time.Millisecond):
				fmt.Println("tick", i, strings.Repeat("x", 60))
			}
		}
		os.Exit(9)
	}
	os.Exit(m.Run())
}

func launcher(t *testing.T, listen string) (*Proc, *Proc, int, string) {
	t.Helper()
	ready := filepath.Join(t.TempDir(), "ready")
	p := child(t, "", "LPANEL_LAUNCHER="+ready, "LISTEN="+listen)
	var pid, port int
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		b, _ := os.ReadFile(ready)
		if n, _ := fmt.Sscanf(string(b), "%d %d", &pid, &port); n == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid <= 0 || listen != "" && (port <= 0 || !Owns(p.PID, port)) {
		t.Fatal("launcher's child did not start")
	}
	listener, err := Observe(pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if q, err := Attach(listener.Identity); err == nil {
			q.Kill()
		}
		wait(t, listener)
	})
	return p, listener, port, ready + ".exit"
}

func TestHasLiveChildrenBeforeListen(t *testing.T) {
	parent, idle, port, exit := launcher(t, "")
	if err := os.WriteFile(exit, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wait(t, parent)
	if port != 0 || !parent.HasLiveChildren() {
		t.Fatal("missed child without a listener")
	}
	q, err := Attach(idle.Identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Kill(); err != nil {
		t.Fatal(err)
	}
	wait(t, idle)
	if parent.HasLiveChildren() {
		t.Fatal("an exited child should not delay a restart")
	}
}

func TestListenerChildAfterExit(t *testing.T) {
	other := child(t, "")
	parent, listener, port, exit := launcher(t, "127.0.0.1:0")
	ancestors, err := ListenerAncestors(listener.PID)
	if err != nil || !ancestors[parent.PID] || !ancestors[os.Getpid()] || ancestors[other.PID] {
		t.Fatalf("unexpected listener ancestors: %v %v", ancestors, err)
	}
	if parent.ListenerChild(port) != nil {
		t.Fatal("a running parent must retain control")
	}
	adopted, err := Attach(parent.Identity)
	if err != nil {
		t.Fatal(err)
	}
	watched, err := Observe(parent.PID)
	if err != nil {
		t.Fatal(err)
	}
	legacy := parent.Identity
	legacy.RunID = ""
	unmarked, err := Attach(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exit, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wait(t, parent)
	wait(t, adopted)
	wait(t, watched)
	wait(t, unmarked)
	ancestors, err = ListenerAncestors(listener.PID)
	if err != nil || !ancestors[parent.PID] {
		t.Fatalf("lost original launcher after exit: %v %v", ancestors, err)
	}
	if watched.ListenerChild(port) != nil {
		t.Fatal("read-only observation gave control over a child")
	}
	if runtime.GOOS == "linux" && unmarked.ListenerChild(port) != nil {
		t.Fatal("session alone cannot identify an orphan")
	}
	if err := other.Kill(); err != nil {
		t.Fatal(err)
	}
	wait(t, other)
	if other.ListenerChild(port) != nil {
		t.Fatal("adopted another launcher's listener from the same executable")
	}
	q := adopted.ListenerChild(port)
	if q == nil || q.PID != listener.PID || q.Start != listener.Start {
		t.Fatalf("expected orphan %d, got %+v", listener.PID, q)
	}
	if err := q.Kill(); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	wait(t, listener)
	if busy, _ := Listening(port); busy {
		t.Fatal("the adopted child's port is still busy")
	}
}

func TestListenerAncestorsRejectUnknownOrCyclicParent(t *testing.T) {
	if _, err := ListenerAncestors(-1); err == nil {
		t.Fatal("accepted an unknown PID")
	}
	if _, err := ancestorSet(10, 20, func(k int) int { return k }); err == nil {
		t.Fatal("accepted a parent cycle")
	}
}

func TestKillEndsListenerChild(t *testing.T) {
	parent, listener, port, _ := launcher(t, "127.0.0.1:0")
	if err := parent.Kill(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if busy, _ := Listening(port); busy {
			t.Fatal("Kill returned while a child was still listening")
		}
	}
	wait(t, parent)
	wait(t, listener)
}

func TestTerminateOnlyConfirmedListener(t *testing.T) {
	t.Setenv("LPANEL_PARENT_LISTEN", "1")
	parent, idle, _, exit := launcher(t, "")
	b, err := os.ReadFile(strings.TrimSuffix(exit, ".exit") + ".port")
	if err != nil {
		t.Fatal(err)
	}
	var port int
	if _, err := fmt.Sscan(string(b), &port); err != nil {
		t.Fatal(err)
	}
	id, err := InspectListener(port)
	if err != nil || id.PID != parent.PID || id.Start != parent.Start || id.Boot != parent.Boot ||
		!filepath.IsAbs(id.Exe) || id.Exe != parent.Exe {
		t.Fatalf("listener not identified: %+v %v", id, err)
	}
	for _, change := range []func(*Identity){
		func(i *Identity) { i.PID++ },
		func(i *Identity) { i.Start++ },
		func(i *Identity) { i.Boot += "changed" },
		func(i *Identity) { i.Exe += ".other" },
	} {
		stale := id
		change(&stale)
		if err := TerminateListener(port, stale); !errors.Is(err, errListenerChanged) {
			t.Fatalf("did not reject stale listener %+v: %v", stale, err)
		}
	}
	if err := TerminateListener(port, id); err != nil {
		t.Fatal(err)
	}
	wait(t, parent)
	if _, err := InspectListener(port); !errors.Is(err, ErrGone) {
		t.Fatalf("port not released: %v", err)
	}
	replacement := child(t, "", fmt.Sprintf("LISTEN=127.0.0.1:%d", port))
	for deadline := time.Now().Add(5 * time.Second); ; {
		current, err := InspectListener(port)
		if err == nil && current.PID == replacement.PID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("replacement failed to bind: %+v %v", current, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := TerminateListener(port, id); !errors.Is(err, errListenerChanged) {
		t.Fatal("accepted a different listener on the same port:", err)
	}
	if idle.Exited() || replacement.Exited() {
		t.Fatal("another process was terminated too")
	}
}

func TestInspectRefusesSelf(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	id, err := InspectListener(port)
	if err == nil || id.PID != os.Getpid() || !filepath.IsAbs(id.Exe) {
		t.Fatalf("expected a protected listener with a path: %+v %v", id, err)
	}
}

func TestInspectRejectsMultipleAddresses(t *testing.T) {
	other, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Skipf("second loopback address unavailable: %v", err)
	}
	defer other.Close()
	port := other.Addr().(*net.TCPAddr).Port
	if _, err := InspectListener(port); !errors.Is(err, ErrGone) {
		t.Fatalf("unrelated address alone became a target: %v", err)
	}
	p := child(t, "", fmt.Sprintf("LISTEN=127.0.0.1:%d", port))
	for deadline := time.Now().Add(5 * time.Second); ; {
		busy, who := Listening(port)
		if busy && len(who) == 1 && who[0].PID == p.PID {
			break
		}
		if time.Now().After(deadline) || p.Exited() {
			t.Fatalf("normal lookup should return only the relevant listener: %v", who)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if id, err := InspectListener(port); err == nil || errors.Is(err, ErrGone) || id.PID != 0 {
		t.Fatalf("did not reject multiple owners across addresses: %+v %v", id, err)
	}
}

func child(t *testing.T, log string, env ...string) *Proc {
	t.Helper()
	self, _ := os.Executable()
	p, err := Start(Spec{Exe: self, Dir: t.TempDir(), Env: append(env, "LPANEL_CHILD=1"), Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Kill(); <-p.Done() })
	return p
}

func wait(t *testing.T, p *Proc) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("program did not exit")
	}
}

// Asking one program to exit must not reach another one.
func TestInterruptOnlyTarget(t *testing.T) {
	dir := t.TempDir()
	la := filepath.Join(dir, "a.log")
	a, b := child(t, la), child(t, filepath.Join(dir, "b.log"))
	time.Sleep(300 * time.Millisecond)
	if err := a.Interrupt(); err != nil {
		t.Fatal(err)
	}
	wait(t, a)
	if out, _ := os.ReadFile(la); !strings.Contains(string(out), "bye") || a.ExitText() != "退出代码 0" {
		t.Fatalf("not a graceful exit: %s", a.ExitText())
	}
	time.Sleep(200 * time.Millisecond)
	if b.Exited() {
		t.Fatal("the other program was stopped too")
	}
}

func TestAttach(t *testing.T) {
	p := child(t, "")
	q, err := Attach(p.Identity)
	if err != nil {
		t.Fatal(err)
	}
	if _, rss, ok := q.Usage(); !ok || rss == 0 {
		t.Fatal("no usage for an adopted program")
	}
	if d := time.Since(q.StartedAt); d < 0 || d > 5*time.Second {
		t.Fatalf("start time is off by %v", d)
	}
	wrong := p.Identity
	wrong.Start++
	if _, err := Attach(wrong); err != ErrGone {
		t.Fatalf("a reused PID must not be adopted: %v", err)
	}
	if err := q.Kill(); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	wait(t, p)
	if _, err := Attach(p.Identity); err != ErrGone {
		t.Fatalf("an ended program must be reported as gone: %v", err)
	}
}

func TestPortOwner(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if busy, _ := Listening(port); busy {
		t.Fatal("port should be free")
	}
	p, other := child(t, "", "LISTEN="+addr), child(t, "")
	time.Sleep(300 * time.Millisecond)
	if !Owns(p.PID, port) || !Owns(os.Getpid(), port) {
		t.Fatal("owner or its parent not recognised")
	}
	if Owns(other.PID, port) {
		t.Fatal("wrong owner accepted")
	}
	if _, who := Listening(port); len(who) != 1 || who[0].PID != p.PID || who[0].Exe == "" {
		t.Fatalf("owner not named: %+v", who)
	}
}

func TestSample(t *testing.T) {
	s := ReadSample(t.TempDir())
	if s.CPUTotal == 0 || s.CPUBusy > s.CPUTotal || s.MemUsed == 0 || s.MemUsed > s.MemTotal || s.DiskUsed == 0 || s.DiskUsed > s.DiskTotal {
		t.Fatalf("implausible sample: %+v", s)
	}
}
