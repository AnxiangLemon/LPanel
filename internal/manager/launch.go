package manager

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/gate"
	"lpanel/internal/process"
)

// launch starts the program on the right port. Traffic is let in later, once
// the health check has confirmed who is answering.
func (u *unit) launch(t *task) error {
	return u.launchVersion(t, "")
}

// A candidate runs with the saved project settings but becomes the selected
// release only after it has passed the deployment checks.
func (u *unit) launchVersion(t *task, candidate string) error {
	u.mu.Lock()
	// A restart may have just stopped a launcher whose child is booting.
	if u.awaitingChild() {
		u.mu.Unlock()
		return errChildPending
	}
	cfg, release, deploying := u.cfg, u.selectedRelease(), u.st.Restarting != nil
	u.mu.Unlock()
	if t.ctx.Err() != nil {
		return errCancelled
	}
	if !deploying {
		if err := u.waitFor(t, cfg.WaitFor); err != nil {
			return err
		}
	}
	slot, port, exe := -1, cfg.Port, cfg.Exe
	if candidate != "" {
		release = candidate
	} else if cfg.Update.Enabled {
		rel, err := u.ensureRelease(cfg)
		if err != nil {
			return err
		}
		release = rel.ID
	} else if release != "" {
		if err := u.checkRestart(cfg, release); err != nil {
			return err
		}
	}
	if release != "" {
		exe = u.exeIn(cfg, release)
	}
	if cfg.Update.Enabled {
		u.mu.Lock()
		slot = u.st.Slot & 1
		u.mu.Unlock()
		port = cfg.Update.Slots[slot]
		if err := u.m.ensureGate(); err != nil {
			return err
		}
		if err := u.m.setRoute(t.ctx, gate.Route{ID: cfg.ID, Listen: cfg.Listen(), Block: cfg.Update.Block}); err != nil {
			return fmt.Errorf("流量入口无法使用端口 %d：%w", cfg.Port, occupied(cfg.Port, err))
		}
	} else if err := u.m.dropRoute(t.ctx, cfg.ID); err != nil {
		return err
	}
	if t.ctx.Err() != nil {
		return errCancelled
	}
	p, inst, err := u.spawn(cfg, exe, slot, port, release)
	if err != nil {
		if _, ok := errors.AsType[*portConflict](err); ok && !deploying {
			u.mu.Lock()
			defer u.mu.Unlock()
			// A launcher can exit before its child opens the listening socket.
			if u.followListener() {
				return nil
			}
		}
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.proc, u.run, u.st.Cur, u.st.Slot = p, cfg, inst, max(slot, 0)
	u.previous, u.conflict, u.conflicts = nil, nil, 0
	u.phase, u.reason, u.overdue, u.routed = Running, "", false, false
	u.health, u.nextCheck = HealthView{}, time.Time{}
	inst.Selected = candidate != "" && candidate != u.selectedRelease()
	go u.watch(p)
	if err := u.save(); err != nil {
		// Without a record the next panel could not recognise it.
		p.Kill()
		return err
	}
	return nil
}

// occupied explains a failed bind by naming who holds the port.
func occupied(port int, fallback error) error {
	if err := portFree(port); err != nil {
		return err
	}
	return fallback
}

func (u *unit) waitFor(t *task, addrs []string) error {
	for _, a := range addrs {
		for first := true; ; first = false {
			c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(t.ctx, "tcp", a)
			if err == nil {
				c.Close()
				break
			}
			if first {
				u.mu.Lock()
				u.phase, u.reason, t.can = Waiting, "正在等待 "+a, true
				u.mu.Unlock()
				u.m.Changed()
			}
			select {
			case <-t.ctx.Done():
				return errCancelled
			case <-time.After(time.Second):
			}
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	t.can = false
	if t.ctx.Err() != nil {
		return errCancelled
	}
	u.phase, u.reason = Starting, ""
	return nil
}

func launchSpec(cfg config.Project, exe string) (process.Spec, error) {
	s := process.Spec{Exe: exe, Dir: cfg.Workdir, User: cfg.Linux.User, Group: cfg.Linux.Group}
	if cfg.Update.Enabled || exe != cfg.Exe || cfg.Linux.User != "" {
		if err := checkInterpreter(&s); err != nil {
			return s, err
		}
	}
	if cfg.Update.Enabled || exe != cfg.Exe {
		for _, name := range cfg.Update.RequiredFiles {
			s.ReadFiles = append(s.ReadFiles, filepath.Join(filepath.Dir(exe), name))
		}
	}
	return s, nil
}

func checkLaunchAccess(cfg config.Project, exe string) error {
	s, err := launchSpec(cfg, exe)
	if err != nil {
		return err
	}
	return s.CheckAccess()
}

// spawn starts one copy of the program with its placeholders filled in.
func (u *unit) spawn(cfg config.Project, exe string, slot, port int, release string) (*process.Proc, *instance, error) {
	if port > 0 {
		if err := portFree(port); err != nil {
			return nil, nil, err
		}
	}
	id := make([]byte, 16)
	rand.Read(id)
	inst := &instance{Port: port, Slot: slot, DeployID: hex.EncodeToString(id), Release: release, Dir: filepath.Dir(exe), StopMethod: cfg.Stop.Method, Linux: cfg.Linux}
	vars := inst.vars()
	u.mu.Lock()
	vars["saved"] = u.st.Saved
	u.mu.Unlock()
	args := cfg.Args
	if vars["saved"] != "" {
		args = append(args[:len(args):len(args)], cfg.ArgsIfSaved...)
	}
	s, err := launchSpec(cfg, exe)
	if err != nil {
		return nil, nil, err
	}
	s.Log = u.consolePath(cfg)
	for _, a := range args {
		s.Args = append(s.Args, config.Expand(a, vars))
	}
	for k, v := range cfg.Env {
		s.Env = append(s.Env, k+"="+config.Expand(v, vars))
	}
	if _, err := os.Stat(cfg.Workdir); err != nil {
		return nil, nil, fmt.Errorf("工作目录不存在：%s", cfg.Workdir)
	}
	p, err := process.Start(s)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("找不到可执行文件：%s", exe)
		}
		return nil, nil, fmt.Errorf("无法启动：%w", err)
	}
	inst.Identity = p.Identity
	if cfg.Stop.Method == "file" {
		inst.StopFile = filepath.FromSlash(config.Expand(cfg.Stop.File, inst.vars()))
	}
	return p, inst, nil
}

func (u *unit) consolePath(cfg config.Project) string {
	if cfg.Logs.Discard || cfg.Mode == config.Watch {
		return ""
	}
	return filepath.Join(u.m.Dir, "logs", cfg.ID+".out.log")
}
