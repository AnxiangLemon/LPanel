package manager

import (
	"strconv"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/gate"
)

// Snapshot is pushed to every open browser.
type Snapshot struct {
	Now      int64       `json:"now"`
	System   *SystemView `json:"system"`
	Projects []View      `json:"projects"`
	Gate     *GateView   `json:"gate"`
}

type GateView struct {
	Version       string             `json:"version"`
	UpdateVersion string             `json:"update_version,omitempty"`
	PID           int                `json:"pid"`
	Routes        []gate.RouteStatus `json:"routes"`
}

func gateView(st *gate.Status) *GateView {
	if st == nil {
		return nil
	}
	v := &GateView{Version: st.Version, PID: st.PID, Routes: st.Routes}
	running, exact := st.Revision()
	if exact {
		v.Version = strconv.Itoa(running)
	}
	if running > 0 && running < gate.Version {
		v.UpdateVersion = strconv.Itoa(gate.Version)
	}
	return v
}

type View struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Mode         string        `json:"mode"`
	Port         int           `json:"port"`
	Phase        string        `json:"phase"`
	Reason       string        `json:"reason,omitempty"`
	RetryAt      int64         `json:"retry_at,omitempty"`
	Failures     int           `json:"failures"`
	PortConflict bool          `json:"port_conflict,omitempty"`
	Conflict     *ConflictView `json:"conflict,omitempty"`
	WaitingChild bool          `json:"waiting_child,omitempty"`
	HealthType   string        `json:"health_type"`
	Health       HealthView    `json:"health"`
	PID          int           `json:"pid,omitempty"`
	RunUser      string        `json:"run_user,omitempty"`
	Exe          string        `json:"exe,omitempty"`
	Started      int64         `json:"started,omitempty"`
	CPU          *float64      `json:"cpu"` // null when it cannot be read
	Mem          *uint64       `json:"mem"`
	Task         *TaskView     `json:"task,omitempty"`
	Overdue      bool          `json:"overdue,omitempty"`
	Pending      bool          `json:"pending,omitempty"`
	AutoStart    bool          `json:"auto_start"`
	Updates      bool          `json:"updates"` // rolling updates enabled
	Routed       bool          `json:"routed,omitempty"`
	Slots        []SlotView    `json:"slots,omitempty"`
	Release      string        `json:"release,omitempty"`
	ExeSync      *ExeSyncView  `json:"exe_sync,omitempty"`
	ReleasesRev  uint64        `json:"releases_rev,omitempty"`
	Label        string        `json:"label,omitempty"`
	Saved        string        `json:"saved,omitempty"`
	MarkCleared  bool          `json:"mark_cleared,omitempty"`
	Update       *UpdateView   `json:"update,omitempty"`
	OldOverdue   bool          `json:"old_overdue,omitempty"`
	OldUpgraded  int64         `json:"old_upgraded,omitempty"`
	OldInflight  int64         `json:"old_inflight,omitempty"`
	DrainTimeout int           `json:"drain_timeout,omitempty"`
}

type TaskView struct {
	Name    string `json:"name"`
	User    string `json:"user"`
	Began   int64  `json:"began"`
	Cancel  bool   `json:"cancel,omitempty"`
	Retry   bool   `json:"retry,omitempty"`
	CanKill bool   `json:"can_kill,omitempty"`
}

// SlotView is one of the two internal ports.
type SlotView struct {
	Port    int    `json:"port"`
	State   string `json:"state"` // free, live, boot, drain, idle
	Label   string `json:"label,omitempty"`
	PID     int    `json:"pid,omitempty"`
	Started int64  `json:"started,omitempty"`
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	s := Snapshot{Now: time.Now().UnixMilli(), System: m.system, Gate: gateView(m.gateInfo), Projects: []View{}}
	units := m.units
	m.mu.Unlock()
	for _, u := range units {
		u.mu.Lock()
		v, c := u.viewLocked(), u.conflict
		u.mu.Unlock()
		if v.Conflict != nil && v.Conflict.Blocked == "" {
			if reason := m.listenerProtection(c, c.ancestors); reason != "" {
				v.Conflict.Token, v.Conflict.Blocked = "", reason
			}
		}
		s.Projects = append(s.Projects, v)
	}
	return s
}

func (u *unit) viewLocked() View {
	c := u.cfg
	v := View{
		ID: c.ID, Name: c.Name, Mode: c.Mode, Port: c.Port, Phase: u.phase, Reason: u.reason,
		RetryAt: ms(u.retryAt), Failures: u.failures, PortConflict: u.conflicts > 0 && (u.phase == Backoff || u.phase == Failed),
		HealthType: c.Health.Type, Health: u.health, WaitingChild: u.awaitingChild(),
		Overdue: u.overdue, Pending: u.pending(), AutoStart: c.AutoStart, Updates: c.Update.Enabled,
		Routed: u.routed, Release: u.selectedRelease(), Saved: u.st.Saved,
		MarkCleared: u.st.Cur != nil && u.st.Cur.MarkCleared,
	}
	if c.Mode == config.Watch && v.HealthType == "" {
		v.HealthType = "tcp"
	}
	if x := u.conflict; v.PortConflict && x != nil {
		v.Conflict = &ConflictView{Port: x.port, PID: x.owner.PID, Exe: x.owner.Exe, Token: x.token, Blocked: x.blocked}
	}
	if t := u.task; t != nil && !t.quiet {
		v.Task = &TaskView{Name: t.name, User: t.who.User, Began: ms(t.began), Cancel: t.can, Retry: t.retry, CanKill: t.force != nil || t.waitingExit}
	}
	if p := u.proc; p != nil {
		v.PID, v.Exe, v.Started = p.PID, p.Exe, ms(p.StartedAt)
		v.RunUser = p.RunUser()
		if u.usage.valid {
			cpu, mem := u.usage.CPU, u.usage.Mem
			v.CPU, v.Mem = &cpu, &mem
		}
	}
	if c.Mode == config.Watch {
		return v
	}
	v.ReleasesRev = u.releasesRev.Load()
	v.Label = u.label(v.Release)
	if u.update != nil {
		up := *u.update
		v.Update = &up
	}
	if !c.Update.Enabled {
		return v
	}
	v.DrainTimeout = c.Update.DrainTimeout
	if c.Update.SyncExe {
		v.ExeSync = &ExeSyncView{Status: "pending", CanSync: u.canSyncCurrent()}
		if s := u.currentSync(); s != nil {
			v.ExeSync.Status, v.ExeSync.Message, v.ExeSync.Manual = s.Status, s.Message, s.Manual
		}
	}
	v.OldOverdue = u.oldState == "overdue"
	if u.st.Old != nil && u.oldLoad.Target == u.st.Old.target() {
		v.OldUpgraded, v.OldInflight = u.oldLoad.Upgraded, u.oldLoad.Inflight
	}
	for i, port := range c.Update.Slots {
		s := SlotView{Port: port, State: "free"}
		put := func(in *instance, state string) {
			if in != nil && in.Slot == i {
				s.State, s.Label, s.PID = state, u.label(in.Release), in.PID
			}
		}
		put(u.st.Old, "drain")
		if s.State == "drain" && u.oldProc != nil {
			s.Started = ms(u.oldProc.StartedAt)
		}
		put(u.st.Next, "boot")
		if u.routed {
			put(u.st.Cur, "live")
		} else {
			put(u.st.Cur, "idle")
		}
		v.Slots = append(v.Slots, s)
	}
	return v
}

// label is cached because the list is drawn every two seconds.
func (u *unit) label(id string) string {
	if id == "" {
		return ""
	}
	if l, ok := u.labels[id]; ok {
		return l
	}
	l := id
	if r, err := u.release(id); err == nil {
		l = r.Label
	}
	if u.labels == nil {
		u.labels = map[string]string{}
	}
	u.labels[id] = l
	return l
}
