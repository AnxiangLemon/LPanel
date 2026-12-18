package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func Interactive() bool { return os.Getenv("INVOCATION_ID") == "" }

// Run is a no-op: systemd runs the program like any other.
func Run(string, func(context.Context) error) (bool, error) { return false, nil }

// unitDir can be moved to /run/systemd/system for a trial that leaves no files.
func unitDir() string {
	if d := os.Getenv("LPANEL_SYSTEMD_DIR"); d != "" {
		return d
	}
	return "/etc/systemd/system"
}

func unit(name string) string { return unitDir() + "/" + strings.ToLower(name) + ".service" }

func quote(s string) string {
	if strings.ContainsAny(s, " \t\"\\") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
	}
	return s
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s：%s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return nil
}

// Install writes two units. KillMode=process makes systemd stop only the
// panel itself; the programs it started keep running and are adopted again.
func Install(dir, panelExe, gateExe string) error {
	if os.Geteuid() != 0 {
		return errors.New("请用 root 运行（sudo）")
	}
	for _, n := range []string{PanelName, GateName} {
		if _, err := os.Stat(unit(n)); err == nil {
			return fmt.Errorf("%s 已存在，请先运行 LPanel service uninstall", unit(n))
		}
	}
	panel := fmt.Sprintf(`[Unit]
Description=LPanel 管理面板
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s --dir %s
WorkingDirectory=%s
Restart=always
RestartSec=3
KillMode=process
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
`, quote(panelExe), quote(dir), quote(dir))
	gate := fmt.Sprintf(`[Unit]
Description=LPanel 流量入口（由面板按需启动）

[Service]
ExecStart=%s gate --dir %s
WorkingDirectory=%s
Restart=always
RestartSec=1
LimitNOFILE=65536
`, quote(gateExe), quote(dir), quote(dir))
	if err := os.WriteFile(unit(PanelName), []byte(panel), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(unit(GateName), []byte(gate), 0o644); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	return systemctl("enable", strings.ToLower(PanelName))
}

// Uninstall stops and removes both units and reports whether the gate was
// running. Managed programs keep running.
func Uninstall(force bool) (bool, error) {
	if os.Geteuid() != 0 {
		return false, errors.New("请用 root 运行（sudo）")
	}
	_, err := os.Stat(unit(GateName))
	gate := err == nil && exec.Command("systemctl", "is-active", "--quiet", strings.ToLower(GateName)).Run() == nil
	if gate && !force {
		return false, ErrGateRunning
	}
	for _, n := range []string{PanelName, GateName} {
		if _, err := os.Stat(unit(n)); err != nil {
			continue
		}
		systemctl("disable", "--now", strings.ToLower(n))
		if err := os.Remove(unit(n)); err != nil {
			return gate, err
		}
	}
	return gate, systemctl("daemon-reload")
}

func Start(name string) error { return systemctl("start", strings.ToLower(name)) }
func Stop(name string) error  { return systemctl("stop", strings.ToLower(name)) }

func Status() string {
	out := ""
	for _, n := range []string{PanelName, GateName} {
		state := "未安装"
		if _, err := os.Stat(unit(n)); err == nil {
			b, _ := exec.Command("systemctl", "is-active", strings.ToLower(n)).Output()
			state = strings.TrimSpace(string(b))
		}
		out += fmt.Sprintf("%-11s %s\n", n, state)
	}
	return out
}

func Installed(name string) bool {
	_, err := os.Stat(unit(name))
	return err == nil
}
