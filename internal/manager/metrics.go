package manager

import (
	"path/filepath"
	"runtime"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/logs"
	"lpanel/internal/process"
)

// meter turns counters into rates and keeps half an hour of history.
type meter struct {
	cpuTime time.Duration
	at      time.Time
	valid   bool
	CPU     float64 // percent of the whole machine
	Mem     uint64
	points  []Point
	pointAt time.Time
}

type Point struct {
	T   int64   `json:"t"`
	CPU float64 `json:"cpu"`
	Mem uint64  `json:"mem"`
}

const (
	pointEvery = 10 * time.Second
	maxPoints  = 180
)

func (m *meter) reset() { m.valid, m.at = false, time.Time{} }

func (m *meter) read(p *process.Proc, now time.Time) {
	cpu, mem, ok := p.Usage()
	if !ok {
		m.reset()
		return
	}
	if dt := now.Sub(m.at); !m.at.IsZero() && dt > 0 {
		m.CPU = round1(min(100, max(0, float64(cpu-m.cpuTime)/float64(dt)/float64(runtime.NumCPU())*100)))
		m.Mem, m.valid = mem, true
		m.record(now, m.CPU, mem)
	}
	m.cpuTime, m.at = cpu, now
}

func (m *meter) record(now time.Time, cpu float64, mem uint64) {
	if now.Sub(m.pointAt) < pointEvery-time.Second {
		return
	}
	m.pointAt = now
	m.points = append(m.points, Point{now.UnixMilli(), cpu, mem})
	if len(m.points) > maxPoints {
		m.points = append(m.points[:0], m.points[1:]...)
	}
}

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }

// SystemView describes the machine itself.
type SystemView struct {
	CPU       float64 `json:"cpu"`
	MemUsed   uint64  `json:"mem_used"`
	MemTotal  uint64  `json:"mem_total"`
	DiskUsed  uint64  `json:"disk_used"`
	DiskTotal uint64  `json:"disk_total"`
	NetIn     uint64  `json:"net_in"` // bytes per second
	NetOut    uint64  `json:"net_out"`
}

func (m *Manager) sample(now time.Time) {
	s := process.ReadSample(m.Dir)
	m.mu.Lock()
	if p := m.last; !p.At.IsZero() {
		v := SystemView{MemUsed: s.MemUsed, MemTotal: s.MemTotal, DiskUsed: s.DiskUsed, DiskTotal: s.DiskTotal}
		if d := s.CPUTotal - p.CPUTotal; s.CPUTotal > p.CPUTotal && s.CPUBusy >= p.CPUBusy {
			v.CPU = round1(float64(s.CPUBusy-p.CPUBusy) / float64(d) * 100)
		}
		if sec := s.At.Sub(p.At).Seconds(); sec > 0 && s.NetIn >= p.NetIn && s.NetOut >= p.NetOut {
			v.NetIn, v.NetOut = uint64(float64(s.NetIn-p.NetIn)/sec), uint64(float64(s.NetOut-p.NetOut)/sec)
		}
		m.system = &v
	}
	m.last = s
	units := m.units
	m.mu.Unlock()
	for _, u := range units {
		u.mu.Lock()
		if u.proc != nil && !u.proc.Exited() {
			u.usage.read(u.proc, now)
		}
		u.mu.Unlock()
	}
}

func (m *Manager) rotate() {
	size := int64(m.Panel.Logs.MaxSizeMB) << 20
	for _, u := range m.all() {
		u.mu.Lock()
		path := u.consolePath(u.cfg)
		u.mu.Unlock()
		if path == "" {
			continue
		}
		if err := logs.Rotate(path, size, m.Panel.Logs.Keep); err != nil {
			m.log.Printf("轮转 %s 失败：%v", filepath.Base(path), err)
		}
	}
}

func (u *unit) logSources() []logs.Source {
	u.mu.Lock()
	cfg := u.cfg
	u.mu.Unlock()
	console := u.consolePath(cfg)
	if cfg.Mode == config.Watch {
		console = ""
	}
	return logs.Sources(console, cfg.Logs.Files)
}
