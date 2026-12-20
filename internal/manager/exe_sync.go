package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"lpanel/internal/store"
)

// A sync belongs to one confirmed release AND one opted-in destination.
// Keep the path in the local state only, never in the public snapshot.
type exeSyncRecord struct {
	Release string `json:"release"`
	Target  string `json:"target"`
	Status  string `json:"status"`
	Manual  bool   `json:"manual,omitempty"` // retry needs a fresh confirmation of a live instance
	Message string `json:"message,omitempty"`
}

type ExeSyncView struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
	CanSync bool   `json:"can_sync,omitempty"`
	Manual  bool   `json:"manual,omitempty"`
}

// Only a stable, routed instance can be copied on demand. Uploading a
// different version never changes this instance. Callers hold u.mu.
func (u *unit) servingRelease() bool {
	c := u.st.Cur
	return !u.removed && u.cfg.Update.Enabled && u.cfg.Update.SyncExe && u.cfg.Exe == u.run.Exe &&
		u.phase == Running && u.st.Desired == wantRunning && u.routed && !u.overdue &&
		u.task == nil && u.st.Next == nil && u.st.Old == nil &&
		c != nil && c.Slot >= 0 && c.Release != "" && c.Release == u.st.Release &&
		u.proc != nil && !u.proc.Exited()
}

func (u *unit) canSyncCurrent() bool {
	s := u.currentSync()
	return (s == nil || s.Status == "synced" || s.Manual && s.Status == "failed") && u.servingRelease()
}

// SyncCurrentExe copies the version the user confirmed without redeploying.
// The request can only narrow the choice. Source and destination always
// come from the server's release and project records.
func (m *Manager) SyncCurrentExe(id string, who store.Actor, rid, exe string, pid int, started int64) error {
	return m.with(id, func(u *unit) error {
		changed := errors.New("运行版本、进程或原程序路径已变化，请重新确认后再同步")
		u.mu.Lock()
		if !u.canSyncCurrent() || u.st.Release != rid || u.cfg.Exe != exe ||
			u.proc.PID != pid || ms(u.proc.StartedAt) != started {
			u.mu.Unlock()
			return changed
		}
		cur := u.st.Cur
		u.mu.Unlock()

		// The dashboard's routing snapshot can lag behind the gate.
		ctx, cancel := context.WithTimeout(m.ctx, 3*time.Second)
		defer cancel()
		if m.routeTarget(ctx, id) != cur.target() {
			return errors.New("无法确认当前版本正在接收流量，请稍后重试")
		}
		u.mu.Lock()
		defer u.mu.Unlock()
		if !u.canSyncCurrent() || u.st.Cur != cur || u.cfg.Exe != exe {
			return changed
		}
		err := u.queueExeSync(who, cur)
		u.m.Changed()
		return err
	})
}

func (u *unit) currentSync() *exeSyncRecord {
	s := u.st.ExeSync
	if s == nil || !u.cfg.Update.Enabled || !u.cfg.Update.SyncExe || s.Release != u.st.Release || s.Target != u.cfg.Exe {
		return nil
	}
	return s
}

func (u *unit) restoreExeSync() {
	s := u.currentSync()
	u.st.ExeSync = s
	if s != nil && s.Status == "syncing" {
		// An interrupted copy may have committed just before the panel exited.
		// Do not unconditionally overwrite a user file on an ordinary restart.
		s.Status, s.Message = "failed", "上次同步未确认完成，请核对原程序后重试。"
	}
}

func (u *unit) clearUnroutedSync() {
	if s := u.st.ExeSync; s != nil && s.Status == "pending" {
		u.st.ExeSync = nil
	}
}

// Only an explicit deployment while stopped creates a pending record.
// First import, ordinary start and editing settings never initiate a copy.
func (u *unit) syncOnFirstRoute() {
	if s := u.currentSync(); s != nil && s.Status == "pending" && u.st.Cur != nil && u.st.Cur.Release == s.Release {
		u.commitDeployment(store.System)
	}
}

// Persist the confirmed version before touching the standalone program. A
// failure to copy it must not roll back a successful traffic switch.
func (u *unit) commitDeployment(who store.Actor) error {
	u.st.ExeSync = nil
	if !u.cfg.Update.Enabled || !u.cfg.Update.SyncExe {
		return u.save()
	}
	return u.queueExeSync(who, nil)
}

func (u *unit) queueExeSync(who store.Actor, confirmed *instance) error {
	job := &exeSyncRecord{Release: u.st.Release, Target: u.cfg.Exe, Status: "syncing", Manual: confirmed != nil}
	u.st.ExeSync = job
	if err := u.save(); err != nil {
		job.Status, job.Message = "failed", "版本状态保存失败，未同步原程序。"
		return err
	}
	// Close cancels before taking u.mu and waiting for any staged copies.
	if u.m.ctx.Err() == nil {
		src := u.exeIn(u.cfg, job.Release)
		u.copyWG.Go(func() { u.copyDeployment(job, src, who, confirmed) })
	}
	return nil
}

func (u *unit) copyDeployment(job *exeSyncRecord, src string, who store.Actor, confirmed *instance) {
	// Large files must not hold up health checks, other projects or a rollback.
	tmp, err := prepareExeCopy(u.m.ctx, u.m.Dir, src, job.Target)
	if tmp != "" {
		defer os.Remove(tmp)
	}
	// Serialize the final rename with project edits. Even a second project
	// registered manually in projects.toml must not share this destination.
	u.m.saving.Lock()
	defer u.m.saving.Unlock()
	if err == nil {
		err = u.checkSyncTarget(job.Target)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.removed || u.m.ctx.Err() != nil || u.currentSync() != job {
		return // disabled, moved, removed or superseded while copying
	}
	if confirmed != nil && (u.st.Cur != confirmed || !u.servingRelease()) {
		// A new confirmation is required if the site changed while staging.
		u.st.ExeSync = nil
		u.save()
		u.audit(who, "同步到原程序路径", errors.New("运行状态已变化，已取消同步"), "版本 "+job.Release)
		u.m.Changed()
		return
	}
	if err == nil && tmp != "" {
		err = os.Rename(tmp, job.Target)
	}
	job.Status = "synced"
	if err != nil {
		job.Status = "failed"
		job.Message = "请检查原程序是否被占用、目标目录权限和磁盘空间。"
		if errors.Is(err, os.ErrNotExist) {
			job.Message = "请检查版本文件和原程序所在目录是否存在。"
		}
	}
	u.save()
	u.audit(who, "同步到原程序路径", err, "版本 "+job.Release)
	u.m.Changed()
}

func (u *unit) checkSyncTarget(dest string) error {
	if err := validateExeTarget(u.m.Dir, dest); err != nil {
		return err
	}
	for _, other := range u.m.all() {
		if other == u {
			continue
		}
		other.mu.Lock()
		cfg := other.cfg
		other.mu.Unlock()
		if sameProgramPath(dest, cfg.Exe) {
			return fmt.Errorf("同步主程序时不能与项目“%s”共用原程序路径", cfg.Name)
		}
	}
	return nil
}

// Only automatic copies may be retried without reconfirming a live instance.
func (m *Manager) RetryExeSync(id string, who store.Actor, rid string) error {
	return m.with(id, func(u *unit) error {
		u.mu.Lock()
		defer u.mu.Unlock()
		s := u.currentSync()
		if u.removed || u.phase == Unknown || u.task != nil || u.st.Next != nil || s == nil || s.Manual || s.Status != "failed" || s.Release != rid {
			return errors.New("当前版本或同步状态已变化，请刷新后重试")
		}
		err := u.commitDeployment(who)
		u.m.Changed()
		return err
	})
}
