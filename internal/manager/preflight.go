package manager

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"lpanel/internal/config"
	"lpanel/internal/process"
)

// Preflight reports a point-in-time estimate. Resource pressure is advisory:
// the new process need not have the same footprint as the running one.
type Preflight struct {
	Summary  string   `json:"summary"`
	Warnings []string `json:"warnings"`
}

func (m *Manager) Preflight(id, rid string) (Preflight, error) {
	u, err := m.find(id)
	if err != nil {
		return Preflight{}, err
	}
	_, _, report, err := u.checkDeployment(rid)
	return report, err
}

// A new account or dependency must be usable before a restart takes the
// existing process off line. Never import a new version during this check.
func (u *unit) checkRestart(cfg config.Project, rid string) error {
	exe := cfg.Exe
	if cfg.Update.Enabled || rid != "" {
		if rid != "" {
			if _, err := u.release(rid); err != nil {
				return err
			}
			exe = u.exeIn(cfg, rid)
		} else if err := checkFirstImport(cfg); err != nil {
			return err
		}
		if _, err := inspectProgram(exe); err != nil {
			return err
		}
		if err := checkReleaseFiles(cfg, exe); err != nil {
			return err
		}
	}
	return checkLaunchAccess(cfg, exe)
}

func checkFirstImport(cfg config.Project) error {
	for _, name := range cfg.Update.RequiredFiles {
		if name != filepath.Base(cfg.Exe) {
			return fmt.Errorf("首次导入只包含主程序，缺少必需文件 %s，请先上传完整压缩包并切换到该版本", name)
		}
	}
	return nil
}

// Called both for the preview and at deployment. Do not hold the project lock
// while consulting the OS account database or accessing the release files.
func (u *unit) checkDeployment(rid string) (config.Project, Release, Preflight, error) {
	u.mu.Lock()
	cfg, rss := u.cfg, uint64(0)
	if cfg.Update.Enabled && u.proc != nil && u.usage.valid {
		rss = u.usage.Mem
	}
	u.mu.Unlock()
	if cfg.Mode == config.Watch {
		return cfg, Release{}, Preflight{}, errors.New("仅监控的项目不能发布版本")
	}
	rel, err := u.release(rid)
	if err != nil {
		return cfg, rel, Preflight{}, err
	}
	exe := u.exeIn(cfg, rid)
	if rel.Platform, err = inspectProgram(exe); err != nil {
		return cfg, rel, Preflight{}, err
	}
	if err := checkReleaseFiles(cfg, exe); err != nil {
		return cfg, rel, Preflight{}, err
	}
	if err := checkLaunchAccess(cfg, exe); err != nil {
		return cfg, rel, Preflight{}, err
	}
	free, diskErr := diskAvailable(filepath.Dir(exe))
	if diskErr == nil && free == 0 {
		return cfg, rel, Preflight{}, errors.New("版本目录磁盘已满，请清理后重试")
	}
	u.m.mu.Lock()
	system, last := u.m.system, u.m.last
	u.m.mu.Unlock()
	if system == nil {
		// A deployment can arrive before the first periodic snapshot.
		system = systemUsage(last, process.ReadSample(u.m.Dir))
	}
	return cfg, rel, resourceReport(system, rss, free, diskErr), nil
}

func resourceReport(system *SystemView, rss, free uint64, diskErr error) Preflight {
	r := Preflight{Warnings: []string{}}
	var parts []string
	if system != nil {
		parts = append(parts, fmt.Sprintf("CPU %.0f%%", system.CPU))
		if system.CPU >= 90 {
			r.Warnings = append(r.Warnings, "CPU 使用率较高，新版启动可能变慢。")
		}
		if system.MemTotal > 0 {
			avail := system.MemTotal - min(system.MemTotal, system.MemUsed)
			parts = append(parts, fmt.Sprintf("可用内存 %d MiB", avail>>20))
			if rss > avail {
				r.Warnings = append(r.Warnings, "可用内存低于当前主进程占用，新旧版本同时运行时可能内存不足。")
			} else if avail < system.MemTotal/10 {
				r.Warnings = append(r.Warnings, "可用内存不足 10%，请确认有足够内存启动新版。")
			}
		}
	} else {
		parts = append(parts, "CPU 和内存采样中")
	}
	if diskErr == nil {
		parts = append(parts, fmt.Sprintf("可用磁盘 %d MiB", free>>20))
		if free < 64<<20 {
			r.Warnings = append(r.Warnings, "版本目录可用空间不足 64 MiB，建议先清理磁盘。")
		}
	} else {
		r.Warnings = append(r.Warnings, "无法读取版本目录所在磁盘的剩余空间。")
	}
	r.Summary = strings.Join(parts, " · ")
	return r
}

// Check only files explicitly required by this project, relative to the
// selected release, never the shared working directory or another release.
func checkReleaseFiles(cfg config.Project, exe string) error {
	if err := cfg.Update.ValidateRelease(); err != nil {
		return err
	}
	if st, err := os.Stat(cfg.Workdir); err != nil || !st.IsDir() {
		return fmt.Errorf("工作目录不存在或无法访问：%s", cfg.Workdir)
	}
	if len(cfg.Update.RequiredFiles) == 0 {
		return nil
	}
	root, err := os.OpenRoot(filepath.Dir(exe))
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range cfg.Update.RequiredFiles {
		st, err := root.Stat(filepath.FromSlash(name))
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("版本缺少必需文件或文件不可用：%s，请上传包含该文件的完整压缩包", name)
		}
	}
	return nil
}
