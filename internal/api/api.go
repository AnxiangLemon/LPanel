// Package api serves the web interface and its JSON calls.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"lpanel/internal/auth"
	"lpanel/internal/config"
	"lpanel/internal/logs"
	"lpanel/internal/manager"
	"lpanel/internal/store"
)

type Server struct {
	M       *manager.Manager
	Auth    *auth.Auth
	Config  *config.Panel
	Files   fs.FS // built web interface
	Service bool  // running under the system's service manager
}

const cookieName = "lpanel_session"

type handler func(w http.ResponseWriter, r *http.Request) (any, error)

// Handler wires every route. Each one states whether it needs a login and
// whether it changes what the server runs.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	open := func(p string, h handler) { mux.Handle(p, s.json(h)) }
	user := func(p string, h handler) { mux.Handle(p, s.login(s.json(h))) }
	change := func(p string, h handler) { mux.Handle(p, s.login(s.mayChange(s.json(h)))) }

	open("GET /api/session", s.session)
	open("POST /api/setup", s.setup)
	open("POST /api/login", s.doLogin)
	user("POST /api/logout", s.logout)
	user("POST /api/password", s.password)
	user("GET /api/settings", s.settings)
	user("GET /api/audit", s.audit)
	user("POST /api/gate/restart", func(w http.ResponseWriter, r *http.Request) (any, error) { return nil, s.M.RestartGate(who(r)) })

	user("POST /api/projects/{id}/start", s.op(s.M.Start))
	user("POST /api/projects/{id}/stop", s.op(s.M.Stop))
	user("POST /api/projects/{id}/clear-failure", s.op(s.M.ClearFailure))
	user("POST /api/projects/{id}/restart", s.op(s.M.Restart))
	user("POST /api/projects/{id}/kill", s.kill(false))
	user("POST /api/projects/{id}/kill-old", s.kill(true))
	user("POST /api/projects/{id}/cancel", s.op(func(id string, _ store.Actor) error { return s.M.Cancel(id) }))
	user("GET /api/projects/{id}/history", func(_ http.ResponseWriter, r *http.Request) (any, error) { return s.M.History(r.PathValue("id")) })
	user("GET /api/projects/{id}/logs", s.logTail)
	user("GET /api/projects/{id}/logs/sources", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.M.LogSources(r.PathValue("id"))
	})
	user("GET /api/projects/{id}/logs/search", s.logSearch)
	mux.Handle("GET /api/projects/{id}/logs/stream", s.login(http.HandlerFunc(s.logStream)))
	mux.Handle("GET /api/projects/{id}/logs/download", s.login(http.HandlerFunc(s.logDownload)))
	mux.Handle("GET /api/events", s.login(http.HandlerFunc(s.events)))

	user("GET /api/projects/{id}/releases", func(_ http.ResponseWriter, r *http.Request) (any, error) { return s.M.Releases(r.PathValue("id")) })
	user("GET /api/projects/{id}/releases/{rid}/preflight", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.M.Preflight(r.PathValue("id"), r.PathValue("rid"))
	})
	// Choosing among versions already on the server runs nothing new.
	user("POST /api/projects/{id}/releases/{rid}/deploy", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.M.Deploy(r.PathValue("id"), who(r), r.PathValue("rid"))
	})

	change("GET /api/projects/{id}", s.project) // environment values may be secret
	change("POST /api/projects/{id}/resolve-port", s.resolvePort)
	change("POST /api/projects", s.save)
	change("PUT /api/projects/{id}", s.save)
	change("DELETE /api/projects/{id}", s.op(s.M.Remove))
	change("POST /api/projects/{id}/forget", s.op(s.M.Forget))
	change("POST /api/projects/{id}/releases", s.upload)
	change("POST /api/projects/{id}/releases/{rid}/sync-current", s.syncCurrent)
	change("POST /api/projects/{id}/releases/{rid}/sync-exe", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.M.RetryExeSync(r.PathValue("id"), who(r), r.PathValue("rid"))
	})
	change("DELETE /api/projects/{id}/releases/{rid}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return nil, s.M.DeleteRelease(r.PathValue("id"), who(r), r.PathValue("rid"))
	})

	mux.HandleFunc("/", s.static)

	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusForbidden, "请求来自其他网站，已拒绝")
	}))
	return s.guard(csrf.Handler(mux))
}

// guard applies to every request, static files included.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Config.Web.Allowed(remote(r)) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func remote(r *http.Request) netip.Addr {
	a, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return a.Addr().Unmap()
}

// local is true only for a browser on this machine. The address alone proves
// nothing: a reverse proxy or tunnel here makes every visitor look local.
func local(r *http.Request) bool {
	if !remote(r).IsLoopback() {
		return false
	}
	for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Real-Ip", "Forwarded", "Via"} {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

func (s *Server) canChange(r *http.Request) bool { return s.Config.Web.AllowRemoteChanges || local(r) }

func (s *Server) mayChange(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.canChange(r) {
			fail(w, http.StatusForbidden, "远程变更没有开启。请在服务器本机操作，或在 config.toml 中把 allow_remote_changes 改为 true 后重启面板")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func token(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func (s *Server) login(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.Auth.Valid(token(r)) {
			fail(w, http.StatusUnauthorized, "请先登录")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) json(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, err := h(w, r)
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if v == nil {
			v = struct{}{}
		}
		json.NewEncoder(w).Encode(v)
	})
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func read(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return errors.New("提交的内容无法识别")
	}
	return nil
}

func who(r *http.Request) store.Actor { return store.Actor{User: "admin", IP: remote(r).String()} }

func (s *Server) op(f func(string, store.Actor) error) handler {
	return func(_ http.ResponseWriter, r *http.Request) (any, error) { return nil, f(r.PathValue("id"), who(r)) }
}

func (s *Server) resolvePort(w http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		Token string `json:"token"`
	}
	if err := read(w, r, &input); err != nil {
		return nil, err
	}
	if input.Token == "" {
		return nil, errors.New("请先核对并确认占用端口的进程")
	}
	return nil, s.M.ResolvePort(r.PathValue("id"), who(r), input.Token)
}

func (s *Server) kill(old bool) handler {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		if r.ContentLength == 0 { // clients predating instance confirmation
			return nil, s.M.Kill(r.PathValue("id"), who(r), old)
		}
		var target manager.KillTarget
		if err := read(w, r, &target); err != nil {
			return nil, err
		}
		if target.PID <= 0 || target.Started <= 0 {
			return nil, errors.New("请确认要结束的进程号和启动时间")
		}
		return nil, s.M.KillIf(r.PathValue("id"), who(r), old, &target)
	}
}

func (s *Server) session(_ http.ResponseWriter, r *http.Request) (any, error) {
	v := map[string]any{"setup": s.Auth.NeedsSetup(), "local": local(r), "authed": false}
	if s.Auth.Valid(token(r)) {
		v["authed"], v["can_change"], v["version"] = true, s.canChange(r), s.M.Version
		v["platform"] = manager.HostPlatform()
	}
	return v, nil
}

type credentials struct {
	Password string `json:"password"`
	New      string `json:"new"`
}

// setup works once, and only from the server itself.
func (s *Server) setup(w http.ResponseWriter, r *http.Request) (any, error) {
	if !local(r) {
		return nil, errors.New("第一次设置密码只能在服务器本机进行，也可以在服务器上运行 LPanel passwd")
	}
	var c credentials
	if err := read(w, r, &c); err != nil {
		return nil, err
	}
	if err := s.Auth.Setup(c.Password); err != nil {
		return nil, err
	}
	s.M.Audit.Add(who(r), "", "设置管理员密码", nil, "")
	return nil, s.enter(w, r, c.Password)
}

func (s *Server) enter(w http.ResponseWriter, r *http.Request, password string) error {
	t, expires, err := s.Auth.Login(remote(r).String(), password)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: t, Path: "/", Expires: expires, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
	return nil
}

func (s *Server) doLogin(w http.ResponseWriter, r *http.Request) (any, error) {
	var c credentials
	if err := read(w, r, &c); err != nil {
		return nil, err
	}
	err := s.enter(w, r, c.Password)
	s.M.Audit.Add(who(r), "", "登录", err, "")
	return nil, err
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) (any, error) {
	s.Auth.Logout(token(r))
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
	return nil, nil
}

func (s *Server) password(w http.ResponseWriter, r *http.Request) (any, error) {
	var c credentials
	if err := read(w, r, &c); err != nil {
		return nil, err
	}
	err := s.Auth.Change(remote(r).String(), c.Password, c.New)
	s.M.Audit.Add(who(r), "", "修改密码", err, "")
	if err != nil {
		return nil, err
	}
	return nil, s.enter(w, r, c.New)
}

func (s *Server) settings(_ http.ResponseWriter, r *http.Request) (any, error) {
	c := s.Config
	return map[string]any{
		"listen": c.Web.Listen, "allow_remote_changes": c.Web.AllowRemoteChanges, "allow_ips": c.Web.AllowIPs,
		"session_hours": c.Web.SessionHours, "https": c.Web.TLSCert != "", "log_size_mb": c.Logs.MaxSizeMB,
		"log_keep": c.Logs.Keep, "log_total_mb": c.Logs.MaxTotalMB, "dir": s.M.Dir, "version": s.M.Version, "service": s.Service,
	}, nil
}

func (s *Server) audit(_ http.ResponseWriter, r *http.Request) (any, error) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if n <= 0 {
		n = 20
	}
	return s.M.Audit.Recent(r.URL.Query().Get("project"), min(n, 500)), nil
}

func (s *Server) project(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.M.Project(r.PathValue("id"))
}

func (s *Server) save(w http.ResponseWriter, r *http.Request) (any, error) {
	// Distinguish an omitted check from an explicit choice, including "off".
	var input struct {
		config.Project
		Health *config.Health `json:"health"`
	}
	if err := read(w, r, &input); err != nil {
		return nil, err
	}
	p := input.Project
	p.ID = r.PathValue("id")
	if input.Health != nil {
		p.Health = *input.Health
	} else if p.ID == "" && p.Mode != config.Watch && p.Update.Enabled {
		p.Health.Type = "http" // Normalize supplies GET / and expected status 200.
	}
	id, err := s.M.Put(p, who(r))
	return map[string]string{"id": id}, err
}

func (s *Server) syncCurrent(w http.ResponseWriter, r *http.Request) (any, error) {
	var input struct {
		Exe     string `json:"exe"`
		PID     int    `json:"pid"`
		Started int64  `json:"started"`
	}
	if err := read(w, r, &input); err != nil {
		return nil, err
	}
	return nil, s.M.SyncCurrentExe(r.PathValue("id"), who(r), r.PathValue("rid"), input.Exe, input.PID, input.Started)
}

func (s *Server) upload(_ http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	name := path.Base(strings.ReplaceAll(q.Get("name"), `\`, "/"))
	return s.M.UploadSized(r.PathValue("id"), who(r), r.Body, name, q.Get("label"), r.ContentLength)
}

func (s *Server) source(r *http.Request) (logs.Source, error) {
	list, err := s.M.LogSources(r.PathValue("id"))
	if err != nil {
		return logs.Source{}, err
	}
	src, ok := logs.Find(list, r.URL.Query().Get("source"))
	if !ok {
		return logs.Source{}, errors.New("找不到这个日志")
	}
	return src, nil
}

func (s *Server) logTail(_ http.ResponseWriter, r *http.Request) (any, error) {
	src, err := s.source(r)
	if err != nil {
		return nil, err
	}
	before := int64(-1)
	if v := r.URL.Query().Get("before"); v != "" {
		if before, err = strconv.ParseInt(v, 10, 64); err != nil || before < 0 {
			return nil, errors.New("位置无效")
		}
	}
	return src.Before(before)
}

func (s *Server) logSearch(_ http.ResponseWriter, r *http.Request) (any, error) {
	src, err := s.source(r)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	return src.Search(q.Get("q"), q.Get("level"), 1000)
}

func (s *Server) logDownload(w http.ResponseWriter, r *http.Request) {
	src, err := s.source(r)
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	f, err := src.Open()
	if err != nil {
		fail(w, http.StatusNotFound, "日志还没有内容")
		return
	}
	defer f.Close()
	name := r.PathValue("id") + "-" + path.Base(src.Name)
	if src.Name == logs.Console {
		name = r.PathValue("id") + "-console.log"
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	if st, err := f.Stat(); err == nil { // the file may grow while it is sent
		w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
		io.CopyN(w, f, st.Size())
	}
}

// stream prepares a server-sent event response. Sending nil writes a comment
// that only keeps the connection alive. A non-empty id is what the browser
// sends back as Last-Event-ID when it reconnects by itself.
func stream(w http.ResponseWriter) func(v any, id string) bool {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	return func(v any, id string) bool {
		frame := []byte(": ping\n\n")
		if v != nil {
			b, err := json.Marshal(v)
			if err != nil {
				return false
			}
			frame = nil
			if id != "" {
				frame = fmt.Appendf(frame, "id: %s\n", id)
			}
			frame = fmt.Appendf(frame, "data: %s\n\n", b)
		}
		rc.SetWriteDeadline(time.Now().Add(15 * time.Second)) // drop browsers that went away silently
		if _, err := w.Write(frame); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	changed, stop := s.M.Subscribe()
	defer stop()
	send, t := stream(w), token(r)
	canChange := s.canChange(r)
	ping := time.NewTicker(20 * time.Second) // proxies and mobile networks drop quiet connections
	defer ping.Stop()
	for {
		var v any
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
		case <-changed:
			snap := s.M.Snapshot()
			if !canChange {
				for _, project := range snap.Projects {
					if c := project.Conflict; c != nil {
						c.Token, c.Exe = "", ""
						c.Blocked = "查看完整路径和结束占用进程需要项目变更权限"
					}
				}
			}
			v = snap
		}
		if !s.Auth.Valid(t) || !send(v, "") {
			return
		}
		if v == nil {
			continue
		}
		select { // several changes at once become one
		case <-r.Context().Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (s *Server) logStream(w http.ResponseWriter, r *http.Request) {
	src, err := s.source(r)
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	from, _ := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
	// After a dropped connection the browser asks again with the URL it first
	// used; the last offset it received says where to go on without repeats.
	if last, err := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64); err == nil {
		from = last
	}
	send, t := stream(w), token(r)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for quiet := 0; ; quiet++ {
		c, err := src.After(max(from, 0))
		if err != nil {
			return
		}
		if len(c.Lines) > 0 || c.Reset || quiet >= 30 {
			if !s.Auth.Valid(t) || !send(c, strconv.FormatInt(c.End, 10)) {
				return
			}
			quiet = 0
		} else if quiet == 0 && !send(nil, "") {
			// Flush headers on the first quiet read so EventSource can open.
			return
		}
		if from = c.End; len(c.Lines) > 2000 {
			continue // catching up
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		fail(w, http.StatusNotFound, "接口不存在")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if _, err := fs.Stat(s.Files, name); err != nil || strings.HasPrefix(name, ".") {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(name, "assets/") { // file names contain a hash
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFileFS(w, r, s.Files, name)
}
