package manager

import (
	"time"

	"lpanel/internal/config"
	"lpanel/internal/gate"
)

// Snapshot is pushed to every open browser.
type Snapshot struct {
	Now      int64        `json:"now"`
	System   *SystemView  `json:"system"`
	Projects []View       `json:"projects"`
	Gate     *gate.Status `json:"gate"`
}

type View struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Mode         string      `json:"mode"`
	Port         int         `json:"port"`
	Phase        string      `json:"phase"`
	Reason       string      `json:"reason,omitempty"`
	RetryAt      int64       `json:"retry_at,omitempty"`
	Failures     int         `json:"failures"`
	HealthType   string      `json:"health_type"`
	Health       HealthView  `json:"health"`
	PID          int         `json:"pid,omitempty"`
	Exe          string      `json:"exe,omitempty"`
	Started      int64       `json:"started,omitempty"`
	CPU          *float64    `json:"cpu"` // null when it cannot be read
	Mem          *uint64     `json:"mem"`
	Task         *TaskView   `json:"task,omitempty"`
	Overdue      bool        `json:"overdue,omitempty"`
	Pending      bool        `json:"pending,omitempty"`
	AutoStart    bool        `json:"auto_start"`
	Updates      bool        `json:"updates"` // rolling updates enabled
	Routed       bool        `json:"routed,omitempty"`
	Slots        []SlotView  `json:"slots,omitempty"`
	Release      string      `json:"release,omitempty"`
	ReleasesRev  uint64      `json:"releases_rev,omitempty"`
	Label        string      `json:"label,omitempty"`
	Saved        string      `json:"saved,omitempty"`
	Update       *UpdateView `json:"update,omitempty"`
	OldOverdue   bool        `json:"old_overdue,omitempty"`
	OldUpgraded  int64       `json:"old_upgraded,omitempty"`
	OldInflight  int64       `json:"old_inflight,omitempty"`
	DrainTimeout int         `json:"drain_timeout,omitempty"`
}

type TaskView struct {
	Name   string `json:"name"`
	User   string `json:"user"`
	Began  int64  `json:"began"`
	Cancel bool   `json:"cancel,omitempty"`
}

// SlotView is one of the two internal ports.
type SlotView struct {
	Port  int    `json:"port"`
	State string `json:"state"` // free, live, boot, drain, idle
	Label string `json:"label,omitempty"`
	PID   int    `json:"pid,omitempty"`
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	s := Snapshot{Now: time.Now().UnixMilli(), System: m.system, Gate: m.gateInfo, Projects: []View{}}
	units := m.units
	m.mu.Unlock()
	for _, u := range units {
		s.Projects = append(s.Projects, u.view())
	}
	return s
}

func (u *unit) view() View {
	u.mu.Lock()
	defer u.mu.Unlock()
	c := u.cfg
	v := View{
		ID: c.ID, Name: c.Name, Mode: c.Mode, Port: c.Port, Phase: u.phase, Reason: u.reason,
		RetryAt: ms(u.retryAt), Failures: u.failures, HealthType: c.Health.Type, Health: u.health,
		Overdue: u.overdue, Pending: u.pending(), AutoStart: c.AutoStart, Updates: c.Update.Enabled,
		Routed: u.routed, Release: u.st.Release, Saved: u.st.Saved,
	}
	if c.Mode == config.Watch && v.HealthType == "" {
		v.HealthType = "tcp"
	}
	if t := u.task; t != nil && !t.quiet {
		v.Task = &TaskView{t.name, t.who.User, ms(t.began), t.can}
	}
	if p := u.proc; p != nil {
		v.PID, v.Exe, v.Started = p.PID, p.Exe, ms(p.StartedAt)
		if u.usage.valid {
			cpu, mem := u.usage.CPU, u.usage.Mem
			v.CPU, v.Mem = &cpu, &mem
		}
	}
	if !c.Update.Enabled {
		return v
	}
	v.DrainTimeout = c.Update.DrainTimeout
	v.ReleasesRev = u.releasesRev.Load()
	v.Label = u.label(u.st.Release)
	if u.update != nil {
		up := *u.update
		v.Update = &up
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
