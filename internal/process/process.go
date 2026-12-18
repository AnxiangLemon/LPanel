// Package process starts, re-adopts, stops and measures programs.
//
// Output goes straight to a file, never through a pipe: a pipe would break,
// and take the program down, when the panel exits.
package process

import (
	"errors"
	"net"
	"os"
	"os/exec"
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
}

var (
	ErrGone    = errors.New("进程已不存在")
	ErrUnknown = errors.New("无法确认进程身份，可能是权限不足")
)

type Spec struct {
	Exe, Dir string
	Args     []string
	Env      []string // added to the panel's own environment
	Log      string   // empty discards output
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

func Start(s Spec) (*Proc, error) {
	cmd := exec.Command(s.Exe, s.Args...)
	cmd.Dir = s.Dir
	cmd.Env = append(os.Environ(), s.Env...)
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
