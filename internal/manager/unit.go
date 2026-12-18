package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
	Stopped  = "stopped"
	Waiting  = "waiting" // for a dependency
	Starting = "starting"
	Running  = "running"
	Stopping = "stopping"
	Backoff  = "backoff" // exited, will be restarted
	Failed   = "failed"  // keeps failing, restarted rarely
	Unknown  = "unknown" // may be running, identity not confirmed
	Online   = "online"  // watched only
	Offline  = "offline"
)

const (
	wantRunning = "running"
	wantStopped = "stopped"
)

const (
	stableAfter = time.Minute // running this long clears the failure count
	failLimit   = 10          // consecutive failures before slowing down
	slowRetry   = 5 * time.Minute
	maxDelay    = time.Minute
)

// instance is one run of a managed program, as remembered on disk.
type instance struct {
	process.Identity
	Port       int    `json:"port"`
	Slot       int    `json:"slot"` // -1 when the program owns its public port
	DeployID   string `json:"deploy_id"`
	Release    string `json:"release,omitempty"`
	Dir        string `json:"dir"`
	StopMethod string `json:"stop_method"`
	StopFile   string `json:"stop_file,omitempty"`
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
	Desired  string    `json:"desired"`
	Cur      *instance `json:"cur,omitempty"`
	Old      *instance `json:"old,omitempty"`  // draining after a switch in either direction
	Next     *instance `json:"next,omitempty"` // candidate of an unfinished update
	Slot     int       `json:"slot"`
	Release  string    `json:"release,omitempty"`
	Previous string    `json:"previous,omitempty"`
	Saved    string    `json:"saved,omitempty"` // confirmed group 1 of the body rule
}

// task is the one operation allowed on a project at a time.
type task struct {
	name   string
	who    store.Actor
	began  time.Time
	quiet  bool // internal step, not shown or recorded
	cancel context.CancelFunc
	ctx    context.Context
	done   chan struct{}
	can    bool // cancelling is safe right now
}

type unit struct {
	m  *Manager
	id string // immutable: lookups and paths may be needed without mu

	mu       sync.Mutex
	cfg      config.Project
	run      config.Project // settings the running program was started with
	st       state
	proc     *process.Proc
	oldProc  *process.Proc
	phase    string
	reason   string
	failures int
	retryAt  time.Time
	timer    *time.Timer
	task     *task
	routed   bool // the gate sends traffic to proc
	overdue  bool // asked to stop, still running
	removed  bool

	health    HealthView
	checking  bool
	nextCheck time.Time
	nextFind  time.Time // watched programs: when to look for the process again

	releasesRev atomic.Uint64 // uploads and cleanup also run outside mu
	update      *UpdateView
	oldState    string
	uploading   bool
	labels      map[string]string
	usage       meter
	oldLoad     gate.Load
}

var (
	errCancelled  = errors.New("已取消")
	errUnresolved = errors.New("上次更新的流量去向尚未确认，请重启面板后再检查")
)

func (u *unit) statePath() string {
	return filepath.Join(u.m.data(), "project-"+u.id+".json")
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

// begin claims the project for one operation. Callers hold mu.
func (u *unit) begin(name string, who store.Actor) (*task, error) {
	if u.removed {
		return nil, errors.New("项目已移除")
	}
	if u.task != nil {
		return nil, fmt.Errorf("正在执行“%s”，请稍后再试", u.task.name)
	}
	if u.st.Next != nil {
		// A switch with no task left to finish it needs recovery at startup.
		// An automatic restart or health check must not change its route.
		return nil, errUnresolved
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
	close(t.done)
	if !t.quiet && !errors.Is(err, errCancelled) {
		u.audit(t.who, t.name, err, "")
	}
	switch {
	case u.proc != nil && u.proc.Exited():
		u.exited()
	case u.proc != nil:
		u.phase = Running
	case u.st.Desired != wantRunning || errors.Is(err, errCancelled):
		u.phase, u.reason = Stopped, ""
	case err != nil && u.cfg.Mode == config.Guard:
		u.retry(err.Error())
	case err != nil:
		u.phase, u.reason, u.st.Desired = Failed, err.Error(), wantStopped
		u.save()
	case u.cfg.Mode == config.Guard: // ended while an update was running
		u.retry("程序已退出")
	default:
		u.phase = Stopped
	}
}

// exited handles the end of the current program. Callers hold mu.
func (u *unit) exited() {
	p := u.proc
	text, stable := p.ExitText(), time.Since(p.StartedAt) >= stableAfter
	u.drop()
	u.save()
	switch {
	case u.st.Desired != wantRunning:
		u.phase, u.reason = Stopped, ""
	case u.cfg.Mode == config.Guard:
		if stable {
			u.failures = 0
		}
		u.audit(store.System, "意外退出", errors.New(text), "")
		u.retry("意外退出，" + text)
	default:
		u.st.Desired = wantStopped
		u.save()
		u.phase, u.reason = Stopped, "已自行退出，"+text
		u.audit(store.System, "程序退出", nil, text)
	}
}

// drop forgets the current program after it ended. Callers hold mu.
func (u *unit) drop() {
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
	if u.failures >= failLimit {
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
	u.retryAt = time.Now().Add(d)
	u.timer = time.AfterFunc(d, func() { u.autoStart("自动重启") })
}

func (u *unit) unschedule() {
	if u.timer != nil {
		u.timer.Stop()
	}
	u.timer, u.retryAt = nil, time.Time{}
}

func (u *unit) autoStart(name string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.proc != nil || u.st.Desired != wantRunning || u.m.ctx.Err() != nil {
		return
	}
	t, err := u.begin(name, store.System)
	if err != nil {
		return // whatever runs now decides what happens next
	}
	u.unschedule()
	u.phase = Starting
	go func() { u.finish(t, u.launch(t)) }()
	u.m.Changed()
}

func (u *unit) start(who store.Actor) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cfg.Mode == config.Watch {
		return errors.New("仅监控的项目不能启动")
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
	u.failures, u.phase, u.reason = 0, Starting, ""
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
func (u *unit) stop(who store.Actor) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cfg.Mode == config.Watch {
		return errors.New("仅监控的项目不能停止")
	}
	if u.phase == Unknown {
		return errors.New(u.reason)
	}
	if t := u.task; t != nil && t.can && !u.update.switching() {
		if err := u.want(wantStopped); err != nil {
			return err
		}
		t.cancel()
		u.mu.Unlock()
		<-t.done
		u.mu.Lock()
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
	if u.proc != nil {
		u.phase = Stopping
	}
	go func() { u.finish(t, u.terminate(t)) }()
	u.m.Changed()
	return nil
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
	t, err := u.begin("重启", who)
	if err != nil {
		return err
	}
	if err := u.want(wantRunning); err != nil {
		u.abandon(t)
		return err
	}
	u.unschedule()
	u.failures, u.reason = 0, ""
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

// terminate asks the current program to exit and waits. It never kills.
func (u *unit) terminate(t *task) error {
	u.mu.Lock()
	p, inst, run := u.proc, u.st.Cur, u.run
	u.mu.Unlock()
	if p == nil {
		return nil
	}
	if inst.Slot >= 0 {
		// New requests get an immediate answer instead of a dead port.
		u.m.setRoute(t.ctx, gate.Route{ID: run.ID, Listen: run.Listen(), Block: run.Update.Block})
	}
	if err := notify(p, inst); err != nil {
		return err
	}
	select {
	case <-p.Done():
	case <-time.After(time.Duration(run.Stop.Timeout) * time.Second):
		u.mu.Lock()
		u.overdue = true
		u.mu.Unlock()
		return fmt.Errorf("已等待 %d 秒，程序仍在运行", run.Stop.Timeout)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.drop()
	return u.save()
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

// kill ends the program at once, after the user confirmed it.
func (u *unit) kill(who store.Actor, old bool) error {
	u.mu.Lock()
	p := u.proc
	name := "强制结束"
	if old {
		p, name = u.oldProc, "强制结束待退出版本"
	}
	if p == nil {
		u.mu.Unlock()
		return errors.New("没有正在运行的进程")
	}
	if !old {
		if u.update.switching() {
			u.mu.Unlock()
			return errors.New("正在更新，不能强制结束")
		}
		if err := u.want(wantStopped); err != nil {
			u.mu.Unlock()
			return err
		}
	}
	u.mu.Unlock()
	err := p.Kill()
	if err == nil {
		select {
		case <-p.Done():
		case <-time.After(10 * time.Second):
			err = errors.New("系统没有结束该进程")
		}
	}
	u.audit(who, name, err, "")
	u.m.Changed()
	return err
}

func (u *unit) cancelTask() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.task == nil || !u.task.can {
		return errors.New("当前没有可以取消的操作")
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
			u.routed = c.Slot >= 0 && routes[u.id] == c.target()
			if u.routed {
				u.recordFirstDeployment(c.Release, p.StartedAt)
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
	u.save()
	if u.proc != nil || u.task != nil {
		return
	}
	if u.cfg.AutoStart && u.st.Desired != wantStopped {
		u.st.Desired = wantRunning
		u.save()
		go u.autoStart("随面板启动")
		return
	}
	if u.st.Desired == wantRunning {
		u.st.Desired = wantStopped
		u.save()
	}
}

// configure replaces the settings; a running program keeps its old ones.
func (u *unit) configure(p config.Project) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.task != nil && !u.task.quiet {
		return fmt.Errorf("正在执行“%s”，请稍后再试", u.task.name)
	}
	if u.st.Next != nil {
		return errUnresolved
	}
	newProgram := filepath.Base(p.Exe) != filepath.Base(u.cfg.Exe)
	if u.retiring() && (newProgram || p.Update.Enabled != u.cfg.Update.Enabled ||
		p.Listen() != u.cfg.Listen() || !reflect.DeepEqual(p.Update.Slots, u.cfg.Update.Slots)) {
		return errors.New("还有一个版本正在退出，请等它退出后再更换程序或修改流量入口和内部端口")
	}
	if p.Mode != u.cfg.Mode && (p.Mode == config.Watch || u.cfg.Mode == config.Watch) {
		if u.proc != nil && u.cfg.Mode != config.Watch {
			return errors.New("请先停止项目，再改为仅监控")
		}
		u.unschedule()
		u.proc, u.reason, u.health = nil, "", HealthView{}
		u.st.Desired = wantStopped
		u.save()
		if u.phase = Stopped; p.Mode == config.Watch {
			u.phase = Offline
		}
	}
	if newProgram && u.st.Release != "" {
		u.st.Release, u.st.Previous = "", "" // another program: import it on the next start
		u.save()
	}
	u.cfg = p
	if u.proc == nil || p.Mode == config.Watch {
		u.run = p
	} else if u.run.Update.Enabled && p.Update.Enabled {
		// These timers belong to the panel. The running program needs no
		// restart, and a drain already in progress uses its own snapshot.
		u.run.Update.StartTimeout = p.Update.StartTimeout
		u.run.Update.DrainTimeout = p.Update.DrainTimeout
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
