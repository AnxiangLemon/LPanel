package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Both listeners are short-lived copies of this test, on a private loopback
// port. The first chooses the port and the managed one must take it over.
func TestResolvePortListener(t *testing.T) {
	port := os.Getenv("LPANEL_TEST_LISTEN_PORT")
	if port == "" {
		return
	}
	l, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fmt.Println(l.Addr().(*net.TCPAddr).Port)
	l.(*net.TCPListener).SetDeadline(time.Now().Add(20 * time.Second))
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		fmt.Fprintln(c, os.Getpid())
		c.Close()
	}
}

type portProject struct {
	ID, Phase string
	PID       int
	Conflict  *struct {
		Port, PID           int
		Exe, Token, Blocked string
	}
}

func (e *env) portEvent(phase string, remote bool) portProject {
	e.t.Helper()
	r, _ := http.NewRequest("GET", e.srv.URL+"/api/events", nil)
	if remote {
		r.Header.Set("X-Forwarded-For", "192.0.2.1")
	}
	resp, err := e.http.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var frame struct{ Projects []portProject }
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			e.t.Fatal(err)
		}
		for _, p := range frame.Projects {
			if p.ID == "demo" && p.Phase == phase {
				return p
			}
		}
	}
	e.t.Fatalf("missing project event for %s: HTTP %d, %v", phase, resp.StatusCode, sc.Err())
	return portProject{}
}

func TestResolvePort(t *testing.T) {
	e := setup(t)
	e.http.Timeout = 10 * time.Second
	const base = "/api/projects/demo/"
	const resolve = base + "resolve-port"
	post := func(path string, body any, want int, edit ...func(*http.Request)) {
		t.Helper()
		if c, v := e.call("POST", path, body, edit...); c != want {
			t.Fatalf("%s returned %d, want %d: %v", path, c, want, v)
		}
	}
	post(resolve, nil, 401)
	post("/api/setup", map[string]string{"password": pw}, 200)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(e.dir, "external listener"+filepath.Ext(exe))
	if err := os.WriteFile(other, b, 0o755); err != nil {
		t.Fatal(err)
	}
	const arg = "-test.run=^TestResolvePortListener$"
	cmd := exec.Command(other, arg)
	cmd.Env = append(os.Environ(), "LPANEL_TEST_LISTEN_PORT=0")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	var port int
	if _, err := fmt.Fscanln(out, &port); err != nil {
		t.Fatal(err)
	}
	post("/api/projects", map[string]any{
		"name": "demo", "mode": "manual", "exe": exe, "port": port, "args": []string{arg},
		"env": map[string]string{"LPANEL_TEST_LISTEN_PORT": "{{port}}"},
	}, 200)
	defer func() {
		if r, err := e.http.Post(e.srv.URL+base+"kill", "application/json", nil); err == nil {
			r.Body.Close()
		}
	}()
	post(base+"start", nil, 200)
	c := e.portEvent("failed", false).Conflict
	if c == nil || c.Port != port || c.PID != cmd.Process.Pid || !filepath.IsAbs(c.Exe) || !strings.EqualFold(c.Exe, other) || c.Token == "" || c.Blocked != "" {
		t.Fatal("missing or incorrect listener details in local event")
	}
	remote := e.portEvent("failed", true).Conflict
	if remote == nil || remote.Port != port || remote.PID != c.PID || remote.Blocked == "" || remote.Token != "" || remote.Exe != "" {
		t.Fatal("restricted event must redact the executable and confirmation")
	}
	confirm := map[string]string{"token": c.Token}
	post(resolve, confirm, 403, header("X-Forwarded-For", "192.0.2.1"))
	post(resolve, map[string]any{"token": c.Token, "pid": c.PID}, 400)
	post(resolve, map[string]string{"token": ""}, 400)
	post(resolve, map[string]string{"token": "wrong"}, 400)
	post(resolve, confirm, 200)
	project := e.portEvent("running", false)
	if project.PID <= 0 || project.PID == c.PID || project.Conflict != nil {
		t.Fatal("expected the managed process without a conflict")
	}
	post(resolve, confirm, 400) // replay must not terminate the new listener
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		defer conn.Close()
		conn.SetReadDeadline(end)
		var pid int
		if _, err := fmt.Fscanln(conn, &pid); err != nil || pid != project.PID {
			t.Fatalf("expected PID %d on port %d, got %d: %v", project.PID, port, pid, err)
		}
		return
	}
	t.Fatal("new project did not bind the released port")
}
