package process

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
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
	if os.Getenv("LPANEL_CHILD") == "1" {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		if a := os.Getenv("LISTEN"); a != "" {
			l, err := net.Listen("tcp", a)
			if err != nil {
				os.Exit(4)
			}
			defer l.Close()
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
