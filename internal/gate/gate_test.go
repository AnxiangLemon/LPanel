package gate

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fixture struct {
	dir    string
	client *Client
	stop   func()
}

func startGate(t *testing.T, dir string) *fixture {
	t.Helper()
	g, err := New(dir, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- g.Serve(ctx, dir) }()
	c, err := NewClient(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if _, err = c.Status(ctx); err == nil {
			break
		}
		if i == 100 {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			for _, r := range g.routes { // what the process exit would do
				if r.srv != nil {
					r.srv.Close()
				}
			}
		})
	}
	t.Cleanup(stop)
	return &fixture{dir, c, stop}
}

func TestGateVersion(t *testing.T) {
	f := startGate(t, t.TempDir())
	st, err := f.client.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n, exact := st.Revision(); !exact || n != Version || st.Version != fmt.Sprintf("gate-%d", Version) {
		t.Fatalf("reported %q, want gate revision %d", st.Version, Version)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func app(name string, h http.HandlerFunc) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-App", name)
		if h != nil {
			h(w, r)
			return
		}
		io.Copy(w, r.Body)
	}))
}

func addr(s *httptest.Server) string { return s.Listener.Addr().String() }

func TestSwitchUnderLoad(t *testing.T) {
	f, ctx := startGate(t, t.TempDir()), context.Background()
	port := freePort(t)
	listen := "127.0.0.1:" + strconv.Itoa(port)
	a, b := app("a", nil), app("b", nil)
	defer a.Close()
	defer b.Close()
	set := func(s *httptest.Server) {
		if err := f.client.Set(ctx, Route{ID: "x", Listen: listen, Target: addr(s)}); err != nil {
			t.Error(err)
		}
	}
	set(a)
	var bad, ok atomic.Int64
	seen := sync.Map{}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := &http.Client{Transport: &http.Transport{}}
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				want := fmt.Sprint(w, "-", i)
				r, err := c.Post("http://"+listen+"/", "text/plain", strings.NewReader(want))
				if err != nil {
					bad.Add(1)
					continue
				}
				got, _ := io.ReadAll(r.Body)
				r.Body.Close()
				if r.StatusCode != 200 || string(got) != want {
					bad.Add(1)
				} else {
					ok.Add(1)
					seen.Store(r.Header.Get("X-App"), true)
				}
			}
		}()
	}
	for i := range 40 {
		time.Sleep(15 * time.Millisecond)
		set([]*httptest.Server{a, b}[i%2])
	}
	close(stop)
	wg.Wait()
	_, sawA := seen.Load("a")
	_, sawB := seen.Load("b")
	if bad.Load() != 0 || ok.Load() < 100 || !sawA || !sawB {
		t.Fatalf("ok=%d bad=%d a=%v b=%v", ok.Load(), bad.Load(), sawA, sawB)
	}
}

func TestDrainAndUpgrade(t *testing.T) {
	f, ctx := startGate(t, t.TempDir()), context.Background()
	listen := "127.0.0.1:" + strconv.Itoa(freePort(t))
	release := make(chan struct{})
	old := app("old", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			c, rw, _ := w.(http.Hijacker).Hijack()
			defer c.Close()
			rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: x\r\nConnection: Upgrade\r\n\r\n")
			rw.Flush()
			l, _ := rw.ReadString('\n')
			rw.WriteString("echo " + l)
			rw.Flush()
			rw.ReadString('\n')
			return
		}
		<-release
		io.WriteString(w, "slow")
	})
	next := app("new", nil)
	defer next.Close()
	f.client.Set(ctx, Route{ID: "x", Listen: listen, Target: addr(old)})

	slow := make(chan string, 1)
	go func() {
		r, err := http.Get("http://" + listen + "/slow")
		if err != nil {
			slow <- err.Error()
			return
		}
		b, _ := io.ReadAll(r.Body)
		slow <- string(b) + " " + r.Header.Get("X-App")
	}()
	ws, err := net.Dial("tcp", listen)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	fmt.Fprint(ws, "GET /ws HTTP/1.1\r\nHost: h\r\nConnection: Upgrade\r\nUpgrade: x\r\n\r\n")
	br := bufio.NewReader(ws)
	if _, err := http.ReadResponse(br, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	f.client.Set(ctx, Route{ID: "x", Listen: listen, Target: addr(next)})
	st, _ := f.client.Status(ctx)
	if len(st.Routes[0].Old) != 1 || st.Routes[0].Old[0].Inflight != 1 || st.Routes[0].Old[0].Upgraded != 1 {
		t.Fatalf("%+v", st)
	}
	fmt.Fprint(ws, "hi\n")
	if l, _ := br.ReadString('\n'); l != "echo hi\n" {
		t.Fatalf("existing connection broken by the switch: %q", l)
	}
	close(release)
	if s := <-slow; s != "slow old" {
		t.Fatal(s)
	}
	ws.Close()
	old.CloseClientConnections()
	old.Close()
	time.Sleep(100 * time.Millisecond)
	if st, _ = f.client.Status(ctx); len(st.Routes[0].Old) != 0 {
		t.Fatalf("old backend not released: %+v", st.Routes[0].Old)
	}
}

// After a crash the gate must route exactly as last confirmed, without the panel.
func TestRestoreAfterRestart(t *testing.T) {
	dir, ctx := t.TempDir(), context.Background()
	f := startGate(t, dir)
	port := freePort(t)
	s := app("a", nil)
	defer s.Close()
	if err := f.client.Set(ctx, Route{ID: "x", Listen: "127.0.0.1:" + strconv.Itoa(port), Target: addr(s), Block: []string{"/_in/ready"}}); err != nil {
		t.Fatal(err)
	}
	f.stop()
	// A crashed process leaves its socket file behind.
	os.WriteFile(filepath.Join(dir, "gate.sock"), nil, 0o600)
	f = startGate(t, dir)
	target, code, _, err := f.client.Probe(ctx, port, "/_in/ready")
	if err != nil || code != 200 || target != addr(s) {
		t.Fatal(target, code, err)
	}
	for _, p := range []string{"/_in/ready", "/_in//ready", "/_IN/ready/", "/x/../_in/ready"} {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d", port), nil)
		req.URL.Opaque = p
		r, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("%s reached the program: %d", p, r.StatusCode)
		}
	}
}

func TestErrors(t *testing.T) {
	f, ctx := startGate(t, t.TempDir()), context.Background()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	defer l.Close()
	if err := f.client.Set(ctx, Route{ID: "x", Listen: l.Addr().String(), Target: "127.0.0.1:1"}); err == nil {
		t.Fatal("a busy port must be refused")
	}
	port := freePort(t)
	listen := "127.0.0.1:" + strconv.Itoa(port)
	f.client.Set(ctx, Route{ID: "x", Listen: listen})
	if _, code, _, _ := f.client.Probe(ctx, port, "/"); code != 503 {
		t.Fatal("no backend:", code)
	}
	if err := f.client.Set(ctx, Route{ID: "y", Listen: listen}); err == nil {
		t.Fatal("two projects must not share an entry")
	}
	if err := f.client.Delete(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if c, err := net.Dial("tcp", listen); err == nil {
		c.Close()
		t.Fatal("port still open after delete")
	}
	bad := *f.client
	bad.token = "nope"
	if _, err := bad.Status(ctx); err == nil {
		t.Fatal("control must need the token")
	}
}

// A request whose outcome is unknown must reach the program only once, and the
// client address must be the real one.
func TestNoRepeatAndForwardedFor(t *testing.T) {
	f, ctx := startGate(t, t.TempDir()), context.Background()
	listen := "127.0.0.1:" + strconv.Itoa(freePort(t))
	var hits atomic.Int64
	var xff atomic.Value
	s := app("a", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/die" {
			hits.Add(1)
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		xff.Store(r.Header.Get("X-Forwarded-For") + "|" + r.Host + "|" + r.Header.Get("Transfer-Encoding") + strings.Join(r.TransferEncoding, ""))
	})
	defer s.Close()
	f.client.Set(ctx, Route{ID: "x", Listen: listen, Target: addr(s)})
	req, _ := http.NewRequest("GET", "http://"+listen+"/", nil)
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Host = "example.test"
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != 200 {
		t.Fatal(err)
	}
	if xff.Load() != "127.0.0.1|example.test|" {
		t.Fatal(xff.Load())
	}
	r, err := http.Get("http://" + listen + "/die") // reuses the backend connection
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode != 502 || hits.Load() != 1 {
		t.Fatalf("status %d, program saw the request %d times", r.StatusCode, hits.Load())
	}
}

// Behind a trusted proxy such as Nginx the program must see the visitor, not
// the proxy; anyone else must not be able to choose those headers.
func TestTrustedProxy(t *testing.T) {
	f, ctx := startGate(t, t.TempDir()), context.Background()
	listen := "127.0.0.1:" + strconv.Itoa(freePort(t))
	var seen atomic.Value
	s := app("a", func(w http.ResponseWriter, r *http.Request) {
		h := r.Header
		seen.Store(strings.Join([]string{h.Get("X-Forwarded-For"), h.Get("X-Forwarded-Proto"), h.Get("X-Forwarded-Host"), h.Get("Forwarded")}, "|"))
	})
	defer s.Close()
	send := func() string {
		t.Helper()
		req, _ := http.NewRequest("GET", "http://"+listen+"/", nil)
		req.Host = "inner.test"
		req.Header.Set("X-Forwarded-For", "1.2.3.4")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "example.test")
		req.Header.Set("Forwarded", "for=1.2.3.4;proto=https")
		r, err := http.DefaultClient.Do(req)
		if err != nil || r.StatusCode != 200 {
			t.Fatal(err)
		}
		r.Body.Close()
		return seen.Load().(string)
	}
	route := Route{ID: "x", Listen: listen, Target: addr(s), Trust: []string{"10.0.0.0/8", "127.0.0.1"}}
	if err := f.client.Set(ctx, route); err != nil {
		t.Fatal(err)
	}
	if got := send(); got != "1.2.3.4, 127.0.0.1|https|example.test|for=1.2.3.4;proto=https" {
		t.Fatal("trusted proxy:", got)
	}
	route.Trust = []string{"10.0.0.0/8"}
	if err := f.client.Set(ctx, route); err != nil {
		t.Fatal(err)
	}
	if got := send(); got != "127.0.0.1|http|inner.test|" {
		t.Fatal("untrusted source:", got)
	}
	route.Trust = []string{"nginx"}
	if err := f.client.Set(ctx, route); err == nil {
		t.Fatal("an invalid address must be refused")
	}
	if got := send(); got != "127.0.0.1|http|inner.test|" {
		t.Fatal("a refused change must keep the old trust:", got)
	}
}
