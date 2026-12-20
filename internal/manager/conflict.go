package manager

import (
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

// The browser confirms a server-side observation. A PID or port supplied
// by the client must never select an external process to terminate.
type ConflictView struct {
	Port    int    `json:"port"`
	PID     int    `json:"pid,omitempty"`
	Exe     string `json:"exe,omitempty"`
	Token   string `json:"token,omitempty"`
	Blocked string `json:"blocked,omitempty"`
}

type portConflict struct {
	port      int
	owner     process.Identity
	ancestors map[int]bool
	token     string
	blocked   string
}

func (c *portConflict) Error() string {
	if c.owner.PID <= 0 {
		return fmt.Sprintf("端口 %d 已被其他程序占用", c.port)
	}
	name := "未知程序"
	if c.owner.Exe != "" {
		name = filepath.Base(c.owner.Exe)
	}
	return fmt.Sprintf("端口 %d 已被 %s 占用，进程号 %d", c.port, name, c.owner.PID)
}

func portFree(port int) error {
	// Even if the OS cannot verify the owner, a busy port still prevents
	// startup. Do not treat a partial process listing as proof of ownership.
	if busy, _ := process.Listening(port); !busy {
		return nil
	}
	id, err := process.InspectListener(port)
	c := &portConflict{port: port, owner: id}
	if err == nil {
		c.ancestors, err = process.ListenerAncestors(id.PID)
	}
	if err != nil {
		c.blocked = err.Error()
	}
	return c
}

func (c *portConflict) renew() {
	if c.blocked == "" {
		c.token = rand.Text()
	}
}

// Keep a confirmation valid across automatic retries of the same instance.
func (u *unit) rememberConflict(c *portConflict) {
	if old := u.conflict; old != nil && old.port == c.port && old.owner == c.owner && old.blocked == c.blocked {
		c.token = old.token
	} else {
		c.renew()
	}
	u.conflict = c
}

// Called without a unit lock, both when building the view and at confirmation.
func (m *Manager) listenerProtection(c *portConflict, ancestors map[int]bool) string {
	port, pid, exe := c.port, c.owner.PID, c.owner.Exe
	if pid <= 1 || pid == os.Getpid() || !filepath.IsAbs(exe) {
		return "无法安全结束该进程"
	}
	related := func(root int) bool { return root > 0 && (root == pid || ancestors[root]) }
	if related(int(m.watched.Load())) || strings.EqualFold(filepath.Clean(exe), m.gatePath()) {
		return "该端口由面板的流量入口监听，请检查入口设置"
	}
	for _, other := range m.all() {
		other.mu.Lock()
		cfg := other.cfg
		protected := other.proc != nil && related(other.proc.PID) || cfg.Mode == config.Watch && cfg.Port == port
		if prev := other.previous; prev != nil && other.awaitingChild() && related(prev.proc.PID) {
			protected = true
		}
		for _, inst := range []*instance{other.st.Cur, other.st.Old, other.st.Next} {
			if inst != nil && (related(inst.PID) || inst.Port == port) {
				protected = true
			}
		}
		other.mu.Unlock()
		if protected {
			return fmt.Sprintf("该进程或端口已关联项目“%s”，请先检查该项目", cfg.Name)
		}
	}
	return ""
}

func (m *Manager) terminateConflict(c *portConflict) error {
	// Do not let a concurrent edit register this listener between the
	// protection check and termination. Never take saving under a unit lock.
	m.saving.Lock()
	defer m.saving.Unlock()
	ancestors, err := process.ListenerAncestors(c.owner.PID)
	if err != nil {
		return fmt.Errorf("原占用进程可能已退出，请重新核对端口 %d：%w", c.port, err)
	}
	// A launcher can exit while the confirmation is open. Both snapshots
	// may veto a termination, neither can prove which process to terminate.
	maps.Copy(ancestors, c.ancestors)
	if reason := m.listenerProtection(c, ancestors); reason != "" {
		return errors.New(reason)
	}
	if m.ctx.Err() != nil {
		return errors.New("面板正在关闭，操作已取消")
	}
	return process.TerminateListener(c.port, c.owner)
}

// ResolvePort reserves the project until the single confirmed listener exits
// and the project enters its usual startup path. Automatic retries never call it.
func (m *Manager) ResolvePort(id string, who store.Actor, token string) error {
	u, err := m.find(id)
	if err != nil {
		return err
	}
	u.mu.Lock()
	c := u.conflict
	if c == nil || token == "" || token != c.token || c.blocked != "" ||
		u.phase != Failed && u.phase != Backoff || u.proc != nil || u.awaitingChild() ||
		u.cfg.Mode == config.Watch || !u.usesPort(c.port) || m.ctx.Err() != nil {
		u.mu.Unlock()
		return errors.New("端口占用或项目状态已变化，请重新确认")
	}
	t, err := u.begin("结束端口占用", who)
	if err != nil {
		u.mu.Unlock()
		return err
	}
	// Pause supervision durably before taking an irreversible action. If it
	// fails or the panel exits, a new listener must never be killed on retry.
	if err := u.want(wantStopped); err != nil {
		u.abandon(t)
		u.mu.Unlock()
		return err
	}
	u.unschedule()
	u.phase, u.reason, u.conflict = Resolving, "", nil
	u.mu.Unlock()
	m.Changed()

	err = m.terminateConflict(c)
	u.audit(who, t.name, err, fmt.Sprintf("端口 %d，PID %d，%s", c.port, c.owner.PID, filepath.Base(c.owner.Exe)))
	if err == nil {
		err = waitPortFree(c.port)
	}
	var current error
	if err != nil {
		current = portFree(c.port)
	}
	u.mu.Lock()
	defer m.Changed()
	defer u.mu.Unlock()
	u.abandon(t)
	u.stopped()
	if err != nil {
		if next, ok := errors.AsType[*portConflict](current); ok {
			u.rememberConflict(next)
			u.conflicts, u.phase, u.reason = 1, Failed, next.Error()
		}
		return err
	}
	if m.ctx.Err() != nil {
		return errors.New("面板正在关闭，端口已释放，项目尚未启动")
	}
	if err := u.startLocked(who); err != nil {
		return fmt.Errorf("端口已释放，但项目未能启动：%w", err)
	}
	return nil
}

func (u *unit) usesPort(port int) bool {
	if port <= 0 {
		return false
	}
	if port == u.cfg.Port {
		return true
	}
	return u.cfg.Update.Enabled && u.cfg.Update.Slots[u.st.Slot&1] == port
}

func waitPortFree(port int) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		if busy, _ := process.Listening(port); !busy {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("已结束确认的进程，但端口 %d 仍被占用，请重新检查", port)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
