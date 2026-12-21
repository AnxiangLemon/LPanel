package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/gate"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

// UpdateView is the progress every browser shows.
type UpdateView struct {
	Release string   `json:"release"`
	Label   string   `json:"label"`
	From    string   `json:"from"`
	Steps   []string `json:"steps"`
	Step    int      `json:"step"`
	Status  string   `json:"status"` // running, done, failed
	Message string   `json:"message,omitempty"`
	Began   int64    `json:"began"`
}

// switching excludes the final wait for the outgoing process to exit.
func (v *UpdateView) switching() bool {
	return v != nil && v.Status == "running" && v.Step < stepRetire
}

var updateSteps = []string{
	"启动新版，旧版继续服务",
	"连续 3 次就绪检查",
	"把新请求切换到新版",
	"从固定入口确认由新版响应",
	"旧版处理完剩余请求后退出",
}

const (
	stepStart = iota
	stepReady
	stepSwitch
	stepConfirm
	stepRetire
)

var testStep func(int) // lets a test stop the panel in the middle of an update

func (u *unit) step(n int) {
	u.mu.Lock()
	u.update.Step = n
	u.mu.Unlock()
	u.m.Changed()
	if testStep != nil {
		testStep(n)
	}
}

// deploy moves traffic to another version, or back to an earlier one.
func (u *unit) deploy(who store.Actor, rid string) error {
	cfg, rel, _, err := u.checkDeployment(rid)
	if err != nil {
		return err
	}
	u.mu.Lock()
	if !reflect.DeepEqual(cfg, u.cfg) {
		u.mu.Unlock()
		return errors.New("项目设置已变化，请重新核对后再发布")
	}
	if u.phase == Unknown {
		defer u.mu.Unlock()
		return errors.New(u.reason)
	}
	if u.st.Next != nil && u.task == nil {
		u.mu.Unlock()
		return errUnresolved
	}
	if u.retiring() {
		u.mu.Unlock()
		return errors.New("还有一个版本正在退出，请等它退出后再更新")
	}
	// Deletion and pruning use this same lock. Neither may remove the
	// candidate between the last check and selecting it for launch.
	if _, err := os.Stat(u.exeIn(cfg, rid)); err != nil {
		u.mu.Unlock()
		return errors.New("版本文件已变化，请重新上传或选择其他版本")
	}
	name := "更新到 " + rel.Label
	if rid == u.st.Previous || !rel.Deployed.IsZero() {
		name = "回退到 " + rel.Label
	}
	if u.proc == nil && u.task == nil {
		// Select and start under one lock. startLocked persists the selection
		// with the desired state. No copy is made until this run gets traffic.
		before := u.st
		changed := rid != u.st.Release
		if changed {
			u.st.Previous, u.st.Release = u.st.Release, rid
			u.st.ExeSync = nil
		}
		if err := u.startLocked(who); err != nil {
			u.st = before
			u.mu.Unlock()
			return err
		}
		u.task.selected = changed
		u.mu.Unlock()
		u.audit(who, name, nil, "")
		return nil
	}
	defer u.mu.Unlock()
	if u.proc != nil && (u.st.Cur.Slot < 0 || u.pending()) {
		return errors.New("设置已修改，请先重启一次项目，再进行更新")
	}
	if u.st.Cur != nil && u.st.Cur.Release == rid {
		return errors.New("这就是当前运行的版本")
	}
	if u.task != nil && u.task.quiet {
		return errors.New("当前版本正在接入流量，请稍后再试")
	}
	t, err := u.begin(name, who)
	if err != nil {
		return err
	}
	if u.proc == nil {
		u.abandon(t)
		return errors.New("项目刚刚退出，请稍后再试")
	}
	t.can = true
	from := u.st.Cur.Release
	if r, err := u.release(from); err == nil {
		from = r.Label
	}
	u.update = &UpdateView{Release: rid, Label: rel.Label, From: from, Steps: updateSteps, Status: "running", Began: time.Now().UnixMilli()}
	go u.runUpdate(t, rel)
	u.m.Changed()
	return nil
}

func (u *unit) runUpdate(t *task, rel Release) {
	err := u.tryUpdate(t, rel)
	u.endUpdate(t, err)
}

func (u *unit) endUpdate(t *task, err error) {
	u.mu.Lock()
	if err != nil {
		u.update.Status, u.update.Message = "failed", err.Error()
		u.audit(t.who, t.name, err, "")
	} else {
		u.audit(t.who, t.name, nil, "")
	}
	t.quiet = true // recorded here already
	u.mu.Unlock()
	u.finish(t, nil)
}

// tryUpdate changes nothing for clients until the switch, and goes back when
// the switch cannot be confirmed.
func (u *unit) tryUpdate(t *task, rel Release) error {
	u.mu.Lock()
	cfg, cur := u.run, u.st.Cur
	u.mu.Unlock()
	if err := u.m.ensureGate(); err != nil {
		return err
	}
	slot := 1 - cur.Slot
	p, next, err := u.spawn(cfg, u.exeIn(cfg, rel.ID), slot, cfg.Update.Slots[slot], rel.ID)
	if err != nil {
		return err
	}
	u.mu.Lock()
	u.st.Next = next
	err = u.save()
	if err != nil {
		u.st.Next = nil
	}
	u.mu.Unlock()
	if err != nil {
		p.Kill()
		return err
	}
	u.step(stepReady)
	mark, err := u.ready(t.ctx, &cfg, p, next)
	if err != nil {
		u.scrap(p, next)
		if t.ctx.Err() != nil {
			return errors.New("已取消，旧版继续服务")
		}
		return fmt.Errorf("%w，旧版继续服务", err)
	}
	u.cancellable(t, false)
	if t.ctx.Err() != nil {
		u.scrap(p, next)
		return errors.New("已取消，旧版继续服务")
	}
	return u.switchOver(&cfg, rel, p, next, mark)
}

// ready waits until the candidate passes three checks in a row.
func (u *unit) ready(ctx context.Context, cfg *config.Project, p *process.Proc, inst *instance) (string, error) {
	u.mu.Lock()
	saved := u.st.Saved
	u.mu.Unlock()
	timeout := time.Duration(cfg.Update.StartTimeout) * time.Second
	deadline := time.Now().Add(timeout)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	// Leave room for three checks even for a one-second startup window.
	interval := min(time.Second, timeout/4)
	last := errors.New("检查超时")
	for passed := 0; ctx.Err() == nil && time.Now().Before(deadline); {
		mark, err := verify(ctx, cfg, p, inst, saved)
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			break // A late reply must not send traffic to the candidate.
		}
		if errors.Is(err, errMark) {
			return "", err
		}
		if err == nil {
			if passed++; passed == 3 {
				return mark, nil
			}
			last = fmt.Errorf("连续通过 %d 次，需要 3 次", passed)
		} else {
			passed, last = 0, err
		}
		select {
		case <-p.Done():
			return "", fmt.Errorf("新版启动后退出（%s），原因见日志", p.ExitText())
		case <-ctx.Done():
		case <-time.After(interval):
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return "", errCancelled
	}
	return "", fmt.Errorf("新版在 %d 秒内没有就绪（%s）", cfg.Update.StartTimeout, last)
}

func (u *unit) route(cfg *config.Project, target string) error {
	return u.m.setRoute(context.Background(), gate.Route{ID: cfg.ID, Listen: cfg.Listen(), Target: target, Block: cfg.Update.Block})
}

// switchOver is also where a restarted panel continues a half-done switch.
func (u *unit) switchOver(cfg *config.Project, rel Release, p *process.Proc, next *instance, mark string) error {
	u.step(stepSwitch)
	err := u.route(cfg, next.target())
	if err == nil {
		u.step(stepConfirm)
		err = u.confirm(cfg, p, next)
	}
	if err != nil {
		return u.revert(cfg, p, next, err)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	old, oldProc := u.st.Cur, u.proc
	before := u.st
	u.st.Cur, u.st.Old, u.st.Next, u.st.Slot = next, old, nil, next.Slot
	u.st.Previous, u.st.Release = u.st.Release, rel.ID
	if mark != "" {
		u.st.Saved = mark
	}
	if oldProc == nil || oldProc.Exited() {
		u.st.Old = nil
	}
	if err := u.commitDeployment(store.System); err != nil {
		// Traffic already goes to the new version, so running on with the old
		// record would be worse than trying to save again later.
		u.m.log.Printf("%s：更新已生效，但状态没有写入磁盘（此前版本 %s）", cfg.ID, before.Release)
	}
	u.proc, u.run, u.routed, u.overdue = p, *cfg, true, false
	u.health, u.nextCheck, u.failures = HealthView{}, time.Time{}, 0
	u.usage.reset()
	u.health.set(nil)
	go u.watch(p)
	rel.Deployed = time.Now()
	u.saveRelease(rel)
	if u.st.Old != nil {
		u.update.Step = stepRetire
		u.oldProc, u.oldState = oldProc, "draining"
		go u.retire(oldProc, old, u.run)
	} else {
		u.update.Status, u.update.Step = "done", len(updateSteps)
		go u.prune()
	}
	return nil
}

// confirm asks the public port, as a client would. A plain 200 is not enough:
// the gate must name the new target and the answer must pass the body rule.
func (u *unit) confirm(cfg *config.Project, p *process.Proc, next *instance) (err error) {
	for i := range 5 {
		if i > 0 {
			time.Sleep(500 * time.Millisecond)
		}
		if p.Exited() {
			return errors.New("新版在切换后退出，" + p.ExitText())
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(max(cfg.Health.Timeout, 3)+2)*time.Second)
		err = u.confirmOnce(ctx, cfg, next)
		cancel()
		if err == nil {
			return nil
		}
	}
	return err
}

func (u *unit) confirmOnce(ctx context.Context, cfg *config.Project, next *instance) error {
	if cfg.Health.Type != "http" || cfg.Health.Addr != "" {
		if got := u.m.routeTarget(ctx, cfg.ID); got != next.target() {
			return errors.New("流量入口没有指向新版")
		}
		_, err := probe(ctx, cfg, next.vars())
		return err
	}
	target, status, body, err := u.m.gate.Probe(ctx, cfg.Port, cfg.Health.Path)
	if err != nil {
		return errors.New("固定入口没有响应，" + short(err))
	}
	if target != next.target() {
		return errors.New("固定入口仍由旧版响应")
	}
	_, err = match(cfg, next.vars(), status, body)
	return err
}

func (u *unit) revert(cfg *config.Project, p *process.Proc, next *instance, cause error) error {
	u.mu.Lock()
	back := ""
	if u.st.Cur != nil && u.proc != nil && !u.proc.Exited() {
		back = u.st.Cur.target()
	}
	u.mu.Unlock()
	var err error
	for i := range 5 {
		if err = u.route(cfg, back); err == nil {
			break
		}
		time.Sleep(time.Duration(i+1) * time.Second)
		u.m.ensureGate()
	}
	if err != nil {
		// Nobody knows where traffic goes now. Leave both versions running and
		// keep the record, so that a panel restart can look again.
		return fmt.Errorf("%w。切回旧版时流量入口没有响应，两个版本都已保留，请重启面板后再检查", cause)
	}
	// Set has committed the route, but the candidate may already be serving
	// requests. Keep its slot and files until it finishes, just as on success.
	u.mu.Lock()
	u.routed = back != ""
	u.st.Next = nil
	if p.Exited() {
		removeStopFile(next)
	} else {
		u.adoptDraining(p, next)
	}
	saveErr := u.save()
	u.mu.Unlock()
	if saveErr != nil {
		cause = fmt.Errorf("%w。%v", cause, saveErr)
	}
	if back == "" {
		return fmt.Errorf("%w，原版本已退出，暂时没有可用版本", cause)
	}
	return fmt.Errorf("%w，已切回旧版", cause)
}

// scrap is only for a candidate known never to have received traffic.
func (u *unit) scrap(p *process.Proc, inst *instance) {
	notify(p, inst)
	u.discard(p, inst)
	u.mu.Lock()
	u.st.Next = nil
	u.save()
	u.mu.Unlock()
}

// discard waits briefly for a candidate to exit. It never served a client, so
// ending it by force afterwards loses nothing.
func (u *unit) discard(p *process.Proc, inst *instance) {
	select {
	case <-p.Done():
	case <-time.After(15 * time.Second):
		p.Kill()
	}
	removeStopFile(inst)
}

// retiring rechecks an instance whose identity could not be confirmed at
// startup. Its slot becomes available once the port is free. Callers hold mu.
func (u *unit) retiring() bool {
	if o := u.st.Old; o != nil && u.oldProc == nil && portFree(o.Port) == nil {
		u.st.Old = nil
	}
	return u.st.Old != nil
}

// adoptDraining tracks a retiring instance that has no watcher yet. A normal
// forward switch already has one for the outgoing instance. Callers hold mu.
func (u *unit) adoptDraining(p *process.Proc, inst *instance) {
	u.st.Old, u.oldProc, u.oldState = inst, p, "draining"
	go u.watch(p)
	go u.retire(p, inst, u.run)
}

// retire lets the replaced version finish its requests, then asks it to exit.
// It is never killed automatically.
func (u *unit) retire(p *process.Proc, inst *instance, cfg config.Project) {
	u.m.Changed()
	deadline := time.Now().Add(time.Duration(max(cfg.Update.DrainTimeout, 1)) * time.Second)
	for {
		// A timeout bounds the wait for requests, not for proof that the
		// gate has stopped sending new requests to this instance.
		if n, ok := u.m.inflight(cfg.ID, inst.target()); ok && (n == 0 || !time.Now().Before(deadline)) {
			break
		}
		select {
		case <-u.m.ctx.Done():
			return
		case <-p.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
	u.mu.Lock()
	if u.oldProc != p || p.Exited() || u.m.ctx.Err() != nil {
		u.mu.Unlock()
		return
	}
	u.oldState = "stopping"
	u.mu.Unlock()
	u.m.Changed()
	err := notify(p, inst)
	if err == nil {
		select {
		case <-p.Done():
			return // watch cleans up
		case <-time.After(time.Duration(max(cfg.Stop.Timeout, 1)) * time.Second):
			err = fmt.Errorf("已等待 %d 秒，待退出版本仍在运行", cfg.Stop.Timeout)
		}
	}
	u.mu.Lock()
	defer u.m.Changed()
	defer u.mu.Unlock()
	if u.oldProc == p && !p.Exited() {
		u.oldState = "overdue"
		u.audit(store.System, "待退出版本未停止", err, "")
	}
}

// oldGone completes the update. Callers hold mu.
func (u *unit) oldGone() {
	if u.st.Old != nil {
		removeStopFile(u.st.Old)
	}
	u.oldProc, u.st.Old, u.oldState = nil, nil, ""
	u.save()
	// A reverted candidate also drains here. After a panel restart the
	// outcome is unknown, so defer cleanup until the next successful switch.
	if u.update != nil && u.update.Status == "running" && u.update.Step == stepRetire {
		u.update.Status, u.update.Step = "done", len(updateSteps)
		go u.prune()
	}
}

// resumeUpdate finishes a switch the previous panel had started. Callers hold mu.
func (u *unit) resumeUpdate(p *process.Proc, next *instance) {
	rel, err := u.release(next.Release)
	if err != nil {
		rel = Release{ID: next.Release, Label: next.Release, Created: time.Now()}
	}
	// At startup the unfinished task owns this unit before new operations
	// are accepted. Only recovery can resume a recorded candidate.
	t := u.newTask("继续更新到 "+rel.Label, store.System)
	u.update = &UpdateView{Release: rel.ID, Label: rel.Label, Steps: updateSteps, Step: stepSwitch, Status: "running", Began: time.Now().UnixMilli()}
	cfg := u.cfg
	cfg.Linux = next.Linux
	go func() {
		mark, err := verify(context.Background(), &cfg, p, next, u.savedMark())
		if err == nil {
			err = u.switchOver(&cfg, rel, p, next, mark)
		} else {
			err = u.revert(&cfg, p, next, err)
		}
		u.endUpdate(t, err)
	}()
}

func (u *unit) savedMark() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.st.Saved
}
