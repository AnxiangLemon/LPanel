// Package process starts, re-adopts, stops and measures programs.
//
// Output goes straight to a file, never through a pipe: a pipe would break,
// and take the program down, when the panel exits.
package process

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// Identity tells one run of a program from any later process that happens to
// get the same PID.
type Identity struct {
	PID   int    `json:"pid"`
	Start int64  `json:"start"`          // platform units, only compared for equality
	Boot  string `json:"boot,omitempty"` // Linux boot id, because Start counts from boot
	Exe   string `json:"exe"`
	RunID string `json:"run_id,omitempty"` // Linux: inherited by children of this launch
}

var (
	ErrGone    = errors.New("进程已不存在")
	ErrUnknown = errors.New("无法确认进程身份，可能是权限不足")
)

type Spec struct {
	Exe, Dir    string
	User, Group string   // optional Linux account, empty inherits the panel's identity
	Interpreter string   // optional Linux script interpreter or ELF loader
	ReadFiles   []string // files that must be readable under that identity
	Args        []string
	Env         []string // overrides the inherited or target user's environment
	Log         string   // empty discards output
}

// Proc is a running program, started here or adopted after a panel restart.
type Proc struct {
	Identity
	StartedAt time.Time

	done    chan struct{}
	code    int
	hasCode bool
	sys     sysProc
}

// Done is closed when the program exits.
func (p *Proc) Done() <-chan struct{} { return p.done }

func (p *Proc) HasLiveChildren() bool { return len(p.LiveChildren()) != 0 }

func (p *Proc) Exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// ExitText describes how the program ended; call it after Done.
func (p *Proc) ExitText() string {
	if !p.hasCode {
		return "退出代码未知"
	}
	return "退出代码 " + strconv.Itoa(p.code)
}

func (s Spec) command() (*exec.Cmd, error) {
	cmd := exec.Command(s.Exe, s.Args...)
	cmd.Dir = s.Dir
	cmd.Env = os.Environ()
	if err := s.prepare(cmd); err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, s.Env...)
	return cmd, nil
}

// CheckAccess checks launch permissions without running the project.
func (s Spec) CheckAccess() error {
	_, err := s.command()
	return err
}

func Start(s Spec) (*Proc, error) {
	cmd, err := s.command()
	if err != nil {
		return nil, err
	}
	if s.Log != "" {
		// Append mode matters: the panel truncates this file to rotate it, and a
		// plain handle would keep its old offset and leave a hole of zero bytes.
		f, err := os.OpenFile(s.Log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		cmd.Stdout, cmd.Stderr = f, f
	}
	return start(cmd)
}

// PortUser names whoever listens on a port.
type PortUser struct {
	PID int
	Exe string
}

// Listening reports whether something accepts connections for 127.0.0.1 or all
// addresses on port, with the owners that can be identified.
func Listening(port int) (bool, []PortUser) {
	pids, found := listeners(port)
	users := make([]PortUser, 0, len(pids))
	for _, pid := range pids {
		users = append(users, PortUser{pid, exeOf(pid)})
	}
	return found, users
}

// ListenerChild follows a launcher that exited while its child still serves
// the project's port. The port identifies a candidate, never its ownership.
func (p *Proc) ListenerChild(port int) *Proc {
	if port <= 0 || !p.Exited() {
		return nil
	}
	pid, err := uniqueListener(port)
	if err != nil || pid == p.PID || pid == os.Getpid() {
		return nil
	}
	child := p.openChild(pid)
	// The listener may have changed between enumeration and opening.
	if child == nil || checkListener(port, pid) != nil || child.Exited() {
		return nil
	}
	return child
}

func listeners(port int) ([]int, bool) { return findListeners(port, false) }

func ancestorSet(pid, parent int, next func(int) int) (map[int]bool, error) {
	if pid <= 0 || parent <= 0 {
		return nil, errors.New("无法确认占用进程的父进程")
	}
	out := map[int]bool{}
	for parent > 0 {
		if parent == pid || out[parent] || len(out) >= 64 {
			return nil, errors.New("占用进程的父进程链异常")
		}
		out[parent] = true
		parent = next(parent)
	}
	return out, nil
}

func uniqueListener(port int) (int, error) {
	if port < 1 || port > 65535 {
		return 0, errors.New("端口号无效")
	}
	pids, found := findListeners(port, true)
	switch {
	case !found:
		return 0, fmt.Errorf("端口 %d 已没有监听者：%w", port, ErrGone)
	case len(pids) > 1:
		return 0, fmt.Errorf("有多个进程监听端口 %d，无法确认唯一的占用进程", port)
	case len(pids) == 0 || pids[0] <= 0:
		return 0, fmt.Errorf("无法确认端口 %d 的占用进程，请检查系统权限", port)
	}
	return pids[0], nil
}

var errListenerChanged = errors.New("占用端口的进程已变化，请重新确认")

func checkListener(port, pid int) error {
	active, err := uniqueListener(port)
	if err != nil {
		return err
	}
	if active != pid {
		return errListenerChanged
	}
	return nil
}

// InspectListener returns the unique listener's identity for confirmation.
// On error the partial identity may be displayed but cannot authorize a kill.
func InspectListener(port int) (Identity, error) {
	return inspectListener(port, nil)
}

// TerminateListener ends only the confirmed listener, never its children.
// The OS-specific code holds a process handle across revalidation and exit.
func TerminateListener(port int, expected Identity) error {
	_, err := inspectListener(port, &expected)
	return err
}

func inspectListener(port int, expected *Identity) (Identity, error) {
	pid, err := uniqueListener(port)
	if err != nil {
		return Identity{}, err
	}
	if expected != nil && pid != expected.PID {
		return Identity{}, errListenerChanged
	}
	if pid == os.Getpid() || pid == 1 {
		return Identity{PID: pid, Exe: exeOf(pid)}, errors.New("不能结束面板自身或系统关键进程")
	}
	return handleListener(port, pid, expected)
}

func confirmListener(port int, id Identity, expected *Identity) error {
	if id.Start <= 0 || !filepath.IsAbs(id.Exe) {
		return errors.New("无法确认占用进程的启动时间或完整路径，请检查系统权限")
	}
	if expected != nil && (id.PID != expected.PID || id.Start != expected.Start || id.Boot != expected.Boot || id.Exe != expected.Exe) {
		return errListenerChanged
	}
	return checkListener(port, id.PID)
}

// Owns reports whether root or one of its children is listening on port.
// When the system hides the owner the answer is true: the caller's identity
// check on the response still has to pass.
func Owns(root, port int) bool {
	pids, found := listeners(port)
	if !found {
		return false
	}
	if len(pids) == 0 {
		return true
	}
	parent := parents()
	for _, pid := range pids {
		for i := 0; pid > 0 && i < 32; i++ {
			if pid == root {
				return true
			}
			pid = parent[pid]
		}
	}
	return false
}

// relevant filters listeners that would get in the way of 127.0.0.1:port.
func relevant(ip net.IP) bool {
	return ip.IsUnspecified() || ip.Equal(net.IPv4(127, 0, 0, 1))
}

// Sample is a reading of machine-wide counters.
type Sample struct {
	CPUBusy, CPUTotal   uint64
	MemUsed, MemTotal   uint64
	DiskUsed, DiskTotal uint64
	NetIn, NetOut       uint64
	At                  time.Time
}
