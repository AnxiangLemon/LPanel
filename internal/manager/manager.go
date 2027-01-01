// Package manager supervises all projects and keeps the gate running.
package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/gate"
	"lpanel/internal/logs"
	"lpanel/internal/process"
	"lpanel/internal/store"
)

type Manager struct {
	Dir     string
	Version string
	Panel   *config.Panel
	Audit   *store.Audit

	log     *log.Logger
	gate    *gate.Client
	service GateService
	gateMu  sync.Mutex // one attempt to start the gate at a time

	ctx    context.Context
	cancel context.CancelFunc
	logWG  sync.WaitGroup

	mu       sync.Mutex
	units    []*unit // replaced, never modified in place
	last     process.Sample
	system   *SystemView
	gateInfo *gate.Status
	subs     map[chan struct{}]bool

	saving  sync.Mutex   // serialises changes to projects.toml
	watched atomic.Int64 // gate process whose exit is being waited for
	viewers atomic.Int32
}

func (m *Manager) data() string { return filepath.Join(m.Dir, "data") }

func New(dir, version string, panel *config.Panel, svc GateService, lg *log.Logger) (*Manager, error) {
	list, err := config.LoadProjects(dir)
	if err != nil {
		return nil, err
	}
	m := &Manager{Dir: dir, Version: version, Panel: panel, log: lg, service: svc, subs: map[chan struct{}]bool{}}
	m.Audit = store.NewAudit(m.data())
	if m.gate, err = gate.NewClient(m.data()); err != nil {
		return nil, err
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.last = process.ReadSample(dir)
	m.dropUnfinishedUploads()
	var routes map[string]string // nil when the gate's actual state is unknown
	if slices.ContainsFunc(list, func(p config.Project) bool { return p.Update.Enabled }) {
		// Where traffic goes now decides how an unfinished update continues.
		if err := m.ensureGate(); err != nil {
			lg.Printf("流量入口：%v", err)
		}
		if st, err := m.gate.Status(m.ctx); err == nil {
			routes = make(map[string]string, len(st.Routes))
			for _, r := range st.Routes {
				routes[r.ID] = r.Target
				// config.toml may have changed while the panel was stopped.
				if !slices.Equal(r.Trust, panel.Gate.TrustedProxies) {
					if err := m.setRoute(m.ctx, r.Route); err != nil {
						lg.Printf("流量入口：%s 更新可信代理：%v", r.ID, err)
					}
				}
			}
		}
	}
	// A resumed deployment can already need to check other projects' paths.
	for _, p := range list {
		m.units = append(m.units, &unit{m: m, id: p.ID, cfg: p})
	}
	for _, u := range m.units {
		u.resume(routes)
	}
	go m.loop()
	m.logWG.Go(m.rotateLoop)
	return m, nil
}

// Close stops supervising. Programs and the gate keep running.
func (m *Manager) Close() {
	m.cancel()
	m.logWG.Wait()
	for _, u := range m.all() {
		u.mu.Lock()
		u.unschedule()
		u.mu.Unlock()
		u.restartWG.Wait()
		u.copyWG.Wait()
	}
}

func (m *Manager) all() []*unit {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.units
}

func (m *Manager) find(id string) (*unit, error) {
	for _, u := range m.all() {
		if u.id == id {
			return u, nil
		}
	}
	return nil, errors.New("找不到这个项目")
}

func (m *Manager) loop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var sampled, gated time.Time
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-tick.C:
		}
		now := time.Now()
		for _, u := range m.all() {
			u.tick(now)
		}
		every := 10 * time.Second
		if m.viewers.Load() > 0 {
			every = 2 * time.Second
		}
		if now.Sub(sampled) >= every-100*time.Millisecond {
			sampled = now
			m.sample(now)
			m.Changed()
		}
		if now.Sub(gated) >= 2*time.Second {
			gated = now
			m.watchGate()
		}
	}
}

// Changed wakes everyone who displays the state.
func (m *Manager) Changed() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for c := range m.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// Subscribe also raises the sampling rate while somebody is looking.
func (m *Manager) Subscribe() (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	c <- struct{}{}
	m.mu.Lock()
	m.subs[c] = true
	m.mu.Unlock()
	m.viewers.Add(1)
	return c, func() {
		m.viewers.Add(-1)
		m.mu.Lock()
		delete(m.subs, c)
		m.mu.Unlock()
	}
}

// Operations called by the web interface.

func (m *Manager) with(id string, f func(*unit) error) error {
	u, err := m.find(id)
	if err != nil {
		return err
	}
	return f(u)
}

func (m *Manager) Start(id string, who store.Actor) error {
	return m.with(id, func(u *unit) error { return u.start(who) })
}
func (m *Manager) Stop(id string, who store.Actor) error {
	return m.with(id, func(u *unit) error { return u.stop(who, false) })
}
func (m *Manager) ClearFailure(id string, who store.Actor) error {
	return m.with(id, func(u *unit) error { return u.stop(who, true) })
}
func (m *Manager) Restart(id string, who store.Actor) error {
	return m.with(id, func(u *unit) error { return u.restart(who) })
}
func (m *Manager) Kill(id string, who store.Actor, old bool) error {
	return m.KillIf(id, who, old, nil)
}
func (m *Manager) KillIf(id string, who store.Actor, old bool, target *KillTarget) error {
	return m.with(id, func(u *unit) error { return u.kill(who, old, target) })
}
func (m *Manager) Cancel(id string) error {
	return m.with(id, func(u *unit) error { return u.cancelTask() })
}
func (m *Manager) Deploy(id string, who store.Actor, release string) error {
	return m.with(id, func(u *unit) error { return u.deploy(who, release) })
}

// Forget lets the next launch establish a new data mark. The current run
// can keep serving and passing checks, even across a panel restart.
func (m *Manager) Forget(id string, who store.Actor) error {
	return m.with(id, func(u *unit) error {
		u.mu.Lock()
		defer u.mu.Unlock()
		// A launch or switch may already have used the old mark.
		if err := u.canBegin(); err != nil {
			return err
		}
		if u.phase == Unknown {
			return errors.New(u.reason)
		}
		saved := u.st.Saved
		if saved == "" {
			return nil
		}
		cur := u.st.Cur
		if cur == nil && u.previous != nil {
			cur = u.previous.inst // a child may still take over this run
		}
		u.st.Saved = ""
		if cur != nil {
			cur.MarkCleared = true
		}
		err := u.save()
		if err != nil {
			u.st.Saved = saved
			if cur != nil {
				cur.MarkCleared = false
			}
		} else {
			u.nextCheck = time.Time{}
			m.Changed()
		}
		u.audit(who, "清除数据标识", err, "")
		return err
	})
}

func (m *Manager) Project(id string) (config.Project, error) {
	u, err := m.find(id)
	if err != nil {
		return config.Project{}, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.cfg, nil
}

// Use exactly the same selection rules when checking the source file and
// saving the edit. Changing a direct program path explicitly picks a new file.
func (u *unit) changesProgram(p config.Project) bool {
	return filepath.Base(p.Exe) != filepath.Base(u.cfg.Exe) || u.st.DirectRelease && p.Exe != u.cfg.Exe
}

func (u *unit) hasManagedProgram(p config.Project) bool {
	u.mu.Lock()
	id := u.st.Release
	if u.changesProgram(p) || !p.Update.Enabled && !u.st.DirectRelease {
		id = ""
	}
	u.mu.Unlock()
	if id == "" {
		return false
	}
	if _, err := u.release(id); err != nil {
		return false
	}
	_, err := inspectProgram(u.exeIn(p, id))
	return err == nil
}

// Put adds a project (empty ID) or replaces its settings.
func (m *Manager) Put(p config.Project, who store.Actor) (string, error) {
	m.saving.Lock()
	defer m.saving.Unlock()
	var u *unit
	if p.ID == "" {
		p.ID = config.NewID(p.Name, func(id string) bool {
			_, err := m.find(id)
			_, e1 := os.Stat(filepath.Join(m.data(), "project-"+id+".json"))
			_, e2 := os.Stat(filepath.Join(m.Dir, "releases", id))
			return err == nil || e1 == nil || e2 == nil
		})
	} else {
		var err error
		if u, err = m.find(p.ID); err != nil {
			return "", err
		}
	}
	p.Normalize()
	if err := p.Validate(); err != nil {
		return "", err
	}
	if p.Update.Enabled && p.Update.SyncExe {
		if err := validateExeTarget(m.Dir, p.Exe); err != nil {
			return "", err
		}
	}
	if p.Mode != config.Watch {
		if u == nil || !u.hasManagedProgram(p) {
			if st, err := os.Stat(p.Exe); err != nil || st.IsDir() {
				return "", fmt.Errorf("找不到可执行文件：%s", p.Exe)
			}
		}
		if st, err := os.Stat(p.Workdir); err != nil || !st.IsDir() {
			return "", fmt.Errorf("工作目录不存在：%s", p.Workdir)
		}
	}
	units := m.all()
	list := make([]config.Project, 0, len(units)+1)
	for _, o := range units {
		o.mu.Lock()
		c := o.cfg
		o.mu.Unlock()
		if o == u {
			c = p
		} else if err := clash(p, c); err != nil {
			return "", err
		}
		list = append(list, c)
	}
	action := "修改设置"
	if u == nil {
		action = "添加项目"
		list = append(list, p)
		u = &unit{m: m, id: p.ID, cfg: p, run: p, phase: Stopped}
		if p.Mode == config.Watch {
			u.phase = Offline
		}
		defer func() {
			if u != nil {
				m.mu.Lock()
				m.units = append(slices.Clone(m.units), u)
				m.mu.Unlock()
			}
			m.Changed()
		}()
		if err := config.SaveProjects(m.Dir, list); err != nil {
			u = nil
			return "", err
		}
	} else {
		if err := u.configure(p, func() error { return config.SaveProjects(m.Dir, list) }); err != nil {
			return "", err
		}
		m.Changed()
	}
	u.audit(who, action, nil, p.Name)
	return p.ID, nil
}

// Even a deleted executable can be recreated by a sync. Check its directory
// too, in case the same location is registered via different aliases.
func sameProgramPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	equal := func(a, b string) bool {
		return a == b || runtime.GOOS == "windows" && strings.EqualFold(a, b)
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if equal(a, b) {
		return true
	}
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	if errX == nil && errY == nil {
		return os.SameFile(x, y)
	}
	if !equal(filepath.Base(a), filepath.Base(b)) {
		return false
	}
	x, errX = os.Stat(filepath.Dir(a))
	y, errY = os.Stat(filepath.Dir(b))
	return errX == nil && errY == nil && os.SameFile(x, y)
}

// clash checks resources managed by two projects.
func clash(a, b config.Project) error {
	if a.Mode == config.Watch || b.Mode == config.Watch {
		return nil
	}
	if (a.Update.Enabled && a.Update.SyncExe || b.Update.Enabled && b.Update.SyncExe) && sameProgramPath(a.Exe, b.Exe) {
		return fmt.Errorf("同步主程序时不能与项目“%s”共用原程序路径", b.Name)
	}
	ports := func(p config.Project) []int {
		if p.Port == 0 {
			return nil
		}
		if p.Update.Enabled {
			return append([]int{p.Port}, p.Update.Slots...)
		}
		return []int{p.Port}
	}
	for _, x := range ports(a) {
		if slices.Contains(ports(b), x) {
			return fmt.Errorf("端口 %d 已被项目“%s”使用", x, b.Name)
		}
	}
	return nil
}

// Remove forgets a stopped project. Its files, logs and versions stay.
func (m *Manager) Remove(id string, who store.Actor) error {
	m.saving.Lock()
	defer m.saving.Unlock()
	u, err := m.find(id)
	if err != nil {
		return err
	}
	var list []config.Project
	var rest []*unit
	for _, o := range m.all() {
		if o != u {
			o.mu.Lock()
			list = append(list, o.cfg)
			o.mu.Unlock()
			rest = append(rest, o)
		}
	}
	// Keep the retry timer valid until the removal is durable. A callback
	// that has already fired waits here and checks the deadline again.
	u.lockForChange()
	if u.st.Next != nil && u.task == nil {
		u.mu.Unlock()
		return errUnresolved
	}
	if u.phase == Unknown {
		u.mu.Unlock()
		return errors.New(u.reason)
	}
	if u.awaitingChild() {
		u.mu.Unlock()
		return errChildPending
	}
	if u.cfg.Mode != config.Watch && (u.proc != nil || u.retiring() || u.task != nil || u.followListener()) {
		u.mu.Unlock()
		return errors.New("请先停止项目")
	}
	err = config.SaveProjects(m.Dir, list)
	if err == nil {
		u.unschedule()
		u.removed = true
	}
	u.mu.Unlock()
	if err == nil {
		m.dropRoute(m.ctx, id)
		os.Remove(u.statePath())
		m.mu.Lock()
		m.units = rest
		m.mu.Unlock()
	}
	u.audit(who, "移除项目", err, u.cfg.Name)
	m.Changed()
	return err
}

func (m *Manager) LogSources(id string) ([]logs.Source, error) {
	u, err := m.find(id)
	if err != nil {
		return nil, err
	}
	return u.logSources(), nil
}

func (m *Manager) History(id string) ([]Point, error) {
	u, err := m.find(id)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]Point{}, u.usage.points...), nil
}

func (m *Manager) Releases(id string) ([]Release, error) {
	u, err := m.find(id)
	if err != nil {
		return nil, err
	}
	list := u.loadReleases()
	u.mu.Lock()
	defer u.mu.Unlock()
	used := u.protected()
	for i := range list {
		list[i].State = used[list[i].ID]
	}
	return list, nil
}

func (m *Manager) Upload(id string, who store.Actor, in io.Reader, name, label string) (Release, error) {
	return m.UploadSized(id, who, in, name, label, -1)
}

func (m *Manager) UploadSized(id string, who store.Actor, in io.Reader, name, label string, size int64) (Release, error) {
	u, err := m.find(id)
	if err != nil {
		return Release{}, err
	}
	u.mu.Lock()
	cfg, busy := u.cfg, u.uploading
	if cfg.Mode == config.Watch || u.removed {
		u.mu.Unlock()
		return Release{}, errors.New("仅托管项目可以上传版本")
	}
	if !busy {
		u.uploading = true
	}
	u.mu.Unlock()
	if busy {
		return Release{}, errors.New("正在接收另一个文件，请稍后再试")
	}
	defer func() { u.mu.Lock(); u.uploading = false; u.mu.Unlock() }()
	var r Release
	// Content-Length is an early check only. The streaming limits also apply
	// to chunked requests and clients that misreport the size.
	if size > maxUpload {
		err = errors.New("文件超过 2 GB")
	} else if size > 0 {
		if err = os.MkdirAll(u.releaseRoot(), 0o755); err == nil {
			err = (&diskBudget{dir: u.releaseRoot()}).reserve(uint64(size))
		}
	}
	if err == nil {
		r, err = u.importFile(cfg, in, name, label)
	}
	detail := ""
	if err == nil {
		detail = r.Label + "，SHA256 " + r.SHA256[:12]
		if r.Reused {
			detail += "，与已有版本相同，未新建"
		}
	}
	u.audit(who, "上传新版", err, detail)
	return r, err
}

func (m *Manager) DeleteRelease(id string, who store.Actor, rid string) error {
	return m.with(id, func(u *unit) error {
		r, err := u.release(rid)
		if err != nil {
			return err
		}
		u.mu.Lock()
		defer u.mu.Unlock()
		if !u.canRemoveRelease(rid) {
			return errors.New("这个版本正在使用或可以回退，不能删除")
		}
		err = u.removeRelease(rid)
		u.audit(who, "删除版本", err, r.Label)
		return err
	})
}
