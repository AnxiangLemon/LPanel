package process

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type sysProc struct{}

// InterruptCommand exists only so that main can be shared between systems.
const InterruptCommand = "__interrupt"

func RunInterrupt(string) int { return 2 }

const clockTick = 100 // USER_HZ, fixed on every architecture Go supports

func start(cmd *exec.Cmd) (*Proc, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p, err := read(cmd.Process.Pid)
	if err != nil { // still our unreaped child, so only /proc itself can fail
		cmd.Process.Kill()
		cmd.Wait()
		return nil, err
	}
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
	p, err := Observe(id.PID)
	if err != nil {
		return nil, err
	}
	if p.Start != id.Start || p.Boot != id.Boot {
		return nil, ErrGone
	}
	return p, nil
}

// Observe opens a running program that is not a child of the panel.
func Observe(pid int) (*Proc, error) {
	p, err := read(pid)
	if err != nil {
		return nil, err
	}
	go func() {
		defer close(p.done)
		if fd, err := unix.PidfdOpen(pid, 0); err == nil {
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
	return p, nil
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
	return &Proc{
		Identity:  Identity{PID: pid, Start: st.start, Boot: strings.TrimSpace(string(boot)), Exe: exeOf(pid)},
		StartedAt: time.Now().Add(-up + time.Duration(st.start)*time.Second/clockTick),
		done:      make(chan struct{}),
	}, nil
}

type procStat struct {
	state string
	ppid  int
	cpu   uint64
	start int64
	rss   uint64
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
	return procStat{f[0], int(n(1)), n(11) + n(12), int64(n(19)), n(21) * uint64(os.Getpagesize())}, nil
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

func (p *Proc) Usage() (time.Duration, uint64, bool) {
	st, err := stat(p.PID)
	if err != nil || st.start != p.Start {
		return 0, 0, false
	}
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
	if g, err := syscall.Getpgid(p.PID); err == nil && g == p.PID {
		return p.signal(-p.PID, syscall.SIGKILL)
	}
	return p.signal(p.PID, syscall.SIGKILL)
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

func listeners(port int) ([]int, bool) {
	inodes := map[string]bool{}
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(name)
		if err != nil {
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
			if n, _ := strconv.ParseInt(hexPort, 16, 32); int(n) == port && relevant(procIP(addr)) {
				inodes["socket:["+c[9]+"]"] = true
			}
		}
		f.Close()
	}
	if len(inodes) == 0 {
		return nil, false
	}
	var out []int
	for _, pid := range pids() {
		fds, _ := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", pid))
		for _, fd := range fds {
			if l, err := os.Readlink(fd); err == nil && inodes[l] {
				out = append(out, pid)
				break
			}
		}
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
