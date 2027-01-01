package manager

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

// During a restart deployment Cur identifies the process actually running,
// while Release and DirectRelease still identify the last confirmed launch.
// A panel crash at any point before commit must restore that launch.
type restartPlan struct {
	Target    string             `json:"target"`
	Running   bool               `json:"running"`
	Retry     bool               `json:"retry,omitempty"`
	StopUntil int64              `json:"stop_until,omitempty"`
	Children  []process.Identity `json:"children,omitempty"`
}

var restartSteps = []string{
	"检查旧版和启动依赖",
	"等待旧版退出",
	"启动新版",
	"连续 3 次检查新版",
}

// Called with mu held. A stopped rolling project also has no live version to
// switch from, so it needs the same commit-or-restore handling.
func (u *unit) startRestartUpdate(who store.Actor, name string, rel Release) error {
	if u.awaitingChild() {
		return errChildPending
	}
	if u.m.ctx.Err() != nil {
		return errors.New("面板正在关闭")
	}
	t, err := u.begin(name, who)
	if err != nil {
		return err
	}
	before := u.st
	plan := &restartPlan{Target: rel.ID, Running: u.proc != nil, Retry: u.timer != nil}
	u.st.Restarting, u.st.Desired = plan, wantRunning
	if err := u.save(); err != nil {
		u.st = before
		u.abandon(t)
		return err
	}
	u.unschedule()
	u.conflict = nil
	u.failures, u.conflicts = 0, 0
	from := u.label(u.selectedRelease())
	if from == "" && plan.Running {
		from = "原程序"
	}
	u.update = &UpdateView{Release: rel.ID, Label: rel.Label, From: from, Steps: restartSteps, Status: "running", Began: time.Now().UnixMilli()}
	u.restartWG.Go(func() {
		err := u.tryRestartUpdate(t, plan)
		u.finishRestart(t, plan, err)
	})
	u.m.Changed()
	return nil
}

func (u *unit) resumeRestart() {
	plan := u.st.Restarting
	p, cur := u.proc, u.st.Cur
	t := u.newTask("恢复中断的更新", store.System)
	u.update = &UpdateView{Release: plan.Target, Label: u.label(plan.Target), From: u.label(u.selectedRelease()),
		Steps: restartSteps, Status: "running", Began: time.Now().UnixMilli()}
	u.restartWG.Go(func() {
		// The previous panel may have sent the stop signal just before it
		// closed. Do not mistake a draining manual program for a restored one.
		if p != nil && cur.Release != plan.Target && plan.StopUntil > 0 {
			select {
			case <-p.Done():
				u.terminate(t)
			case <-time.After(time.Until(time.UnixMilli(plan.StopUntil))):
			case <-u.m.ctx.Done():
			}
		}
		if cur == nil {
			u.waitRestartChildren(plan.Children)
		}
		u.finishRestart(t, plan, errors.New("上次更新在确认前中断"))
	})
}

// A child may be between its launcher's exit and opening the listening port.
// Only observe it; a saved PID does not authorize sending any signal.
func (u *unit) waitRestartChildren(children []process.Identity) {
	for _, child := range children {
		p, err := process.Observe(child.PID)
		for errors.Is(err, process.ErrUnknown) {
			u.mu.Lock()
			u.update.Message = fmt.Sprintf("无法确认子进程 %d 已退出，正在重试", child.PID)
			u.mu.Unlock()
			u.m.Changed()
			select {
			case <-u.m.ctx.Done():
				return
			case <-time.After(2 * time.Second):
				p, err = process.Observe(child.PID)
			}
		}
		if err != nil || p.Start != child.Start || p.Boot != child.Boot {
			continue
		}
		u.mu.Lock()
		u.update.Message = fmt.Sprintf("等待上次更新留下的子进程 %d 退出后再恢复", child.PID)
		u.mu.Unlock()
		u.m.Changed()
		select {
		case <-p.Done():
		case <-u.m.ctx.Done():
			return
		}
	}
}

// Check launch dependencies before taking a live service down. Normal starts
// still wait indefinitely; an update must not get stuck after stopping it.
func (u *unit) prepareRestart(cfg config.Project, plan *restartPlan, old string) (string, error) {
	ctx, cancel := context.WithTimeout(u.m.ctx, time.Duration(cfg.Update.StartTimeout)*time.Second)
	defer cancel()
	for _, addr := range cfg.WaitFor {
		c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", addr)
		if err != nil {
			return "", fmt.Errorf("启动依赖 %s 不可用：%w", addr, err)
		}
		c.Close()
	}
	if plan.Running {
		if err := u.checkRestart(cfg, old); err != nil {
			return "", fmt.Errorf("旧版无法重新启动：%w", err)
		}
	}
	if old != "" || cfg.Update.Enabled {
		return old, nil
	}
	// Keep a manual rollback in the version list as well. Automatic recovery
	// still uses the exact original path, including its adjacent files.
	f, err := os.Open(cfg.Exe)
	if err != nil {
		if !plan.Running && errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("无法读取原程序：%w", err)
	}
	defer f.Close()
	r, err := u.importFile(cfg, f, filepath.Base(cfg.Exe), "首次导入")
	if err != nil {
		return "", fmt.Errorf("无法保留原程序：%w", err)
	}
	return r.ID, nil
}

func (u *unit) tryRestartUpdate(t *task, plan *restartPlan) error {
	u.mu.Lock()
	cfg, old := u.cfg, u.selectedRelease()
	u.mu.Unlock()
	previous, err := u.prepareRestart(cfg, plan, old)
	if err != nil {
		return err
	}
	if u.m.ctx.Err() != nil {
		return errCancelled
	}
	if plan.Running {
		u.step(1)
		u.mu.Lock()
		u.phase = Stopping
		plan.StopUntil = time.Now().Add(time.Duration(cfg.Stop.Timeout) * time.Second).UnixMilli()
		err := u.save()
		u.mu.Unlock()
		if err != nil {
			return err
		}
		err = u.terminate(t)
		u.mu.Lock()
		plan.StopUntil = 0
		u.mu.Unlock()
		if err != nil {
			return fmt.Errorf("停止旧版失败：%w", err)
		}
	}
	u.step(2)
	if u.m.ctx.Err() != nil {
		return errCancelled
	}
	u.mu.Lock()
	u.phase = Starting
	u.mu.Unlock()
	if err := u.launchVersion(t, plan.Target); err != nil {
		return err
	}
	u.step(3)
	u.mu.Lock()
	p, inst := u.proc, u.st.Cur
	u.mu.Unlock()
	mark, err := u.ready(u.m.ctx, &cfg, p, inst)
	if err != nil {
		return err
	}
	if cfg.Update.Enabled {
		if err := u.route(&cfg, inst.target()); err != nil {
			return err
		}
		if err := u.confirm(&cfg, p, inst); err != nil {
			return err
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if p.Exited() {
		return errors.New("新版在确认前退出")
	}
	before := u.st
	if previous != plan.Target {
		u.st.Previous = previous
	} else if old != plan.Target {
		u.st.Previous = ""
	}
	u.st.Restarting, u.st.Release, u.st.DirectRelease = nil, plan.Target, !cfg.Update.Enabled
	if mark != "" {
		u.st.Saved = mark
	}
	if inst.Selected {
		err = u.commitDeployment(store.System)
	} else {
		// Starting the same release again never authorizes an executable copy.
		err = u.save()
	}
	if err != nil {
		u.st = before
		return err
	}
	u.routed = cfg.Update.Enabled
	if cfg.Health.Type != "" {
		u.health.set(nil)
	}
	u.recordDeployment(inst, p.StartedAt)
	u.update.Status, u.update.Step = "done", len(restartSteps)
	return nil
}

func (u *unit) finishRestart(t *task, plan *restartPlan, err error) {
	if err == nil {
		u.prune()
	} else {
		if u.m.ctx.Err() == nil {
			err = u.restoreRestart(t, plan, err)
		}
		u.mu.Lock()
		if u.m.ctx.Err() != nil {
			// Leave the durable plan for resumeRestart. Never schedule a retry
			// in a closing supervisor.
			u.abandon(t)
			u.mu.Unlock()
			return
		}
		u.st.Restarting = nil
		if !plan.Running && !plan.Retry {
			u.st.Desired = wantStopped
		}
		err = errors.Join(err, u.save())
		u.update.Status, u.update.Message = "failed", err.Error()
		u.mu.Unlock()
	}
	u.finish(t, err)
}

func (u *unit) restoreRestart(t *task, plan *restartPlan, cause error) error {
	u.mu.Lock()
	cfg, cur := u.cfg, u.st.Cur
	u.update.Message = "更新失败，正在恢复原状态"
	u.mu.Unlock()
	u.m.Changed()
	if cur != nil && cur.Release == plan.Target {
		u.stopRejected(t)
	} else if cur != nil {
		return fmt.Errorf("%w。未切换版本，旧版仍在运行", cause)
	}
	if u.m.ctx.Err() != nil {
		return errCancelled
	}
	if plan.Retry {
		// finish schedules a normal guard retry, including its dependency wait.
		return fmt.Errorf("%w。已恢复原版本，继续自动重试", cause)
	}
	if !plan.Running {
		return fmt.Errorf("%w。已恢复原版本选择，项目保持停止", cause)
	}
	if err := u.launch(t); err != nil {
		return fmt.Errorf("%w。回退时启动旧版失败：%v", cause, err)
	}
	u.mu.Lock()
	p, inst := u.proc, u.st.Cur
	u.mu.Unlock()
	if _, err := u.ready(u.m.ctx, &cfg, p, inst); err != nil {
		return fmt.Errorf("%w。回退后旧版未通过检查：%v", cause, err)
	}
	u.mu.Lock()
	if cfg.Health.Type != "" {
		u.health.set(nil)
	}
	u.mu.Unlock()
	return fmt.Errorf("%w。已自动回退，旧版已恢复运行", cause)
}

// A rejected version can already hold the public port or a database lock.
// Keep the recovery record and wait for proof of exit, even after a timeout.
// The user may explicitly end this process while the rollback is waiting.
func (u *unit) stopRejected(t *task) {
	u.mu.Lock()
	u.phase = Stopping
	u.mu.Unlock()
	for u.m.ctx.Err() == nil {
		u.terminate(t)
		u.mu.Lock()
		if prev := u.previous; u.proc == nil && prev != nil {
			prev.stopping = true
			if !u.followListener() && !prev.proc.HasLiveChildren() {
				u.previous = nil
			}
		}
		p := u.proc
		if p == nil && u.previous == nil {
			u.mu.Unlock()
			return
		}
		u.phase = Stopping
		var done <-chan struct{}
		if p != nil {
			t.waitingExit = true
			u.update.Message = "新版未通过检查，仍在运行。确认退出后将继续自动回退。"
			done = p.Done()
		} else {
			u.update.Message = "正在确认新版的子进程是否已退出。"
		}
		u.mu.Unlock()
		u.m.Changed()
		var poll <-chan time.Time
		if p == nil {
			poll = time.After(300 * time.Millisecond)
		}
		select {
		case <-done:
		case <-poll:
		case <-u.m.ctx.Done():
			return
		}
		u.mu.Lock()
		t.waitingExit = false
		u.mu.Unlock()
	}
}
