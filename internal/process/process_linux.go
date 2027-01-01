package process

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type sysProc struct {
	session int
	account atomic.Pointer[procAccount]
}

const runEnv = "LPANEL_RUN_ID="

// InterruptCommand exists only so that main can be shared between systems.
const InterruptCommand = "__interrupt"

func RunInterrupt(string) int { return 2 }

const clockTick = 100 // USER_HZ, fixed on every architecture Go supports

func start(cmd *exec.Cmd) (*Proc, error) {
	runID := rand.Text()
	cmd.Env = append(cmd.Env, runEnv+runID)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p, err := read(cmd.Process.Pid)
	if err != nil { // still our unreaped child, so only /proc itself can fail
		cmd.Process.Kill()
		cmd.Wait()
		return nil, err
	}
	p.RunID = runID
	go func() {
		cmd.Wait()
		if st := cmd.ProcessState; st != nil {
			p.code, p.hasCode = st.ExitCode(), true
			if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				p.code = 128 + int(ws.Signal())
			}
		}
		close(p.done)
	}()
	return p, nil
}

// Attach adopts a program started by an earlier panel. The executable path is
// not compared here: a start script may have replaced itself with exec, and
// PID, start time and boot id already single out one process.
func Attach(id Identity) (*Proc, error) {
	p, err := read(id.PID)
	if err != nil {
		return nil, err
	}
	if p.Start != id.Start || p.Boot != id.Boot {
		return nil, ErrGone
	}
	p.RunID = id.RunID
	p.watch()
	return p, nil
}

// LiveChildren is a hint to delay a restart while a child starts up.
// Session membership alone is never enough to take over the listener.
func (p *Proc) LiveChildren() []Identity {
	if p.sys.session <= 1 {
		return nil
	}
	var children []Identity
	for _, pid := range pids() {
		if sid, err := unix.Getsid(pid); err != nil || sid != p.sys.session || pid == p.PID {
			continue
		}
		st, err := stat(pid)
		if err == nil && st.session == p.sys.session && st.start >= p.Start && st.state != "Z" && st.state != "X" {
			children = append(children, Identity{PID: pid, Start: st.start, Boot: p.Boot})
		}
	}
	return children
}

// Linux reparents an orphan immediately. Only accept an inherited launch
// marker in the same private session; either check alone could be stale.
func (p *Proc) openChild(pid int) *Proc {
	if p.RunID == "" || p.Boot == "" || p.sys.session <= 0 {
		return nil
	}
	child, err := read(pid)
	if err != nil || child.sys.session != p.sys.session || child.Boot != p.Boot || child.Start < p.Start {
		return nil
	}
	env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil
	}
	for item := range bytes.SplitSeq(env, []byte{0}) {
		if string(item) == runEnv+p.RunID && same(child.Identity) {
			child.RunID = p.RunID
			child.watch()
			return child
		}
	}
	return nil
}

// Observe opens a running program that is not a child of the panel.
func Observe(pid int) (*Proc, error) {
	p, err := read(pid)
	if err != nil {
		return nil, err
	}
	p.watch()
	return p, nil
}

func (p *Proc) watch() {
	go func() {
		defer close(p.done)
		if fd, err := unix.PidfdOpen(p.PID, 0); err == nil {
			defer unix.Close(fd)
			if same(p.Identity) {
				for {
					_, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, -1)
					if err != unix.EINTR {
						return
					}
				}
			}
			return
		}
		for same(p.Identity) { // kernels before 5.3
			time.Sleep(time.Second)
		}
	}()
}

func same(id Identity) bool {
	st, err := stat(id.PID)
	return err == nil && st.start == id.Start && st.state != "Z"
}

func read(pid int) (*Proc, error) {
	st, err := stat(pid)
	if err != nil {
		return nil, ErrGone
	}
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	up := uptime()
	p := &Proc{
		Identity:  Identity{PID: pid, Start: st.start, Boot: strings.TrimSpace(string(boot)), Exe: exeOf(pid)},
		StartedAt: time.Now().Add(-up + time.Duration(st.start)*time.Second/clockTick),
		done:      make(chan struct{}),
		sys:       sysProc{session: st.session},
	}
	p.refreshUser()
	return p, nil
}

type procStat struct {
	state   string
	ppid    int
	session int
	cpu     uint64
	start   int64
	rss     uint64
}

func stat(pid int) (procStat, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procStat{}, err
	}
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:])) // the name may hold spaces
	if len(f) < 22 {
		return procStat{}, ErrGone
	}
	n := func(i int) uint64 { v, _ := strconv.ParseUint(f[i], 10, 64); return v }
	return procStat{f[0], int(n(1)), int(n(3)), n(11) + n(12), int64(n(19)), n(21) * uint64(os.Getpagesize())}, nil
}

func uptime() time.Duration {
	b, _ := os.ReadFile("/proc/uptime")
	s, _, _ := strings.Cut(string(b), " ")
	v, _ := strconv.ParseFloat(s, 64)
	return time.Duration(v * float64(time.Second))
}

func exeOf(pid int) string {
	s, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	return strings.TrimSuffix(s, " (deleted)")
}

func handleListener(port, pid int, expected *Identity) (Identity, error) {
	// A PID alone is not a safe target for an externally launched process.
	// No fallback to kill(2) on kernels without pidfd support.
	fd, openErr := unix.PidfdOpen(pid, 0)
	if openErr == nil {
		defer unix.Close(fd)
	}
	p, err := read(pid)
	if err != nil {
		// A failed /proc read does not prove that the port is free.
		return Identity{PID: pid}, fmt.Errorf("无法读取占用进程 %d 的信息：%w", pid, ErrUnknown)
	}
	id := p.Identity
	if openErr != nil {
		return id, fmt.Errorf("无法安全定位占用进程，请检查系统权限和 pidfd 支持：%w", openErr)
	}
	if id.Boot == "" {
		return id, errors.New("无法读取系统启动标识")
	}
	if err := confirmListener(port, id, expected); err != nil {
		return id, err
	}
	// A container's init can have an ordinary PID in our namespace.
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	_, rest, ok := bytes.Cut(status, []byte("\nNSpid:"))
	line, _, _ := bytes.Cut(rest, []byte("\n"))
	ns := bytes.Fields(line)
	if err != nil || !ok || len(ns) == 0 {
		return id, errors.New("无法检查占用进程的 PID 命名空间")
	}
	if string(ns[len(ns)-1]) == "1" {
		return id, errors.New("不能结束系统或容器的初始化进程")
	}
	if err := unix.PidfdSendSignal(fd, 0, nil, 0); err != nil {
		return id, fmt.Errorf("无法操作占用进程，请检查进程状态和系统权限：%w", err)
	}
	// A process can replace its executable without changing PID or start time.
	if exeOf(pid) != id.Exe {
		return id, errListenerChanged
	}
	if expected == nil {
		return id, nil
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil {
		return id, fmt.Errorf("无法结束占用进程 %d：%w", pid, err)
	}
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		_, err := unix.Poll(poll, max(0, int(time.Until(deadline).Milliseconds())))
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return id, fmt.Errorf("无法确认占用进程是否退出：%w", err)
		}
		if poll[0].Revents&unix.POLLIN != 0 {
			return id, nil
		}
		break
	}
	return id, fmt.Errorf("等待占用进程 %d 退出超时", pid)
}

func (p *Proc) Usage() (time.Duration, uint64, bool) {
	st, err := stat(p.PID)
	if err != nil || st.start != p.Start {
		return 0, 0, false
	}
	p.refreshUser()
	return time.Duration(st.cpu) * time.Second / clockTick, st.rss, true
}

func (p *Proc) signal(pid int, sig syscall.Signal) error {
	if p.Exited() || !same(p.Identity) {
		return nil
	}
	if err := syscall.Kill(pid, sig); err != nil && err != syscall.ESRCH {
		return fmt.Errorf("无法通知进程：%w", err)
	}
	return nil
}

func (p *Proc) Interrupt() error { return p.signal(p.PID, syscall.SIGTERM) }

// Kill ends the whole session group the program was started in.
func (p *Proc) Kill() error {
	// An adopted listener can still be in the original launcher's group.
	if g, err := syscall.Getpgid(p.PID); err == nil && g > 1 && (g == p.PID || p.RunID != "" && g == p.sys.session) {
		return p.signal(-g, syscall.SIGKILL)
	}
	return p.signal(p.PID, syscall.SIGKILL)
}

// ListenerAncestors is only a reason to block termination. After reparenting
// the private session still identifies the original launcher to protect.
func ListenerAncestors(pid int) (map[int]bool, error) {
	st, err := stat(pid)
	if err != nil {
		return nil, fmt.Errorf("无法确认占用进程的父进程：%w", err)
	}
	out, err := ancestorSet(pid, st.ppid, func(k int) int {
		parent, _ := stat(k)
		return parent.ppid
	})
	if err == nil && st.session > 0 && st.session != pid {
		out[st.session] = true
	}
	return out, err
}

func parents() map[int]int {
	out := map[int]int{}
	for _, pid := range pids() {
		if st, err := stat(pid); err == nil {
			out[pid] = st.ppid
		}
	}
	return out
}

func pids() []int {
	d, err := os.Open("/proc")
	if err != nil {
		return nil
	}
	defer d.Close()
	names, _ := d.Readdirnames(-1)
	var out []int
	for _, n := range names {
		if pid, err := strconv.Atoi(n); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

func findListeners(port int, strict bool) ([]int, bool) {
	inodes := map[string]bool{}
	matched := false
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(name)
		if err != nil {
			if strict && !os.IsNotExist(err) {
				return nil, true
			}
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Scan() // header
		for sc.Scan() {
			c := strings.Fields(sc.Text())
			if len(c) < 10 || c[3] != "0A" {
				continue
			}
			addr, hexPort, _ := strings.Cut(c[1], ":")
			if n, _ := strconv.ParseInt(hexPort, 16, 32); int(n) != port {
				continue
			}
			// In strict mode another address can veto a choice, never create one.
			if relevant(procIP(addr)) {
				matched = true
			} else if !strict {
				continue
			}
			inodes["socket:["+c[9]+"]"] = true
		}
		f.Close()
		if strict && sc.Err() != nil {
			return nil, true
		}
	}
	if !matched {
		return nil, false
	}
	var out []int
	seen := map[string]bool{}
	for _, pid := range pids() {
		fds, _ := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", pid))
		found := false
		for _, fd := range fds {
			if l, err := os.Readlink(fd); err == nil && inodes[l] {
				found = true
				if !strict {
					break
				}
				seen[l] = true
			}
		}
		if found {
			out = append(out, pid)
		}
	}
	if strict && len(seen) != len(inodes) {
		return nil, true
	}
	return out, true
}

// procIP decodes the little-endian 32-bit groups used by /proc/net/tcp*.
func procIP(s string) net.IP {
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil
	}
	for i := 0; i+3 < len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	return net.IP(b)
}

// ReadSample reads machine-wide counters; dir picks the disk to report.
func ReadSample(dir string) Sample {
	s := Sample{At: time.Now()}
	if b, err := os.ReadFile("/proc/stat"); err == nil {
		line, _, _ := strings.Cut(string(b), "\n")
		for i, f := range strings.Fields(line)[1:] {
			if i > 7 { // guest time is already part of user time
				break
			}
			v, _ := strconv.ParseUint(f, 10, 64)
			s.CPUTotal += v
			if i != 3 && i != 4 { // idle, iowait
				s.CPUBusy += v
			}
		}
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		var avail uint64
		for line := range strings.Lines(string(b)) {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			v, _ := strconv.ParseUint(f[1], 10, 64)
			switch f[0] {
			case "MemTotal:":
				s.MemTotal = v << 10
			case "MemAvailable:":
				avail = v << 10
			}
		}
		s.MemUsed = s.MemTotal - avail
	}
	var fs unix.Statfs_t
	if unix.Statfs(dir, &fs) == nil {
		s.DiskTotal = fs.Blocks * uint64(fs.Bsize)
		s.DiskUsed = (fs.Blocks - fs.Bfree) * uint64(fs.Bsize)
	}
	if b, err := os.ReadFile("/proc/net/dev"); err == nil {
		for line := range strings.Lines(string(b)) {
			name, rest, ok := strings.Cut(line, ":")
			f := strings.Fields(rest)
			if !ok || len(f) < 9 {
				continue
			}
			// Only real devices; bridges and veth pairs would count traffic twice.
			if _, err := os.Stat("/sys/class/net/" + strings.TrimSpace(name) + "/device"); err != nil {
				continue
			}
			in, _ := strconv.ParseUint(f[0], 10, 64)
			out, _ := strconv.ParseUint(f[8], 10, 64)
			s.NetIn += in
			s.NetOut += out
		}
	}
	return s
}
