// Package service registers LPanel with the system's service manager, so the
// panel starts with the machine and comes back after a crash. Stopping or
// removing the services never stops the managed programs.
package service

import "errors"

const (
	PanelName = "LPanel"
	GateName  = "LPanelGate"
)

// Gate lets the panel control the gate through the system's service manager.
type Gate struct{}

func (Gate) Start() error { return Start(GateName) }
func (Gate) Stop() error  { return Stop(GateName) }

// ErrGateRunning stops an uninstall that would close the entry ports of
// projects using rolling updates.
var ErrGateRunning = errors.New("流量入口服务正在运行。卸载会停止它，启用平滑更新的项目对外端口会中断，直到再次启动面板。\n确定要卸载请加 --force：LPanel service uninstall --force")
