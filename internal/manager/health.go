package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/gate"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

type HealthView struct {
	Status  string `json:"status"` // "", ok, bad
	Message string `json:"message,omitempty"`
	Since   int64  `json:"since,omitempty"`
	LastOK  int64  `json:"last_ok,omitempty"`
}

func (h *HealthView) set(err error) (changed bool) {
	now := time.Now().UnixMilli()
	status, msg := "ok", ""
	if err != nil {
		status, msg = "bad", err.Error()
	} else {
		h.LastOK = now
	}
	changed = h.Status != status || h.Message != msg
	if h.Status != status {
		h.Since = now
	}
	h.Status, h.Message = status, msg
	return changed
}

var checker = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// probe runs the project's check once. mark is group 1 of the body rule.
func probe(ctx context.Context, cfg *config.Project, vars map[string]string) (mark string, err error) {
	h := cfg.Health
	addr := h.Addr
	if addr == "" {
		addr = "127.0.0.1:{{port}}"
	}
	addr = config.Expand(addr, vars)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(max(h.Timeout, 1))*time.Second)
	defer cancel()
	if h.Type != "http" {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err != nil {
			return "", errors.New("端口无法连接")
		}
		c.Close()
		return "", nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr+h.Path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "LPanel health check")
	resp, err := checker.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("请求超时")
		}
		return "", errors.New("请求失败，" + short(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", errors.New("响应中断")
	}
	return match(cfg, vars, resp.StatusCode, body)
}

func match(cfg *config.Project, vars map[string]string, status int, body []byte) (string, error) {
	if status != cfg.Health.Status {
		return "", fmt.Errorf("返回状态码 %d，应为 %d", status, cfg.Health.Status)
	}
	re, err := cfg.BodyRe(vars)
	if err != nil || re == nil {
		return "", err
	}
	m := re.FindSubmatch([]byte(strings.TrimSpace(string(body))))
	if m == nil {
		return "", errors.New("响应内容不符合规则")
	}
	if len(m) > 1 {
		return string(m[1]), nil
	}
	return "", nil
}

var errMark = errors.New("新旧两版的标识不一致，可能连接了不同的数据库")

// verify checks that inst itself answers, not some other program on its port,
// and that it works on the same data as before.
func verify(ctx context.Context, cfg *config.Project, p *process.Proc, inst *instance, saved string) (string, error) {
	if inst.Slot < 0 && cfg.Health.Type == "" {
		// Direct workers can have neither a listening port nor an HTTP server.
		// ready also watches p.Done between consecutive checks.
		return "", nil
	}
	mark, err := probe(ctx, cfg, inst.vars())
	if err != nil {
		return "", err
	}
	if inst.Port > 0 && !process.Owns(p.PID, inst.Port) {
		return "", fmt.Errorf("端口 %d 由其他程序监听", inst.Port)
	}
	if saved != "" && mark != saved {
		return mark, errMark
	}
	return mark, nil
}

// tick runs once a second.
func (u *unit) tick(now time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if prev := u.previous; prev != nil && !u.removed && u.proc == nil && u.task == nil {
		if u.followListener() {
			if prev.stopping {
				// A stop arrived while the child still had no listening socket.
				if t, err := u.begin("停止", store.System); err == nil {
					u.startStopping(t)
				}
			}
			u.m.Changed()
		} else if now.After(prev.until) || !prev.proc.HasLiveChildren() {
			u.previous = nil
			u.m.Changed()
		}
	}
	watch := u.cfg.Mode == config.Watch
	if watch && u.proc == nil && u.cfg.Port > 0 && now.After(u.nextFind) {
		u.nextFind = now.Add(30 * time.Second)
		go u.find(u.cfg.Port)
	}
	if watch && u.proc != nil && u.proc.Exited() {
		u.proc, u.nextFind = nil, time.Time{}
		u.usage.reset()
	}
	if !watch && u.proc != nil && u.failures > 0 && time.Since(u.proc.StartedAt) > stableAfter {
		u.failures = 0
	}
	if u.st.Restarting != nil || u.checking || now.Before(u.nextCheck) {
		return
	}
	if watch {
		cfg := u.cfg
		u.checking, u.nextCheck = true, now.Add(time.Duration(max(cfg.Health.Interval, 10))*time.Second)
		go u.checkWatched(cfg)
		return
	}
	needRoute := u.st.Cur != nil && u.st.Cur.Slot >= 0 && !u.routed && !u.overdue && u.phase == Running && u.st.Desired == wantRunning
	if u.proc == nil || u.proc.Exited() || u.run.Health.Type == "" && !needRoute {
		return
	}
	every := time.Duration(u.run.Health.Interval) * time.Second
	if needRoute {
		every = time.Second
	}
	u.checking, u.nextCheck = true, now.Add(every)
	go u.check(u.proc, u.st.Cur, u.run, u.st.Saved, needRoute)
}

func (u *unit) check(p *process.Proc, inst *instance, cfg config.Project, saved string, needRoute bool) {
	var mark string
	var err error
	if inst.Slot >= 0 {
		mark, err = verify(u.m.ctx, &cfg, p, inst, saved)
	} else {
		mark, err = probe(u.m.ctx, &cfg, inst.vars())
	}
	u.mu.Lock()
	u.checking = false
	if u.proc != p || p.Exited() || saved != u.st.Saved || u.st.Restarting != nil {
		u.mu.Unlock()
		return
	}
	if err != nil && needRoute && time.Since(p.StartedAt) < 10*time.Second && !errors.Is(err, errMark) {
		u.mu.Unlock() // still booting, not worth an alarm
		return
	}
	if cfg.Health.Type != "" || err != nil {
		if u.health.set(err) {
			defer u.m.Changed()
		}
	}
	if err != nil {
		u.mu.Unlock()
		return
	}
	if mark != "" && u.st.Saved == "" && !inst.MarkCleared {
		u.st.Saved = mark
		u.save()
	}
	if !needRoute || u.task != nil || u.routed || u.overdue || u.st.Desired != wantRunning {
		u.mu.Unlock()
		return
	}
	t, berr := u.begin("接入流量", store.System)
	if berr != nil {
		u.mu.Unlock()
		return
	}
	t.quiet, t.can = true, true
	u.mu.Unlock()
	err = u.m.setRoute(t.ctx, gate.Route{ID: cfg.ID, Listen: cfg.Listen(), Target: inst.target(), Block: cfg.Update.Block})
	u.mu.Lock()
	if err == nil && u.proc == p {
		u.routed = true
		u.recordDeployment(inst, p.StartedAt)
		u.syncOnFirstRoute()
	} else if err != nil {
		u.health.set(fmt.Errorf("流量入口没有响应，%s", short(err)))
	}
	u.mu.Unlock()
	u.finish(t, err)
}

func (u *unit) checkWatched(cfg config.Project) {
	var err error
	if cfg.Port > 0 || cfg.Health.Addr != "" {
		_, err = probe(u.m.ctx, &cfg, map[string]string{"port": fmt.Sprint(cfg.Port)})
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.checking = false
	if u.cfg.Mode != config.Watch {
		return
	}
	changed := u.health.set(err)
	phase := Online
	if err != nil && u.proc == nil {
		phase = Offline
	}
	if u.phase != phase || changed {
		u.phase = phase
		u.m.Changed()
	}
}

// find looks up the program behind a watched port. Nothing found is normal
// when the panel lacks the rights to see it.
func (u *unit) find(port int) {
	_, who := process.Listening(port)
	if len(who) == 0 {
		return
	}
	p, err := process.Observe(who[0].PID)
	if err != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cfg.Mode == config.Watch && u.cfg.Port == port && u.proc == nil {
		u.proc = p
		u.m.Changed()
	}
}
