package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"lpanel/internal/auth"
	"lpanel/internal/config"
	"lpanel/internal/manager"
)

type env struct {
	t    *testing.T
	dir  string
	cfg  *config.Panel
	h    http.Handler
	jar  http.CookieJar
	srv  *httptest.Server
	http *http.Client
}

func setup(t *testing.T) *env {
	dir := t.TempDir()
	for _, d := range []string{"data", "logs"} {
		os.Mkdir(filepath.Join(dir, d), 0o755)
	}
	cfg := &config.Panel{Logs: config.Logs{MaxSizeMB: 1, Keep: 2}}
	m, err := manager.New(dir, "test", cfg, nil, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := auth.New(filepath.Join(dir, "data"), time.Hour)
	s := &Server{M: m, Auth: a, Config: cfg, Files: fstest.MapFS{"index.html": {Data: []byte("<html>")}, ".gitkeep": {}}}
	srv := httptest.NewServer(s.Handler())
	jar, _ := cookiejar.New(nil)
	t.Cleanup(func() { srv.Close(); m.Close() })
	return &env{t, dir, cfg, s.Handler(), jar, srv, &http.Client{Jar: jar}}
}

func (e *env) call(method, path string, body any, edit ...func(*http.Request)) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	r, _ := http.NewRequest(method, e.srv.URL+path, bytes.NewReader(b))
	// The client's own jar follows the Host header, which these tests change.
	for _, c := range e.jar.Cookies(r.URL) {
		r.AddCookie(c)
	}
	for _, f := range edit {
		f(r)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	e.jar.SetCookies(r.URL, resp.Cookies())
	out := map[string]any{}
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func header(k, v string) func(*http.Request) {
	return func(r *http.Request) {
		if k == "Host" {
			r.Host = v
			return
		}
		r.Header.Set(k, v)
	}
}

const pw = "a long password"

func TestReleasePreflight(t *testing.T) {
	e := setup(t)
	if code, _ := e.call("GET", "/api/projects/site/releases/unknown/preflight", nil); code != 401 {
		t.Fatalf("preflight without a session: %d", code)
	}
	if code, v := e.call("POST", "/api/setup", map[string]string{"password": pw}); code != 200 {
		t.Fatal(code, v)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := map[string]any{
		"name": "site", "exe": exe, "mode": "manual", "port": 8080, "args": []string{"--port={{port}}"},
		"update": map[string]any{"enabled": true, "slots": []int{8081, 8082}},
	}
	if code, v := e.call("POST", "/api/projects", p); code != 200 {
		t.Fatal(code, v)
	}
	f, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/projects/site/releases"
	code, v := e.call("POST", path+"?name=app", nil, func(r *http.Request) {
		r.Body, r.ContentLength = f, st.Size()
	})
	if code != 200 || v["id"] == nil {
		t.Fatal(code, v)
	}
	check := path + "/" + v["id"].(string) + "/preflight"
	// Viewing the preview has the same permissions as deploying an existing
	// release and must not require permission to upload another file.
	code, v = e.call("GET", check, nil, header("Host", "server.example"))
	if code != 200 || v["warnings"] == nil || !strings.Contains(v["summary"].(string), "可用内存") {
		t.Fatal(code, v)
	}
}

func TestAccess(t *testing.T) {
	e := setup(t)
	p := map[string]string{"password": pw}
	// A tunnel on this machine must not pass for the local administrator.
	for _, f := range []func(*http.Request){header("X-Forwarded-For", "8.8.8.8"), header("Host", "panel.example.com")} {
		if c, _ := e.call("POST", "/api/setup", p, f); c != 400 {
			t.Fatal("setup was possible from outside:", c)
		}
	}
	if c, _ := e.call("GET", "/api/audit", nil); c != 401 {
		t.Fatal("no login needed:", c)
	}
	if c, v := e.call("POST", "/api/setup", p); c != 200 {
		t.Fatal(c, v)
	}
	if c, _ := e.call("GET", "/api/audit", nil); c != 200 {
		t.Fatal(c)
	}
	if c, _ := e.call("POST", "/api/logout", nil, header("Origin", "http://evil.example")); c != 403 {
		t.Fatal("cross-site request accepted:", c)
	}

	watch := map[string]any{"name": "Redis", "mode": "watch", "port": 6379}
	outside := header("Host", "10.0.0.5:17880")
	if c, v := e.call("POST", "/api/projects", watch, outside); c != 403 || !strings.Contains(v["error"].(string), "allow_remote_changes") {
		t.Fatal("remote change accepted:", c, v)
	}
	if _, v := e.call("GET", "/api/session", nil, outside); v["can_change"] != false || v["authed"] != true {
		t.Fatal(v)
	}
	if c, v := e.call("POST", "/api/projects", watch); c != 200 || v["id"] != "redis" {
		t.Fatal(c, v)
	}
	if c, _ := e.call("POST", "/api/projects/redis/stop", nil); c != 400 {
		t.Fatal("a watched project must not be stoppable:", c)
	}
	e.cfg.Web.AllowRemoteChanges = true
	watch["name"] = "Redis 主库"
	if c, v := e.call("PUT", "/api/projects/redis", watch, outside); c != 200 {
		t.Fatal(c, v)
	}
	if c, v := e.call("POST", "/api/projects", map[string]any{"name": "x", "mode": "guard", "exe": filepath.Join(e.dir, "missing.exe")}); c != 400 || !strings.Contains(v["error"].(string), "找不到可执行文件") {
		t.Fatal(c, v)
	}
	if c, _ := e.call("GET", "/.gitkeep", nil); c != 404 {
		t.Fatal(c)
	}
	if c, _ := e.call("POST", "/api/password", map[string]string{"password": pw, "new": "another long one"}); c != 200 {
		t.Fatal(c)
	}
	if c, _ := e.call("GET", "/api/settings", nil); c != 200 {
		t.Fatal("changing the password should keep this browser logged in:", c)
	}
	e.call("POST", "/api/logout", nil)
	if c, _ := e.call("GET", "/api/settings", nil); c != 401 {
		t.Fatal("still logged in:", c)
	}
}

func TestStandaloneCopySettings(t *testing.T) {
	e := setup(t)
	if c, v := e.call("POST", "/api/setup", map[string]string{"password": pw}); c != 200 {
		t.Fatal(c, v)
	}
	exe := filepath.Join(e.dir, "site.exe")
	if err := os.WriteFile(exe, []byte("original"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := map[string]any{
		"name": "site", "exe": exe, "mode": "guard", "port": 8080, "args": []string{"--port={{port}}"},
		"update": map[string]any{"enabled": true, "slots": []int{8081, 8082}, "sync_exe": true},
	}
	if c, v := e.call("POST", "/api/projects", p); c != 200 {
		t.Fatal(c, v)
	}
	if c, v := e.call("GET", "/api/projects/site", nil); c != 200 || v["update"].(map[string]any)["sync_exe"] != true {
		t.Fatalf("sync setting missing: %d, %v", c, v)
	}
	for _, op := range []string{"sync-exe", "sync-current"} {
		path := "/api/projects/site/releases/unpublished/" + op
		body := map[string]any{"exe": exe, "pid": 1, "started": 1234}
		if c, _ := e.call("POST", path, body, header("Host", "10.0.0.5:17880")); c != 403 {
			t.Fatalf("%s without change permission: %d", op, c)
		}
		if c, _ := e.call("POST", path, body); c != 400 {
			t.Fatalf("%s accepted an unpublished version: %d", op, c)
		}
	}
	if data, err := os.ReadFile(exe); err != nil || string(data) != "original" {
		t.Fatal("saving the setting or rejecting a sync changed the original file")
	}
}

func TestNewWebsiteChecks(t *testing.T) {
	e := setup(t)
	if c, v := e.call("POST", "/api/setup", map[string]string{"password": pw}); c != 200 {
		t.Fatal(c, v)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Save only. No actual site, listener or process is needed.
	p := map[string]any{
		"name": "site", "exe": exe, "mode": "guard", "port": 8080,
		"args":   []string{"--port={{port}}"},
		"update": map[string]any{"enabled": true, "slots": []int{8081, 8082}},
	}
	check := func(method, path string, wantType, wantPath string, wantStatus int) {
		t.Helper()
		c, v := e.call(method, path, p)
		if c != 200 {
			t.Fatal(c, v)
		}
		c, v = e.call("GET", "/api/projects/site", nil)
		h, ok := v["health"].(map[string]any)
		if c != 200 || !ok || h["type"] != wantType || h["path"] != wantPath || h["status"] != float64(wantStatus) {
			t.Fatalf("saved health=%v, want %s %s %d", h, wantType, wantPath, wantStatus)
		}
	}
	check("POST", "/api/projects", "http", "/", 200)
	p["health"] = map[string]any{"type": "http", "path": "/ready", "status": 204}
	check("PUT", "/api/projects/site", "http", "/ready", 204)
	p["health"] = map[string]any{"type": "tcp"}
	check("PUT", "/api/projects/site", "tcp", "", 0)
	delete(p, "health")
	check("PUT", "/api/projects/site", "", "", 0)
}

func TestLogsAndEvents(t *testing.T) {
	e := setup(t)
	e.call("POST", "/api/setup", map[string]string{"password": pw})
	dir := filepath.Join(e.dir, "app logs")
	os.Mkdir(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.log"), []byte("INFO one\nERROR two\n"), 0o644)
	e.call("POST", "/api/projects", map[string]any{"name": "r", "mode": "watch", "port": 1, "logs": map[string]any{"files": []string{filepath.Join(dir, "*.log")}}})
	if _, v := e.call("GET", "/api/projects/r/logs?source=a.log", nil); len(v["lines"].([]any)) != 2 {
		t.Fatal(v)
	}
	if c, _ := e.call("GET", "/api/projects/r/logs?source=..%2f..%2fdata%2fpassword", nil); c != 400 {
		t.Fatal("path escaped:", c)
	}
	first := func(path string) string {
		r, err := e.http.Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b := make([]byte, 64<<10)
		n, _ := r.Body.Read(b)
		return string(b[:n])
	}
	if s := first("/api/projects/r/logs/stream?source=a.log&from=9"); !strings.Contains(s, `"ERROR two"`) || strings.Contains(s, "one") || !strings.Contains(s, "id: 19\n") {
		t.Fatal(s)
	}
	// A browser reconnecting keeps the first URL but says what it already has.
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/projects/r/logs/stream?source=a.log&from=0", nil)
	req.Header.Set("Last-Event-ID", "9")
	if r, err := e.http.Do(req); err != nil {
		t.Fatal(err)
	} else {
		b := make([]byte, 64<<10)
		n, _ := r.Body.Read(b)
		r.Body.Close()
		if s := string(b[:n]); !strings.Contains(s, `"ERROR two"`) || strings.Contains(s, "one") {
			t.Fatal("resumed from the start:", s)
		}
	}
	if s := first("/api/events"); !strings.Contains(s, `"id":"r"`) {
		t.Fatal(s)
	}
	if s := first("/api/projects/r/logs/download?source=a.log"); s != "INFO one\nERROR two\n" {
		t.Fatal(s)
	}
	// A quiet log should confirm the connection without sending a line
	// or changing the browser's last event ID.
	e.http.Timeout = 3 * time.Second
	if s := first("/api/projects/r/logs/stream?source=a.log&from=19"); s != ": ping\n\n" {
		t.Fatal("unexpected initial frame for a quiet log:", s)
	}
}

func TestAllowedAddresses(t *testing.T) {
	e := setup(t)
	os.WriteFile(filepath.Join(e.dir, "config.toml"), []byte("[web]\nallow_ips = [\"10.1.0.0/16\"]\n"), 0o644)
	c, err := config.Load(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.Web = c.Web
	for addr, want := range map[string]int{"10.1.2.3:5": 200, "10.2.0.1:5": 403, "127.0.0.1:5": 200} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d", addr, w.Code)
		}
	}
}
