package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/gate"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

// Phases shown to the user.
const (
	Stopped   = "stopped"
	Waiting   = "waiting" // for a dependency
	Starting  = "starting"
	Running   = "running"
	Stopping  = "stopping"
	Backoff   = "backoff"   // exited, will be restarted
	Resolving = "resolving" // explicit request to end a conflicting listener
	Failed    = "failed"    // paused, or a slow retry when retryAt is set
	Unknown   = "unknown"   // may be running, identity not confirmed
	Online    = "online"    // watched only
	Offline   = "offline"
)

const (
	wantRunning = "running"
	wantStopped = "stopped"
)

const (
	stableAfter   = time.Minute // running this long clears the failure count
	failLimit     = 10          // consecutive failures before slowing down
	conflictLimit = 3           // allow a previous listener a short time to exit
	slowRetry     = 5 * time.Minute
	maxDelay      = time.Minute
)

// instance is one run of a managed program, as remembered on disk.
type instance struct {
	process.Identity
	Port        int          `json:"port"`
	Slot        int          `json:"slot"` // -1 when the program owns its public port
	DeployID    string       `json:"deploy_id"`
	Release     string       `json:"release,omitempty"`
	Selected    bool         `json:"selected,omitempty"`     // explicit deployment while the site was stopped
	MarkCleared bool         `json:"mark_cleared,omitempty"` // never learn the data mark again from this run
	Dir         string       `json:"dir"`
	StopMethod  string       `json:"stop_method"`
	StopFile    string       `json:"stop_file,omitempty"`
	Linux       config.Linux `json:"linux,omitzero"` // account selected at launch, not a pending edit
}

func (i *instance) target() string { return "127.0.0.1:" + strconv.Itoa(i.Port) }

func (i *instance) vars() map[string]string {
	return map[string]string{
		"port": strconv.Itoa(i.Port), "deploy_id": i.DeployID, "slot": strconv.Itoa(max(i.Slot, 0)),
		"release_dir": i.Dir, "pid": strconv.Itoa(i.PID),
	}
}

// state is everything a restarted panel needs. One file per project, replaced
// atomically, so an update is either before or after its commit.
type state struct {
	Desired       string         `json:"desired"`
	Cur           *instance      `json:"cur,omitempty"`
	Old           *instance      `json:"old,omitempty"`  // draining after a switch in either direction
	Next          *instance      `json:"next,omitempty"` // candidate of an unfinished update
	Slot          int            `json:"slot"`
	Release       string         `json:"release,omitempty"`
	Previous      string         `json:"previous,omitempty"`
	DirectRelease bool           `json:"direct_release,omitempty"`
	Restarting    *restartPlan   `json:"restarting,omitempty"`
	ExeSync       *exeSyncRecord `json:"exe_sync,omitempty"`
	Saved         string         `json:"saved,omitempty"` // confirmed group 1 of the body rule
}

// task is the one operation allowed on a project at a time.
type task struct {
	name        string
	who         store.Actor
	began       time.Time
	quiet       bool // internal step, not shown or recorded
	cancel      context.CancelFunc
	ctx         context.Context
	done        chan struct{}
	can         bool          // cancelling is safe right now
	retry       bool          // an automatic retry can yield to a settings change or removal
	force       chan struct{} // only during a user-requested graceful stop
	waitingExit bool          // waiting for an unconfirmed version to release the project
	result      error         // read after done
}

// Keep the exited launcher's identity briefly. Its child may only bind the
// configured port after the launcher has returned.
type exitedRun struct {
	proc     *process.Proc
	inst     *instance
	run      config.Project
	until    time.Time
	stopping bool
}

type unit struct {
	m  *Manager
	id string // immutable: lookups and paths may be needed without mu

	mu        sync.Mutex
	cfg       config.Project
	run       config.Project // settings the running program was started with
	st        state
	proc      *process.Proc
	previous  *exitedRun
	oldProc   *process.Proc
	phase     string
	reason    string
	failures  int
	conflicts int
	conflict  *portConflict
	retryAt   time.Time
	timer     *time.Timer
	task      *task
	routed    bool // the gate sends traffic to proc
	overdue   bool // asked to stop, still running
	removed   bool

	health    HealthView
	checking  bool
	nextCheck time.Time
	nextFind  time.Time // watched programs: when to look for the process again

	releasesRev atomic.Uint64  // uploads and cleanup also run outside mu
	copyWG      sync.WaitGroup // drained after supervisor cancellation
	restartWG   sync.WaitGroup // restart deployments may be resumed by the next panel
	update      *UpdateView
	oldState    string
	uploading   bool
	labels      map[string]string
	usage       meter
	oldLoad     gate.Load
}

var (
	errCancelled    = errors.New("已取消")
	errUnresolved   = errors.New("上次更新的流量去向尚未确认，请重启面板后再检查")
	errChildPending = errors.New("正在确认启动器留下的子进程，请稍后再试")
)

func (u *unit) statePath() string {
	return filepath.Join(u.m.data(), "project-"+u.id+".json")
}

// Older panels retained the last rolling release even when the project had
// switched back to running its original executable. Only an explicit direct
// deployment may override that path on a later start.
func (u *unit) selectedRelease() string {
	if u.cfg.Mode == config.Watch || !u.cfg.Update.Enabled && !u.st.DirectRelease {
		return ""
	}
	return u.st.Release
}

// save must succeed before anything that depends on it happens.
func (u *unit) save() error {
	if err := store.WriteJSON(u.statePath(), u.st); err != nil {
		u.m.log.Printf("%s：保存状态失败：%v", u.id, err)
		return fmt.Errorf("保存状态失败：%w", err)
	}
	return nil
}

func (u *unit) audit(who store.Actor, action string, err error, detail string) {
	u.m.Audit.Add(who, u.id, action, err, detail)
}

// canBegin checks that an operation has exclusive access. Callers hold mu.
func (u *unit) canBegin() error {
	if u.removed {
		return errors.New("项目已移除")
	}
	if u.task != nil {
		return fmt.Errorf("正在执行“%s”，请稍后再试", u.task.name)
	}
	if u.st.Next != nil {
		// A switch with no task left to finish it needs recovery at startup.
		// An automatic restart or health check must not change its route.
		return errUnresolved
	}
	return nil
}

// begin claims the project for one operation. Callers hold mu.
func (u *unit) begin(name string, who store.Actor) (*task, error) {
	if err := u.canBegin(); err != nil {
		return nil, err
	}
	return u.newTask(name, who), nil
}

func (u *unit) newTask(name string, who store.Actor) *task {
	ctx, cancel := context.WithCancel(context.Background())
	u.task = &task{name: name, who: who, began: time.Now(), ctx: ctx, cancel: cancel, done: make(chan struct{})}
	return u.task
}

// finish releases the project and reacts to whatever happened meanwhile.
func (u *unit) finish(t *task, err error) {
	u.mu.Lock()
	defer u.m.Changed()
	defer u.mu.Unlock()
	t.cancel()
	u.task = nil
	t.result = err
	close(t.done)
	if !t.quiet && !errors.Is(err, errCancelled) {
		u.audit(t.who, t.name, err, "")
	}
	switch {
	case u.proc != nil && u.proc.Exited():
		u.exited()
	case u.proc != nil:
		u.phase = Running
	case u.st.Desired != wantRunning:
		u.stopped()
	case errors.Is(err, errCancelled) && t.retry:
		// An edit interrupted this attempt. Use the new settings next time.
		u.phase = Backoff
		u.schedule(time.Second)
	case errors.Is(err, errCancelled):
		u.stopped()
	case errors.Is(err, errChildPending) && u.previous != nil:
		u.waitForListener()
	case err != nil:
		u.startFailed(err)
	case u.cfg.Mode == config.Guard: // ended while an update was running
		u.retry("程序已退出")
	default:
		u.phase = Stopped
	}
}

func (u *unit) stopped() {
	u.unschedule()
	u.conflict = nil
	u.phase, u.reason, u.failures, u.conflicts = Stopped, "", 0, 0
}

func (u *unit) startFailed(err error) {
	if c, ok := errors.AsType[*portConflict](err); ok {
		u.rememberConflict(c)
		u.conflicts++
	} else {
		u.conflict, u.conflicts = nil, 0
	}
	if u.cfg.Mode == config.Guard && u.conflicts < conflictLimit {
		u.retry(err.Error())
		return
	}
	u.unschedule()
	u.failures++
	u.phase, u.reason, u.st.Desired = Failed, err.Error(), wantStopped
	if u.conflicts >= conflictLimit {
		u.audit(store.System, "端口持续占用，已暂停自动重试", err, "")
	}
	if saveErr := u.save(); saveErr != nil {
		u.reason += "。" + saveErr.Error()
	}
}

// exited handles the end of the current program. Callers hold mu.
func (u *unit) exited() {
	p := u.proc
	text, stable := p.ExitText(), time.Since(p.StartedAt) >= stableAfter
	if u.keepListener() {
		return
	}
	u.drop()
	switch {
	case u.st.Desired != wantRunning:
		u.stopped()
	case u.previous != nil && u.cfg.Mode == config.Guard:
		u.waitForListener()
	case u.cfg.Mode == config.Guard:
		if stable {
			u.failures = 0
		}
		u.audit(store.System, "意外退出", errors.New(text), "")
		u.retry("意外退出，" + text)
	default:
		u.st.Desired = wantStopped
		u.phase, u.reason = Stopped, "已自行退出，"+text
		u.audit(store.System, "程序退出", nil, text)
	}
	u.save()
}

// keepListener is called before dropping a completed process. Rolling updates
// have separate slot and traffic ownership rules and keep their own identities.
func (u *unit) keepListener() bool {
	i := u.st.Cur
	if i == nil || i.Slot >= 0 || i.Port == 0 || !u.proc.HasLiveChildren() {
		return false
	}
	u.previous = &exitedRun{proc: u.proc, inst: i, run: u.run, until: time.Now().Add(10 * time.Second),
		stopping: u.st.Desired == wantStopped}
	return u.followListener()
}

// A second launch or a removal in this short interval could orphan the
// original child. The timer does not cover manual operations.
func (u *unit) awaitingChild() bool {
	return u.previous != nil && time.Now().Before(u.previous.until)
}

func (u *unit) waitForListener() {
	u.phase, u.reason = Backoff, "主进程已退出，正在等待子进程监听端口"
	u.schedule(time.Until(u.previous.until))
}

// followListener requires proof of descent from this run, never just a
// matching port, file name or PID. Callers hold mu.
func (u *unit) followListener() bool {
	prev := u.previous
	if prev == nil {
		return false
	}
	child := prev.proc.ListenerChild(prev.inst.Port)
	if child == nil {
		return false
	}
	i := *prev.inst
	i.Identity = child.Identity
	if method := prev.run.Stop; i.StopMethod == "file" && method.Method == "file" &&
		filepath.FromSlash(config.Expand(method.File, prev.inst.vars())) == i.StopFile {
		i.StopFile = filepath.FromSlash(config.Expand(method.File, i.vars()))
		if i.StopFile != prev.inst.StopFile {
			removeStopFile(prev.inst)
		}
	}
	u.unschedule()
	u.proc, u.run, u.st.Cur, u.previous = child, prev.run, &i, nil
	u.conflict = nil
	u.phase, u.reason, u.failures, u.conflicts = Running, "", 0, 0
	u.health, u.nextCheck = HealthView{}, time.Time{}
	u.usage.reset()
	u.overdue = prev.stopping
	if u.overdue {
		u.reason = fmt.Sprintf("主进程已退出，子进程 %d 仍在监听端口 %d", child.PID, i.Port)
	} else {
		// A manual launcher may have exited before its child began listening.
		u.st.Desired = wantRunning
	}
	err := u.save()
	u.audit(store.System, "接管监听端口的子进程", err, fmt.Sprintf("PID %d → %d，端口 %d", prev.proc.PID, child.PID, i.Port))
	go u.watch(child)
	return true
}

// drop forgets the current program after it ended. Callers hold mu.
func (u *unit) drop() {
	u.clearUnroutedSync()
	if u.st.Cur != nil {
		removeStopFile(u.st.Cur)
	}
	u.proc, u.st.Cur = nil, nil
	u.routed, u.overdue = false, false
	u.health = HealthView{}
	u.usage.reset()
}

// retry schedules the next automatic start. Callers hold mu.
func (u *unit) retry(reason string) {
	u.failures++
	delay := min(time.Second<<min(u.failures-1, 6), maxDelay)
	u.phase = Backoff
	if u.conflicts > 0 {
		delay = time.Second << (u.conflicts - 1)
	} else if u.failures >= failLimit {
		u.phase, delay = Failed, slowRetry
		if u.failures == failLimit {
			u.audit(store.System, fmt.Sprintf("连续失败 %d 次，改为每 5 分钟重试", failLimit), errors.New(reason), "")
		}
	}
	u.reason = reason
	u.schedule(delay)
}

func (u *unit) schedule(d time.Duration) {
	u.unschedule()
	at := time.Now().Add(d)
	u.retryAt = at
	u.timer = time.AfterFunc(d, func() { u.autoStart("自动重启", at) })
}

func (u *unit) unschedule() {
	if u.timer != nil {
		u.timer.Stop()
	}
	u.timer, u.retryAt = nil, time.Time{}
}

func (u *unit) autoStart(name string, at time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	// Stop cannot recall an AfterFunc callback already waiting for mu.
	if u.retryAt != at || u.proc != nil || u.st.Desired != wantRunning || u.m.ctx.Err() != nil {
		return
	}
	t, err := u.begin(name, store.System)
	if err != nil {
		return // whatever runs now decides what happens next
	}
	u.unschedule()
	t.retry = !at.IsZero()
	u.phase = Starting
	go func() { u.finish(t, u.launch(t)) }()
	u.m.Changed()
}

func (u *unit) start(who store.Actor) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.startLocked(who)
}

func (u *unit) startLocked(who store.Actor) error {
	if u.cfg.Mode == config.Watch {
		return errors.New("仅监控的项目不能启动")
	}
	if u.phase == Unknown {
		return errors.New(u.reason)
	}
	if u.awaitingChild() {
		return errChildPending
	}
	if u.proc != nil {
		return errors.New("项目已在运行")
	}
	t, err := u.begin("启动", who)
	if err != nil {
		return err
	}
	if err := u.want(wantRunning); err != nil {
		u.abandon(t)
		return err
	}
	u.unschedule()
	u.conflict = nil
	u.failures, u.conflicts, u.phase, u.reason = 0, 0, Starting, ""
	go func() { u.finish(t, u.launch(t)) }()
	u.m.Changed()
	return nil
}

func (u *unit) want(d string) error {
	prev := u.st.Desired
	u.st.Desired = d
	if err := u.save(); err != nil {
		u.st.Desired = prev
		return err
	}
	if u.previous != nil {
		u.previous.stopping = d == wantStopped
	}
	return nil
}

// abandon gives up a task that never got going. Callers hold mu.
func (u *unit) abandon(t *task) {
	t.cancel()
	u.task = nil
	close(t.done)
}

// stop records the wish first, so that neither a retry nor a panel restart can
// bring the program back.
func (u *unit) stop(who store.Actor, clearOnly bool) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cfg.Mode == config.Watch {
		return errors.New("仅监控的项目不能停止")
	}
	if u.phase == Unknown {
		return errors.New(u.reason)
	}
	if clearOnly {
		if u.removed || u.phase != Failed || u.timer != nil || u.proc != nil || u.task != nil || u.st.Next != nil || u.conflicts == 0 {
			return errors.New("项目状态已变更，请重新确认后操作")
		}
		if err := u.want(wantStopped); err != nil {
			return err
		}
		u.stopped()
		u.audit(who, "标为已停止", nil, "")
		u.m.Changed()
		return nil
	}
	if t := u.task; t != nil && (t.can || u.phase == Starting || t.retry) && !u.update.switching() {
		if err := u.want(wantStopped); err != nil {
			return err
		}
		t.cancel()
		u.mu.Unlock()
		<-t.done
		u.mu.Lock()
		if u.removed || u.cfg.Mode == config.Watch {
			return nil
		}
	}
	t, err := u.begin("停止", who)
	if err != nil {
		return err
	}
	if err := u.want(wantStopped); err != nil {
		u.abandon(t)
		return err
	}
	u.unschedule()
	if u.proc == nil && !u.followListener() {
		u.stopped()
		u.abandon(t)
		u.audit(who, t.name, nil, "")
		u.m.Changed()
		return nil
	}
	u.startStopping(t)
	return nil
}

func (u *unit) startStopping(t *task) {
	u.phase, u.overdue, u.reason = Stopping, false, ""
	go func() { u.finish(t, u.terminate(t)) }()
	u.m.Changed()
}

func (u *unit) restart(who store.Actor) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cfg.Mode == config.Watch {
		return errors.New("仅监控的项目不能重启")
	}
	if u.phase == Unknown {
		return errors.New(u.reason)
	}
	if u.awaitingChild() {
		return errChildPending
	}
	if p := u.proc; p != nil && !p.Exited() && (runtime.GOOS == "linux" || u.st.DirectRelease || u.cfg.Update.Enabled && len(u.cfg.Update.RequiredFiles) > 0) {
		if err := u.canBegin(); err != nil {
			return err
		}
		// Check the replacement before disabling traffic or signalling the
		// live process. Account and file lookups can block, so recheck state.
		cfg, rid, desired := u.cfg, u.selectedRelease(), u.st.Desired
		u.mu.Unlock()
		err := u.checkRestart(cfg, rid)
		u.mu.Lock()
		if err != nil {
			return fmt.Errorf("重启前检查未通过：%w", err)
		}
		if u.proc != p || p.Exited() || u.selectedRelease() != rid || u.st.Desired != desired ||
			u.phase == Unknown || u.m.ctx.Err() != nil || !reflect.DeepEqual(u.cfg, cfg) {
			return errors.New("项目设置或运行状态已变化，请重新确认后再重启")
		}
	}
	t, err := u.begin("重启", who)
	if err != nil {
		return err
	}
	if err := u.want(wantRunning); err != nil {
		u.abandon(t)
		return err
	}
	u.unschedule()
	u.conflict = nil
	u.failures, u.conflicts, u.overdue, u.reason = 0, 0, false, ""
	u.phase = Stopping
	go func() {
		err := u.terminate(t)
		if err == nil {
			err = u.launch(t)
		}
		u.finish(t, err)
	}()
	u.m.Changed()
	return nil
}

// terminate waits for a graceful exit. A separate, confirmed kill request
// can interrupt the wait without racing a second operation against this one.
func (u *unit) terminate(t *task) error {
	u.mu.Lock()
	p, inst, run := u.proc, u.st.Cur, u.run
	var closing <-chan struct{}
	if u.st.Restarting != nil {
		closing = u.m.ctx.Done()
	}
	u.mu.Unlock()
	if p == nil {
		return nil
	}
	err := u.blockTraffic(t.ctx)
	if err == nil && !p.Exited() {
		err = notify(p, inst)
	}
	if err == nil {
		u.mu.Lock()
		if u.st.Desired == wantStopped {
			t.force = make(chan struct{})
			u.m.Changed()
		}
		force := t.force
		u.mu.Unlock()
		select {
		case <-p.Done():
		case <-force:
			err = killAndWait(p)
		case <-closing:
			err = errCancelled
		case <-time.After(time.Duration(run.Stop.Timeout) * time.Second):
			err = fmt.Errorf("已等待 %d 秒，程序仍在运行", run.Stop.Timeout)
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil && !p.Exited() {
		u.overdue, u.reason = true, err.Error()
		return err
	}
	if u.keepListener() {
		// A restart must not launch a second copy while the child is alive.
		u.overdue = true
		u.reason = fmt.Sprintf("主进程已退出，子进程 %d 仍在监听端口 %d", u.proc.PID, inst.Port)
		return errors.New(u.reason)
	}
	if r := u.st.Restarting; r != nil && u.previous != nil {
		// If the launcher has just exited, retain a read-only wait across a
		// panel restart. These identities never grant control of a process.
		r.Children = p.LiveChildren()
	}
	u.drop()
	return errors.Join(err, u.save())
}

// notify asks a program to exit the way its project is configured.
func notify(p *process.Proc, inst *instance) error {
	if inst.StopMethod == "file" {
		f, err := os.OpenFile(inst.StopFile, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return fmt.Errorf("写入停止文件：%w", err)
		}
		return f.Close()
	}
	return p.Interrupt()
}

// removeStopFile tidies up after a program that has exited. Its ID is never
// used again, so the file has no further meaning.
func removeStopFile(i *instance) {
	if i.StopFile != "" {
		os.Remove(i.StopFile)
	}
}

// KillTarget identifies the instance shown in the confirmation dialog.
// It can only narrow the operation, never select an arbitrary process.
type KillTarget struct {
	PID     int   `json:"pid"`
	Started int64 `json:"started"`
}

func (u *unit) kill(who store.Actor, old bool, target *KillTarget) error {
	u.mu.Lock()
	if u.cfg.Mode == config.Watch || u.phase == Unknown || u.removed || u.st.Next != nil {
		u.mu.Unlock()
		return errors.New("当前项目不能强制结束")
	}
	p := u.proc
	name := "强制结束"
	if old {
		p, name = u.oldProc, "强制结束待退出版本"
	}
	if p == nil || p.Exited() {
		u.mu.Unlock()
		return errors.New("没有正在运行的进程")
	}
	if target != nil && (p.PID != target.PID || ms(p.StartedAt) != target.Started) {
		u.mu.Unlock()
		return errors.New("进程已更换，请重新确认要结束的进程")
	}
	if !old && u.task != nil && u.task.waitingExit {
		// The deployment keeps ownership of recovery. Signal only the exact
		// rejected candidate and let its existing waiter continue the rollback.
		u.mu.Unlock()
		err := killAndWait(p)
		u.audit(who, "强制结束未通过检查的版本", err, "")
		return err
	}
	if t := u.task; !old && t != nil && t.force != nil {
		u.audit(t.who, t.name, nil, "等待退出期间改为强制结束")
		t.name, t.who = name, who
		close(t.force)
		t.force = nil
		u.mu.Unlock()
		u.m.Changed()
		<-t.done
		return t.result
	}
	var t *task
	if !old {
		var err error
		if t, err = u.begin(name, who); err != nil {
			u.mu.Unlock()
			return err
		}
		if err := u.want(wantStopped); err != nil {
			u.abandon(t)
			u.mu.Unlock()
			return err
		}
		u.unschedule()
		u.phase = Stopping
	}
	u.mu.Unlock()
	u.m.Changed()
	var err error
	if !old {
		err = u.blockTraffic(t.ctx)
	}
	if err == nil {
		err = killAndWait(p)
	}
	if old {
		u.audit(who, name, err, "")
		u.m.Changed()
	} else {
		u.mu.Lock()
		if err != nil && !p.Exited() {
			u.overdue, u.reason = true, err.Error()
		}
		u.mu.Unlock()
		u.finish(t, err)
	}
	return err
}

func killAndWait(p *process.Proc) error {
	if err := p.Kill(); err != nil {
		return err
	}
	select {
	case <-p.Done():
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("系统没有结束该进程")
	}
}

func (u *unit) cancelTask() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.task == nil || !u.task.can {
		return errors.New("当前没有可以取消的操作")
	}
	if u.phase == Waiting {
		if err := u.want(wantStopped); err != nil {
			return err
		}
	}
	u.task.cancel()
	return nil
}

func (u *unit) cancellable(t *task, v bool) {
	u.mu.Lock()
	t.can = v
	u.mu.Unlock()
	u.m.Changed()
}

// watch waits for a program to end, however long that takes.
func (u *unit) watch(p *process.Proc) {
	<-p.Done()
	if u.m.ctx.Err() != nil {
		return // the panel is closing; the next one will find out
	}
	u.mu.Lock()
	defer u.m.Changed()
	defer u.mu.Unlock()
	switch p {
	case u.proc:
		if u.task == nil { // otherwise finish deals with it
			u.exited()
		}
	case u.oldProc:
		u.oldGone()
	}
}

// resume picks up where the previous panel left off.
func (u *unit) resume(routes map[string]string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := store.ReadJSON(u.statePath(), &u.st); err != nil {
		u.phase, u.reason = Unknown, "状态文件无法读取："+err.Error()
		return
	}
	u.phase, u.run = Stopped, u.cfg
	u.restoreExeSync()
	if u.cfg.Mode == config.Watch {
		u.phase = Offline
		return
	}
	if c := u.st.Old; c != nil {
		if p, err := process.Attach(c.Identity); err == nil {
			u.adoptDraining(p, c)
		} else if errors.Is(err, process.ErrGone) {
			u.st.Old = nil
		}
	}
	if c := u.st.Cur; c != nil {
		p, err := process.Attach(c.Identity)
		switch {
		case err == nil:
			u.proc, u.phase = p, Running
			u.run.Linux = c.Linux
			if u.st.Desired == wantStopped {
				u.overdue, u.reason = true, "上次停止后进程仍在运行"
			}
			u.routed = c.Slot >= 0 && routes[u.id] == c.target()
			if u.routed && u.st.Restarting == nil {
				u.recordDeployment(c, p.StartedAt)
			}
			go u.watch(p)
		case errors.Is(err, process.ErrGone):
			u.st.Cur = nil
			u.reason = "面板未运行期间已退出"
		default:
			u.phase = Unknown
			u.reason = fmt.Sprintf("进程 %d 可能仍在运行，但面板没有权限确认。请以相同的身份运行面板，或先手动停止它", c.PID)
			return // keep the record, touch nothing
		}
	}
	if u.st.Restarting != nil {
		u.resumeRestart()
		return
	}
	if c := u.st.Next; c != nil {
		p, err := process.Attach(c.Identity)
		switch {
		case errors.Is(err, process.ErrGone):
			removeStopFile(c)
		case err != nil || routes == nil:
			u.phase, u.reason = Unknown, "暂时无法确认上次更新的进程或流量去向，请检查流量入口和运行权限后重启面板"
			return
		case routes[u.id] == c.target():
			u.resumeUpdate(p, c)
			return
		default:
			// The panel may have exited after routing back but before
			// recording the drain. The candidate could still be busy.
			u.adoptDraining(p, c)
		}
		u.st.Next = nil
	}
	if u.st.Cur == nil {
		u.clearUnroutedSync()
	} else if u.routed {
		u.syncOnFirstRoute()
	}
	u.save()
	if u.proc != nil || u.task != nil {
		return
	}
	if u.cfg.AutoStart && u.st.Desired != wantStopped {
		u.st.Desired = wantRunning
		u.save()
		go u.autoStart("随面板启动", time.Time{})
		return
	}
	if u.st.Desired == wantRunning {
		u.st.Desired = wantStopped
		u.save()
	}
}

// A retry can fire between opening the form and saving or removing the
// project. Let an in-flight attempt yield, then recheck for a live process.
func (u *unit) lockForChange() {
	u.mu.Lock()
	if t := u.task; t != nil && t.retry && u.proc == nil {
		t.cancel()
		u.mu.Unlock()
		<-t.done
		u.mu.Lock()
	}
}

// configure replaces the settings; a running program keeps its old ones.
func (u *unit) configure(p config.Project, persist func() error) error {
	u.lockForChange()
	defer u.mu.Unlock()
	if u.task != nil && !u.task.quiet {
		return fmt.Errorf("正在执行“%s”，请稍后再试", u.task.name)
	}
	if u.st.Next != nil {
		return errUnresolved
	}
	newProgram := u.changesProgram(p)
	if u.retiring() && (newProgram || p.Update.Enabled != u.cfg.Update.Enabled ||
		p.Listen() != u.cfg.Listen() || !reflect.DeepEqual(p.Update.Slots, u.cfg.Update.Slots)) {
		return errors.New("还有一个版本正在退出，请等它退出后再更换程序或修改流量入口和内部端口")
	}
	switchWatch := p.Mode != u.cfg.Mode && (p.Mode == config.Watch || u.cfg.Mode == config.Watch)
	if switchWatch && u.awaitingChild() {
		return errChildPending
	}
	if switchWatch && (u.proc != nil || u.phase == Unknown || u.followListener()) && u.cfg.Mode != config.Watch {
		return errors.New("请先停止项目，再改为仅监控")
	}
	cancelRetry := u.cfg.Mode == config.Guard && p.Mode == config.Manual && u.timer != nil
	before := u.st
	if switchWatch || cancelRetry {
		u.st.Desired = wantStopped
	}
	if newProgram {
		u.st.Release, u.st.Previous = "", "" // another program: import it on the next start
		u.st.DirectRelease = false
	}
	if p.Update.Enabled {
		u.st.DirectRelease = false
	}
	if !p.Update.SyncExe || p.Exe != u.cfg.Exe {
		u.st.ExeSync = nil
	}
	if before != u.st {
		if err := u.save(); err != nil {
			u.st = before
			return err
		}
	}
	if err := persist(); err != nil {
		if before != u.st {
			u.st = before
			return errors.Join(err, u.save())
		}
		return err
	}
	if switchWatch || cancelRetry {
		u.stopped()
		if p.Mode == config.Watch {
			u.phase = Offline
		}
	}
	if switchWatch || p.Mode == config.Watch && p.Port != u.cfg.Port {
		u.proc, u.health, u.previous = nil, HealthView{}, nil
		u.usage.reset()
	}
	if u.conflict != nil {
		// A confirmation made before an edit must not start the edited project.
		u.conflict.renew()
	}
	if p.Port != u.cfg.Port || p.Exe != u.cfg.Exe || p.Update.Enabled != u.cfg.Update.Enabled || !reflect.DeepEqual(p.Update.Slots, u.cfg.Update.Slots) {
		if u.conflicts > 0 {
			u.conflict = nil
			u.conflicts, u.failures, u.reason = 0, 0, ""
			if u.timer == nil {
				u.phase = Stopped
			} else {
				u.reason = "设置已修改"
				u.schedule(time.Second)
			}
		}
	}
	u.cfg = p
	if u.proc == nil || p.Mode == config.Watch {
		u.run = p
	} else if u.run.Update.Enabled == p.Update.Enabled {
		// These checks and timers belong to the panel. The running program needs no
		// restart, and a drain already in progress uses its own snapshot.
		u.run.Update.StartTimeout = p.Update.StartTimeout
		u.run.Update.Keep = p.Update.Keep
		u.run.Update.DrainTimeout = p.Update.DrainTimeout
		u.run.Update.SyncExe = p.Update.SyncExe
		u.run.Update.RequiredFiles = p.Update.RequiredFiles
	}
	u.nextCheck, u.nextFind = time.Time{}, time.Time{}
	return nil
}

// pending reports settings that wait for a restart of the program.
func (u *unit) pending() bool {
	if u.proc == nil || u.cfg.Mode == config.Watch {
		return false
	}
	a, b := u.cfg, u.run
	a.Name, b.Name, a.Mode, b.Mode, a.AutoStart, b.AutoStart = "", "", "", "", false, false
	a.Logs.Files, b.Logs.Files = nil, nil
	return !reflect.DeepEqual(a, b)
}

func short(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 {
		s = s[i+2:]
	}
	return s
}
