package manager

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"syscall"
	"testing"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/gate"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

// The test binary also plays the Ctrl+C helper, the gate and the managed
// program. Versions are copies of it with different text appended.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == process.InterruptCommand {
		os.Exit(process.RunInterrupt(os.Args[2]))
	}
	if len(os.Args) > 3 && os.Args[1] == "gate" {
		g, err := gate.New(filepath.Join(os.Args[3], "data"), "test", log.New(io.Discard, "", 0))
		if err == nil {
			err = g.Serve(context.Background(), filepath.Join(os.Args[3], "data"))
		}
		if err != nil {
			os.WriteFile(filepath.Join(os.Args[3], "gate.err"), []byte(err.Error()), 0o644)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("LPANEL_APP") == "1" {
		app()
	}
	os.Exit(m.Run())
}

var tail = regexp.MustCompile(`<<v=(\w+) mark=(\w+) mode=(\w+)>>$`)

func app() {
	fs := flag.NewFlagSet("app", flag.ExitOnError)
	id := fs.String("deploy-id", "", "")
	db := fs.String("deploy-db", "", "")
	fs.Parse(os.Args[1:])
	self, _ := os.Executable()
	b, _ := os.ReadFile(self)
	ver, mark, mode := "v0", "aaaa", "ok"
	if m := tail.FindSubmatch(b[max(0, len(b)-200):]); m != nil {
		ver, mark, mode = string(m[1]), string(m[2]), string(m[3])
	}
	b = nil
	fmt.Println("starting", ver, "port", os.Getenv("PORT"))
	// Register before signalling readiness. Windows sends Ctrl+C to the
	// whole console, including a child still waiting to bind its socket.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	if mode == "launcher" || mode == "wrapper" || mode == "restart" {
		if os.Getenv("LPANEL_LISTENER") == "" {
			cmd := exec.Command(self)
			cmd.Env = append(os.Environ(), "LPANEL_LISTENER=1")
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			if err := cmd.Start(); err != nil {
				os.Exit(10)
			}
			os.WriteFile("listener.pid", fmt.Appendf(nil, "%d", cmd.Process.Pid), 0o600)
			if mode != "launcher" {
				<-stop
			}
			os.Exit(0)
		}
		// Bound the lifetime even when the tested manager fails to find us.
		time.AfterFunc(20*time.Second, func() { os.Exit(11) })
		if mode != "wrapper" {
			os.WriteFile("child-ready", nil, 0o600)
			for {
				if _, err := os.Stat("listen-now"); err == nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		mode = "stubborn"
	}
	if mode == "crash" {
		fmt.Println("ERROR cannot start")
		os.Exit(7)
	}
	if *db != "" && *db != mark {
		fmt.Println("ERROR wrong database")
		os.Exit(8)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/_in/ready", func(w http.ResponseWriter, r *http.Request) {
		if mode == "never" {
			w.WriteHeader(503)
			return
		}
		fmt.Fprintf(w, "%s %d %s", *id, os.Getpid(), mark)
	})
	mux.HandleFunc("/die", func(w http.ResponseWriter, r *http.Request) { os.Exit(5) })
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		io.WriteString(w, ver)
	})
	// Let a real download reach the candidate before its public check fails.
	// The test finishes the download via the candidate's private port.
	if mode == "badconfirm" {
		started, finish := make(chan struct{}), make(chan struct{})
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Forwarded-For") == "" {
				return
			}
			select {
			case <-started:
				w.WriteHeader(503)
			case <-r.Context().Done():
			}
		})
		mux.HandleFunc("/download", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Version", ver)
			io.WriteString(w, "start-")
			w.(http.Flusher).Flush()
			close(started)
			select {
			case <-finish:
				io.WriteString(w, "complete")
			case <-r.Context().Done():
			}
		})
		mux.HandleFunc("/finish", func(http.ResponseWriter, *http.Request) { close(finish) })
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Version", ver)
		if mode == "never" {
			w.WriteHeader(503)
			return
		}
		io.Copy(w, r.Body)
	})
	srv := &http.Server{Addr: "127.0.0.1:" + os.Getenv("PORT"), Handler: mux}
	go func() {
		for os.Getenv("STOPFILE") == "1" {
			if _, err := os.Stat(filepath.Join(filepath.Dir(self), "stop-"+*id+".request")); err == nil {
				stop <- os.Interrupt
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	go func() {
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			fmt.Println("ERROR", err)
			os.Exit(6)
		}
	}()
	<-stop
	if mode == "stubborn" {
		select {}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
	fmt.Println("bye")
	os.Exit(0)
}

type bench struct {
	t   *testing.T
	dir string
	m   *Manager
	p   config.Project

	trust []string // gate.trusted_proxies in config.toml
}

var me = store.Actor{User: "admin", IP: "127.0.0.1"}

func program(t *testing.T, path, text string) {
	t.Helper()
	self, _ := os.Executable()
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, text...), 0o755); err != nil {
		t.Fatal(err)
	}
}

func ver(v, mark, mode string) string { return fmt.Sprintf("<<v=%s mark=%s mode=%s>>", v, mark, mode) }

func newBench(t *testing.T) *bench {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"data", "logs", "app"} {
		os.Mkdir(filepath.Join(dir, d), 0o755)
	}
	b := &bench{t: t, dir: dir}
	b.open()
	t.Cleanup(func() {
		for _, u := range b.m.all() {
			u.mu.Lock()
			u.st.Desired = wantStopped
			ps := []*process.Proc{u.proc, u.oldProc}
			u.mu.Unlock()
			for _, p := range ps {
				if p != nil {
					p.Kill()
					<-p.Done()
				}
			}
		}
		b.m.gate.Shutdown(context.Background())
		b.m.Close()
		time.Sleep(300 * time.Millisecond)
	})
	return b
}

func (b *bench) open() {
	b.t.Helper()
	panel := &config.Panel{Logs: config.Logs{MaxSizeMB: 20, Keep: 5}, Gate: config.Gate{TrustedProxies: b.trust}}
	m, err := New(b.dir, "test", panel, nil, log.New(b.t.Output(), "", log.Ltime))
	if err != nil {
		b.t.Fatal(err)
	}
	b.m = m
}

// reopen behaves like a panel that was killed and started again.
func (b *bench) reopen() { b.m.Close(); b.open() }

func freePorts(t *testing.T, n int) []int {
	var out []int
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		out = append(out, l.Addr().(*net.TCPAddr).Port)
	}
	return out
}

func (b *bench) add(update bool, text string) {
	b.t.Helper()
	name := "app"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe := filepath.Join(b.dir, "app", name)
	program(b.t, exe, text)
	ports := freePorts(b.t, 3)
	p := config.Project{Name: "Demo", Mode: config.Guard, Exe: exe, Port: ports[0],
		Env:  map[string]string{"LPANEL_APP": "1", "PORT": "{{port}}"},
		Stop: config.Stop{Timeout: 8},
	}
	if update {
		p.Env["STOPFILE"] = "1"
		p.Args = []string{"-deploy-id", "{{deploy_id}}"}
		p.ArgsIfSaved = []string{"-deploy-db", "{{saved}}"}
		p.Health = config.Health{Type: "http", Path: "/_in/ready", Body: `^{{deploy_id}} {{pid}} (\w+)$`}
		p.Stop.Method, p.Stop.File = "file", "{{release_dir}}/stop-{{deploy_id}}.request"
		p.Update = config.Update{Enabled: true, Slots: ports[1:], Block: []string{"/_in"}, StartTimeout: 6}
	}
	id, err := b.m.Put(p, me)
	if err != nil {
		b.t.Fatal(err)
	}
	b.p, _ = b.m.Project(id)
}

func (b *bench) view() View { return b.m.Snapshot().Projects[0] }

func (b *bench) until(what string, ok func(View) bool) View {
	b.t.Helper()
	end := time.Now().Add(25 * time.Second)
	for time.Now().Before(end) {
		if v := b.view(); ok(v) {
			return v
		}
		time.Sleep(30 * time.Millisecond)
	}
	b.t.Fatalf("timed out waiting for %s: %+v update=%+v", what, b.view(), b.view().Update)
	return View{}
}

func (b *bench) get(path string) (string, string, error) {
	r, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", b.p.Port, path))
	if err != nil {
		return "", "", err
	}
	defer r.Body.Close()
	body, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 {
		return "", "", errors.New(r.Status)
	}
	return r.Header.Get("X-Version"), string(body), nil
}

func (b *bench) upload(text, label string) string {
	b.t.Helper()
	tmp := filepath.Join(b.t.TempDir(), "up.exe")
	program(b.t, tmp, text)
	f, _ := os.Open(tmp)
	defer f.Close()
	r, err := b.m.Upload(b.p.ID, me, f, "up.exe", label)
	if err != nil {
		b.t.Fatal(err)
	}
	return r.ID
}

func (b *bench) must(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

func running(v View) bool { return v.Phase == Running && v.Task == nil }
func routed(v View) bool  { return running(v) && v.Routed }
