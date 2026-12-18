// Package gate is the fixed entry in front of projects that use rolling
// updates. It runs as its own process and switches backends in memory.
package gate

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lpanel/internal/store"
)

// Route sends everything that arrives on Listen to Target.
type Route struct {
	ID     string   `json:"id"`
	Listen string   `json:"listen"`
	Target string   `json:"target"` // empty answers 503
	Block  []string `json:"block"`
}

type Load struct {
	Target   string `json:"target"`
	Inflight int64  `json:"inflight"`
	Upgraded int64  `json:"upgraded"` // WebSocket and similar
}

type RouteStatus struct {
	Route
	Inflight int64  `json:"inflight"`
	Upgraded int64  `json:"upgraded"`
	Error    string `json:"error,omitempty"` // the entry port could not be opened
	Old      []Load `json:"old"`
}

type Status struct {
	Version string        `json:"version"`
	PID     int           `json:"pid"`
	Routes  []RouteStatus `json:"routes"`
}

const (
	probeHeader  = "X-LPanel-Probe"
	targetHeader = "X-LPanel-Target"
)

type backend struct {
	target   string
	proxy    *httputil.ReverseProxy
	tr       *http.Transport
	inflight atomic.Int64
	upgraded atomic.Int64
}

func (b *backend) load() Load { return Load{b.target, b.inflight.Load(), b.upgraded.Load()} }

type route struct {
	gate *Gate
	mu   sync.RWMutex
	conf Route
	cur  *backend
	old  []*backend
	srv  *http.Server
	err  string
}

// Gate owns all routes. Its state file is written before a change takes
// effect, so a restart always resumes what was last confirmed.
type Gate struct {
	version string
	path    string
	token   string
	log     *log.Logger

	mu     sync.Mutex
	routes map[string]*route
	done   chan struct{} // closed when the gate shuts down
	once   sync.Once
}

func New(dataDir, version string, lg *log.Logger) (*Gate, error) {
	token, err := loadToken(dataDir)
	if err != nil {
		return nil, err
	}
	g := &Gate{version: version, path: filepath.Join(dataDir, "gate-routes.json"), token: token, log: lg, routes: map[string]*route{}, done: make(chan struct{})}
	var saved []Route
	if err := store.ReadJSON(g.path, &saved); err != nil {
		return nil, fmt.Errorf("读取路由文件：%w", err)
	}
	for _, c := range saved {
		r := g.newRoute(c)
		g.routes[c.ID] = r
		if err := r.open(); err != nil {
			// After a crash the port may need a moment; keep trying.
			r.err = err.Error()
			lg.Printf("%s：%v，稍后重试", c.ID, err)
			go r.reopen()
		}
	}
	return g, nil
}

func (g *Gate) newRoute(c Route) *route {
	r := &route{gate: g, conf: c}
	if c.Target != "" {
		r.cur = newBackend(c.Target)
	}
	return r
}

func newBackend(target string) *backend {
	u := &url.URL{Scheme: "http", Host: target}
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     4 * time.Second, // below the 5 s after which common servers hang up
		DisableCompression:  true,
	}
	return &backend{target: target, tr: tr, proxy: &httputil.ReverseProxy{
		FlushInterval: -1, // pass streams on at once
		BufferPool:    buffers,
		Transport:     tr,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(u)
			r.Out.Host = r.In.Host
			r.SetXForwarded() // replaces whatever the client claimed
			r.Out.Header.Del(probeHeader)
			switch r.Out.Method {
			case "GET", "HEAD", "OPTIONS":
				if r.Out.ContentLength > 0 || r.Out.Body != nil && r.Out.Body != http.NoBody {
					break
				}
				// Go repeats such requests when a reused connection breaks. The
				// program may already have acted on the first one, so never repeat.
				r.Out.Body = emptyBody{}
				r.Out.ContentLength = -1
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if !errors.Is(err, context.Canceled) {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprintln(w, "服务没有响应，请稍后重试。")
			}
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}}
}

type emptyBody struct{}

func (emptyBody) Read([]byte) (int, error) { return 0, io.EOF }
func (emptyBody) Close() error             { return nil }

type pool struct{ sync.Pool }

func (p *pool) Get() []byte  { return *p.Pool.Get().(*[]byte) }
func (p *pool) Put(b []byte) { p.Pool.Put(&b) }

var buffers = &pool{sync.Pool{New: func() any { b := make([]byte, 32<<10); return &b }}}

func (r *route) open() error {
	lc := net.ListenConfig{Control: exclusive}
	l, err := lc.Listen(context.Background(), "tcp", r.conf.Listen)
	if err != nil {
		return err
	}
	r.srv = &http.Server{Handler: r, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: log.New(io.Discard, "", 0)}
	go r.srv.Serve(l)
	return nil
}

// reopen retries quickly at first: after a crash the port is usually free
// again within moments, and clients are refused until then.
func (r *route) reopen() {
	for delay := 50 * time.Millisecond; ; delay = min(delay*2, time.Second) {
		select {
		case <-r.gate.done:
			return
		case <-time.After(delay):
		}
		r.gate.mu.Lock()
		if r.gate.routes[r.conf.ID] != r || r.srv != nil {
			r.gate.mu.Unlock()
			return
		}
		err := r.open()
		if err == nil {
			r.err = ""
			r.gate.log.Printf("%s：已重新监听 %s", r.conf.ID, r.conf.Listen)
		}
		r.gate.mu.Unlock()
	}
}

// acquire counts the request under the same lock that switches backends, so a
// drain can never miss one.
func (r *route) acquire(upgrade bool) (*backend, *atomic.Int64) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.cur == nil {
		return nil, nil
	}
	n := &r.cur.inflight
	if upgrade {
		n = &r.cur.upgraded
	}
	n.Add(1)
	return r.cur, n
}

func (r *route) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	probe := r.gate.valid(req.Header.Get(probeHeader))
	if !probe && r.blocked(req.URL.Path) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	b, n := r.acquire(req.Header.Get("Upgrade") != "")
	if b == nil {
		w.Header().Set("Retry-After", "5")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintln(w, "服务暂时不可用，请稍后重试。")
		return
	}
	defer n.Add(-1)
	if probe {
		w.Header().Set(targetHeader, b.target)
	}
	b.proxy.ServeHTTP(w, req)
}

func (r *route) blocked(path string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	clean := strings.ToLower(pathClean(path))
	return slices.ContainsFunc(r.conf.Block, func(b string) bool {
		b = strings.ToLower(strings.TrimSuffix(b, "/"))
		return clean == b || strings.HasPrefix(clean, b+"/")
	})
}

// Set adds or changes a route. It returns once the change is on disk and new
// requests use it.
func (g *Gate) Set(c Route) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r, fresh := g.routes[c.ID], false
	if r == nil || r.conf.Listen != c.Listen {
		for id, o := range g.routes {
			if id != c.ID && o.conf.Listen == c.Listen {
				return fmt.Errorf("%s 已被项目 %s 使用", c.Listen, id)
			}
		}
		r, fresh = g.newRoute(c), true
	}
	if r.srv == nil {
		if err := r.open(); err != nil {
			return err
		}
		r.err = ""
	}
	if err := g.save(c, ""); err != nil {
		if fresh {
			r.srv.Close()
		}
		return fmt.Errorf("保存路由：%w", err)
	}
	if prev := g.routes[c.ID]; fresh && prev != nil {
		prev.close()
	}
	g.routes[c.ID] = r
	r.mu.Lock()
	defer r.mu.Unlock()
	before := r.conf.Target
	r.conf = c
	if r.cur == nil && c.Target != "" || r.cur != nil && r.cur.target != c.Target {
		next := r.take(c.Target)
		if r.cur != nil {
			r.old = append(r.old, r.cur)
		}
		r.cur = next
	}
	if before != c.Target || fresh {
		g.log.Printf("%s：%s → %s", c.ID, c.Listen, or(c.Target, "暂停"))
	}
	return nil
}

// take reuses a draining backend when traffic goes back to it.
func (r *route) take(target string) *backend {
	if target == "" {
		return nil
	}
	if i := slices.IndexFunc(r.old, func(b *backend) bool { return b.target == target }); i >= 0 {
		b := r.old[i]
		r.old = slices.Delete(r.old, i, i+1)
		return b
	}
	return newBackend(target)
}

func (r *route) close() {
	for _, b := range append([]*backend{r.cur}, r.old...) {
		if b != nil {
			b.tr.CloseIdleConnections()
		}
	}
	if r.srv != nil {
		go func(s *http.Server) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if s.Shutdown(ctx) != nil {
				s.Close()
			}
		}(r.srv)
	}
}

func (g *Gate) Delete(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := g.routes[id]
	if r == nil {
		return nil
	}
	if err := g.save(Route{}, id); err != nil {
		return err
	}
	delete(g.routes, id)
	r.close()
	g.log.Printf("%s：已停止监听 %s", id, r.conf.Listen)
	return nil
}

// save writes the current routes with one change applied.
func (g *Gate) save(put Route, del string) error {
	list := []Route{}
	for id, r := range g.routes {
		if id != put.ID && id != del {
			list = append(list, r.conf)
		}
	}
	if put.ID != "" {
		list = append(list, put)
	}
	slices.SortFunc(list, func(a, b Route) int { return strings.Compare(a.ID, b.ID) })
	return store.WriteJSON(g.path, list)
}

func (g *Gate) Status() Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := Status{Version: g.version, PID: os.Getpid(), Routes: []RouteStatus{}}
	for _, r := range g.routes {
		r.mu.Lock()
		rs := RouteStatus{Route: r.conf, Error: r.err, Old: []Load{}}
		if r.cur != nil {
			rs.Inflight, rs.Upgraded = r.cur.inflight.Load(), r.cur.upgraded.Load()
		}
		r.old = slices.DeleteFunc(r.old, func(b *backend) bool {
			l := b.load()
			if l.Inflight == 0 && l.Upgraded == 0 {
				b.tr.CloseIdleConnections() // let the old program see no open connection
				return true
			}
			return false
		})
		for _, b := range r.old {
			rs.Old = append(rs.Old, b.load())
		}
		r.mu.Unlock()
		s.Routes = append(s.Routes, rs)
	}
	slices.SortFunc(s.Routes, func(a, b RouteStatus) int { return strings.Compare(a.ID, b.ID) })
	return s
}

func (g *Gate) valid(token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(g.token)) == 1
}

// control serves the panel over the local socket.
func (g *Gate) control(stop func()) http.Handler {
	reply := func(w http.ResponseWriter, err error) {
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(g.Status()) })
	mux.HandleFunc("PUT /route", func(w http.ResponseWriter, r *http.Request) {
		var c Route
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil || c.ID == "" || c.Listen == "" {
			http.Error(w, "请求无效", http.StatusBadRequest)
			return
		}
		reply(w, g.Set(c))
	})
	mux.HandleFunc("DELETE /route/{id}", func(w http.ResponseWriter, r *http.Request) { reply(w, g.Delete(r.PathValue("id"))) })
	mux.HandleFunc("POST /shutdown", func(w http.ResponseWriter, r *http.Request) { go stop() })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.valid(r.Header.Get(probeHeader)) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// Serve handles control requests until ctx ends or the panel asks the gate to
// stop. Requests in progress then get a few seconds to finish.
func (g *Gate) Serve(ctx context.Context, dataDir string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	path := socketPath(dataDir)
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return errors.New("流量入口已在运行")
	}
	os.Remove(path) // left behind by a crash
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	os.Chmod(path, 0o600)
	srv := &http.Server{Handler: g.control(cancel), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		g.closeAll(3 * time.Second)
		srv.Close()
	}()
	if err := srv.Serve(l); ctx.Err() == nil {
		return err
	}
	return nil
}

func (g *Gate) closeAll(wait time.Duration) {
	g.once.Do(func() { close(g.done) })
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	g.mu.Lock()
	defer g.mu.Unlock()
	var wg sync.WaitGroup
	for _, r := range g.routes {
		if r.srv != nil {
			wg.Go(func() {
				if r.srv.Shutdown(ctx) != nil {
					r.srv.Close()
				}
			})
		}
	}
	wg.Wait()
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
