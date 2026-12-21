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

func systemUsage(p, s process.Sample) *SystemView {
	v := SystemView{MemUsed: s.MemUsed, MemTotal: s.MemTotal, DiskUsed: s.DiskUsed, DiskTotal: s.DiskTotal}
	if d := s.CPUTotal - p.CPUTotal; s.CPUTotal > p.CPUTotal && s.CPUBusy >= p.CPUBusy {
		v.CPU = round1(float64(s.CPUBusy-p.CPUBusy) / float64(d) * 100)
	}
	if sec := s.At.Sub(p.At).Seconds(); sec > 0 && s.NetIn >= p.NetIn && s.NetOut >= p.NetOut {
		v.NetIn, v.NetOut = uint64(float64(s.NetIn-p.NetIn)/sec), uint64(float64(s.NetOut-p.NetOut)/sec)
	}
	return &v
}

func (m *Manager) sample(now time.Time) {
	s := process.ReadSample(m.Dir)
	m.mu.Lock()
	m.system = systemUsage(m.last, s)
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

// One worker keeps slow disk I/O out of the supervision loop. Wait between
// completed passes so a slow rotation never queues up another one.
func (m *Manager) rotateLoop() {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	warned := false
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-timer.C:
			over := m.rotate()
			if over && !warned {
				m.log.Print("当前控制台输出已超过 max_total_mb，保留活动日志，待下次轮转后清理")
			}
			warned = over
			timer.Reset(10 * time.Second)
		}
	}
}

func (m *Manager) rotate() bool {
	cfg := m.Panel.Logs
	size := int64(cfg.MaxSizeMB) << 20
	names := make(map[string]bool)
	for _, u := range m.all() {
		if m.ctx.Err() != nil {
			return false
		}
		u.mu.Lock()
		path := u.consolePath(u.cfg)
		u.mu.Unlock()
		if path == "" {
			continue
		}
		if cfg.MaxTotalMB > 0 {
			names[filepath.Base(path)] = true
		}
		if err := logs.RotateContext(m.ctx, path, size, cfg.Keep); err != nil && m.ctx.Err() == nil {
			m.log.Printf("轮转 %s 失败：%v", filepath.Base(path), err)
		}
	}
	if len(names) == 0 || m.ctx.Err() != nil {
		return false
	}
	over, err := logs.TrimArchives(m.ctx, filepath.Join(m.Dir, "logs"), names, int64(cfg.MaxTotalMB)<<20)
	if err != nil && m.ctx.Err() == nil {
		m.log.Printf("清理控制台日志归档失败：%v", err)
	}
	return over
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
