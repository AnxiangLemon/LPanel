package manager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"lpanel/internal/gate"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

// GateService starts and stops the gate when the system's service manager
// looks after it. Nil means the panel does so itself.
type GateService interface {
	Start() error
	Stop() error
}

// watchGate refreshes what is known about the gate and restarts it when it is
// needed but does not answer.
func (m *Manager) watchGate() {
	needed := false
	for _, u := range m.all() {
		u.mu.Lock()
		needed = needed || u.cfg.Update.Enabled && u.proc != nil || u.st.Old != nil
		u.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(m.ctx, 3*time.Second)
	defer cancel()
	st, err := m.gate.Status(ctx)
	if err != nil {
		m.setGate(nil)
		if needed && m.ctx.Err() == nil {
			go func() {
				if !m.gateMu.TryLock() {
					return // another attempt is under way
				}
				defer m.gateMu.Unlock()
				started, err := m.startGate(func() { m.log.Printf("流量入口没有响应，正在恢复") })
				if err != nil {
					m.log.Printf("流量入口：%v", err)
				} else if started {
					m.Audit.Add(store.System, "", "恢复流量入口", nil, "")
				}
			}()
		}
		return
	}
	m.setGate(&st)
	m.awaitGate(st.PID)
}

// awaitGate reacts to the gate exiting at once instead of at the next check,
// which shortens the time its ports are closed.
func (m *Manager) awaitGate(pid int) {
	if pid <= 0 || m.watched.Swap(int64(pid)) == int64(pid) {
		return
	}
	p, err := process.Observe(pid)
	if err != nil {
		m.watched.Store(0)
		return
	}
	go func() {
		select {
		case <-p.Done():
		case <-m.ctx.Done():
			return
		}
		m.watched.CompareAndSwap(int64(pid), 0)
		m.watchGate()
	}()
}

func (m *Manager) setGate(st *gate.Status) {
	m.mu.Lock()
	m.gateInfo = st
	units := m.units
	m.mu.Unlock()
	if st == nil {
		return
	}
	for _, u := range units {
		i := slices.IndexFunc(st.Routes, func(r gate.RouteStatus) bool { return r.ID == u.id })
		if i < 0 {
			continue
		}
		r := st.Routes[i]
		u.mu.Lock()
		u.oldLoad = gate.Load{}
		if u.st.Old != nil {
			for _, o := range r.Old {
				if o.Target == u.st.Old.target() {
					u.oldLoad = o
				}
			}
		}
		if u.routed && u.task == nil && u.st.Cur != nil && r.Target != u.st.Cur.target() {
			u.routed = false // route it again after the next check
		}
		u.mu.Unlock()
	}
}

func (m *Manager) gatePath() string {
	name := "LPanel-gate"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(m.Dir, "bin", name)
}

// ensureGate starts the gate from its own copy of the program, so upgrading
// the panel never has to touch a running gate.
func (m *Manager) ensureGate() error {
	m.gateMu.Lock()
	defer m.gateMu.Unlock()
	_, err := m.startGate(nil)
	return err
}

// startGate needs gateMu. It calls before only when the gate has to be
// started, and reports whether it was.
func (m *Manager) startGate(before func()) (bool, error) {
	ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
	defer cancel()
	if _, err := m.gate.Status(ctx); err == nil {
		return false, nil
	}
	if before != nil {
		before()
	}
	if err := InstallGate(m.gatePath()); err != nil {
		m.log.Printf("更新流量入口程序：%v", err)
	}
	var p *process.Proc
	var err error
	if m.service != nil {
		err = m.service.Start()
	} else {
		p, err = process.Start(process.Spec{Exe: m.gatePath(), Args: []string{"gate", "--dir", m.Dir}, Dir: m.Dir})
	}
	if err != nil {
		return true, fmt.Errorf("流量入口无法启动：%w", err)
	}
	for {
		if _, err = m.gate.Status(ctx); err == nil {
			return true, nil
		}
		if p != nil && p.Exited() {
			return true, fmt.Errorf("流量入口启动后退出，%s，原因见 logs/gate.log", p.ExitText())
		}
		select {
		case <-ctx.Done():
			return true, errors.New("流量入口没有响应，原因见 logs/gate.log")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// InstallGate copies the running program to the gate's own path. It fails
// harmlessly while a gate is running from there.
func InstallGate(to string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// Builds of different versions often have exactly the same size, and a
	// copied or unpacked file keeps its old time, so only the content tells.
	if same(self, to) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := to + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err == nil && rename(tmp, to) != nil {
		// Windows keeps the file of a running program locked.
		err = errors.New("流量入口正在运行，它的程序要在“设置”页重启流量入口后才会换成新版本")
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// same reports whether two files hold the same bytes.
func same(a, b string) bool {
	return sameContext(context.Background(), a, b)
}

func sameContext(ctx context.Context, a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	if sa, err := fa.Stat(); err != nil {
		return false
	} else if sb, err := fb.Stat(); err != nil || sa.Size() != sb.Size() {
		return false
	}
	ba, bb := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		if ctx.Err() != nil {
			return false
		}
		na, ea := io.ReadFull(fa, ba)
		nb, eb := io.ReadFull(fb, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false
		}
		if ea != nil || eb != nil { // both ended at the same place
			return errors.Is(ea, io.EOF) || errors.Is(ea, io.ErrUnexpectedEOF)
		}
	}
}

// RestartGate replaces a running gate, for example after upgrading the panel.
// Entry ports are closed for a moment.
func (m *Manager) RestartGate(who store.Actor) error {
	for _, u := range m.all() {
		u.mu.Lock()
		busy := u.cfg.Update.Enabled && u.update.switching() || u.retiring() || u.st.Next != nil
		u.mu.Unlock()
		if busy {
			return errors.New("有项目正在更新，请稍后再试")
		}
	}
	err := func() error {
		if m.service != nil {
			if err := m.service.Stop(); err != nil {
				return err
			}
		} else if err := m.gate.Shutdown(m.ctx); err != nil {
			return errors.New("流量入口没有响应")
		}
		for range 100 {
			if _, err := m.gate.Status(m.ctx); err != nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		return m.ensureGate()
	}()
	m.Audit.Add(who, "", "重启流量入口", err, "")
	m.watchGate()
	return err
}

func (m *Manager) setRoute(ctx context.Context, r gate.Route) error {
	r.Trust = m.Panel.Gate.TrustedProxies
	return m.gate.Set(ctx, r)
}

// Stop forwarding before freeing a backend's port. After a panel restart the
// saved project settings may refer to a different, not-yet-applied port.
func (u *unit) blockTraffic(ctx context.Context) error {
	u.mu.Lock()
	inst := u.st.Cur
	u.mu.Unlock()
	if inst == nil || inst.Slot < 0 {
		return nil
	}
	st, err := u.m.gate.Status(ctx)
	if err == nil {
		for _, r := range st.Routes {
			if r.ID != u.id || r.Target == "" {
				continue
			}
			if r.Error != "" {
				// An inactive entry must not come back pointing at a dead slot.
				err = u.m.gate.Delete(ctx, u.id)
			} else {
				r.Target = ""
				err = u.m.setRoute(ctx, r.Route)
			}
			break
		}
	}
	if err != nil {
		return fmt.Errorf("流量入口未能暂停转发：%w", err)
	}
	u.mu.Lock()
	u.routed = false
	u.mu.Unlock()
	return nil
}

// dropRoute frees the entry port after rolling updates were switched off.
func (m *Manager) dropRoute(ctx context.Context, id string) error {
	st, err := m.gate.Status(ctx)
	if err != nil || !slices.ContainsFunc(st.Routes, func(r gate.RouteStatus) bool { return r.ID == id }) {
		return nil // no gate, no route
	}
	if err := m.gate.Delete(ctx, id); err != nil {
		return fmt.Errorf("流量入口没有释放端口：%w", err)
	}
	return nil
}

func (m *Manager) routeTarget(ctx context.Context, id string) string {
	st, err := m.gate.Status(ctx)
	if err != nil {
		return ""
	}
	for _, r := range st.Routes {
		if r.ID == id {
			return r.Target
		}
	}
	return ""
}

// inflight counts requests still running on a replaced version. It reports
// false if the target might still be receiving new traffic.
func (m *Manager) inflight(id, target string) (int64, bool) {
	ctx, cancel := context.WithTimeout(m.ctx, 3*time.Second)
	defer cancel()
	st, err := m.gate.Status(ctx)
	if err != nil {
		return 0, false
	}
	for _, r := range st.Routes {
		if r.ID != id {
			continue
		}
		if r.Target == target {
			return 0, false
		}
		for _, o := range r.Old {
			if o.Target == target {
				return o.Inflight, true
			}
		}
	}
	return 0, true
}
