package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func Interactive() bool {
	in, _ := svc.IsWindowsService()
	return !in
}

// Run hands control to the service manager when started by it.
func Run(name string, run func(context.Context) error) (bool, error) {
	if in, _ := svc.IsWindowsService(); !in {
		return false, nil
	}
	h := &handler{run: run}
	if err := svc.Run(name, h); err != nil {
		return true, err
	}
	return true, h.err
}

type handler struct {
	run func(context.Context) error
	err error
}

func (h *handler) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.run(ctx) }()
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case h.err = <-done:
			if h.err != nil {
				return true, 1 // counts as a failure, so the restart rule applies
			}
			return false, 0
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				st <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				st <- svc.Status{State: svc.StopPending, WaitHint: 20000}
				cancel()
				select {
				case h.err = <-done:
				case <-time.After(20 * time.Second):
				}
				return false, 0
			}
		}
	}
}

func elevated() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("请在“以管理员身份运行”的命令行中执行")
	}
	return nil
}

func connect() (*mgr.Mgr, error) {
	if err := elevated(); err != nil {
		return nil, err
	}
	return mgr.Connect()
}

// Install registers the panel (starts with Windows) and the gate (started by
// the panel only when a project uses rolling updates).
func Install(dir, panelExe, gateExe string) error {
	m, err := connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	list := []struct {
		name, exe, desc string
		args            []string
		start           uint32
	}{
		{PanelName, panelExe, "LPanel 管理面板：守护程序、查看日志、平滑更新", []string{"--dir", dir}, mgr.StartAutomatic},
		{GateName, gateExe, "LPanel 流量入口：平滑更新时转发请求，由面板按需启动", []string{"gate", "--dir", dir}, mgr.StartManual},
	}
	for _, s := range list {
		if old, err := m.OpenService(s.name); err == nil {
			old.Close()
			return fmt.Errorf("服务 %s 已存在，请先运行 LPanel service uninstall", s.name)
		}
	}
	for _, s := range list {
		srv, err := m.CreateService(s.name, s.exe, mgr.Config{
			DisplayName: s.name, Description: s.desc, StartType: s.start, DelayedAutoStart: false,
		}, s.args...)
		if err != nil {
			return fmt.Errorf("注册服务 %s 失败：%w", s.name, err)
		}
		err = srv.SetRecoveryActions([]mgr.RecoveryAction{
			{Type: mgr.ServiceRestart, Delay: 3 * time.Second},
			{Type: mgr.ServiceRestart, Delay: 10 * time.Second},
			{Type: mgr.ServiceRestart, Delay: 60 * time.Second},
		}, 24*3600)
		if err == nil {
			err = srv.SetRecoveryActionsOnNonCrashFailures(true)
		}
		srv.Close()
		if err != nil {
			return fmt.Errorf("设置服务 %s 的自动恢复失败：%w", s.name, err)
		}
	}
	return nil
}

// Uninstall stops and removes both services and reports whether the gate was
// running. Managed programs keep running.
func Uninstall(force bool) (bool, error) {
	m, err := connect()
	if err != nil {
		return false, err
	}
	defer m.Disconnect()
	gate := false
	if s, err := m.OpenService(GateName); err == nil {
		st, err := s.Query()
		gate = err == nil && st.State != svc.Stopped
		s.Close()
	}
	if gate && !force {
		return false, ErrGateRunning
	}
	var errs []error
	for _, name := range []string{PanelName, GateName} {
		s, err := m.OpenService(name)
		if err != nil {
			continue
		}
		s.Control(svc.Stop)
		wait(s, svc.Stopped, 30*time.Second)
		if err := s.Delete(); err != nil {
			errs = append(errs, fmt.Errorf("删除服务 %s 失败：%w", name, err))
		}
		s.Close()
	}
	return gate, errors.Join(errs...)
}

func wait(s *mgr.Service, state svc.State, d time.Duration) error {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == state {
			return nil
		}
	}
	return errors.New("等待超时")
}

func control(name string, start bool) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("服务 %s 未安装", name)
	}
	defer s.Close()
	if start {
		if st, err := s.Query(); err == nil && st.State == svc.Running {
			return nil
		}
		if err := s.Start(); err != nil {
			return fmt.Errorf("启动服务 %s 失败：%w", name, err)
		}
		return wait(s, svc.Running, 20*time.Second)
	}
	if _, err := s.Control(svc.Stop); err != nil {
		if st, e := s.Query(); e == nil && st.State == svc.Stopped {
			return nil
		}
		return fmt.Errorf("停止服务 %s 失败：%w", name, err)
	}
	return wait(s, svc.Stopped, 30*time.Second)
}

func Start(name string) error { return control(name, true) }
func Stop(name string) error  { return control(name, false) }

func Status() string {
	m, err := mgr.Connect()
	if err != nil {
		return err.Error()
	}
	defer m.Disconnect()
	out := ""
	names := map[svc.State]string{svc.Stopped: "已停止", svc.StartPending: "正在启动", svc.StopPending: "正在停止", svc.Running: "运行中"}
	for _, name := range []string{PanelName, GateName} {
		state := "未安装"
		if s, err := m.OpenService(name); err == nil {
			if st, err := s.Query(); err == nil {
				state = names[st.State]
			}
			s.Close()
		}
		out += fmt.Sprintf("%-11s %s\n", name, state)
	}
	return out
}

func Installed(name string) bool {
	m, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return false
	}
	s.Close()
	return true
}
