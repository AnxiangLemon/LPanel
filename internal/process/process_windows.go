package process

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	iphlpapi = windows.NewLazySystemDLL("iphlpapi.dll")

	procAttachConsole  = kernel32.NewProc("AttachConsole")
	procFreeConsole    = kernel32.NewProc("FreeConsole")
	procSetCtrlHandler = kernel32.NewProc("SetConsoleCtrlHandler")
	procSystemTimes    = kernel32.NewProc("GetSystemTimes")
	procMemoryStatus   = kernel32.NewProc("GlobalMemoryStatusEx")
	procMemoryInfo     = kernel32.NewProc("K32GetProcessMemoryInfo")
	procCritical       = kernel32.NewProc("IsProcessCritical")
	procTCPTable       = iphlpapi.NewProc("GetExtendedTcpTable")
)

type sysProc struct {
	h       windows.Handle
	managed bool
}

const access = windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE | windows.PROCESS_TERMINATE

func (s Spec) prepare(*exec.Cmd) error { return nil }
func (p *Proc) RunUser() string        { return "" }

func start(cmd *exec.Cmd) (*Proc, error) {
	// "Ignore Ctrl+C" is inherited. If whatever launched the panel had it set,
	// programs started here could never be asked to exit, so clear it first.
	procSetCtrlHandler.Call(0, 0)
	// A console of its own, hidden, and no new process group: a new group would
	// also switch Ctrl+C off.
	// Leave the panel's job object where allowed: some launchers end every
	// process in the job together with the panel.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_BREAKAWAY_FROM_JOB}
	if err := cmd.Start(); err != nil {
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, err
		}
		again := exec.Command(cmd.Path, cmd.Args[1:]...)
		again.Dir, again.Env, again.Stdout, again.Stderr = cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr
		again.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
		if err := again.Start(); err != nil {
			return nil, err
		}
		cmd = again
	}
	defer cmd.Process.Release() // holds the PID until our own handle is open
	p, err := open(cmd.Process.Pid)
	if err != nil {
		cmd.Process.Kill()
		return nil, err
	}
	return p, nil
}

// Attach adopts a program started by an earlier panel.
func Attach(id Identity) (*Proc, error) {
	p, err := open(id.PID)
	if err != nil {
		return nil, err
	}
	if p.Start != id.Start || !strings.EqualFold(p.Exe, id.Exe) || p.Exited() {
		return nil, ErrGone
	}
	return p, nil
}

// Observe opens a program the panel does not control, for reading only.
func Observe(pid int) (*Proc, error) {
	return openAs(pid, windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE)
}

func open(pid int) (*Proc, error) { return openAs(pid, access) }

func openAs(pid int, rights uint32) (*Proc, error) {
	h, err := windows.OpenProcess(rights, false, uint32(pid))
	switch err {
	case nil:
	case windows.ERROR_INVALID_PARAMETER:
		return nil, ErrGone
	default:
		return nil, ErrUnknown
	}
	sys := sysProc{h: h, managed: rights&windows.PROCESS_TERMINATE != 0}
	if ev, _ := windows.WaitForSingleObject(h, 0); ev == windows.WAIT_OBJECT_0 {
		// Opened a process that has already ended. Its exit is still reported
		// through Done so that a program that fails at once is handled normally.
		p := &Proc{Identity: Identity{PID: pid}, StartedAt: time.Now(), done: make(chan struct{}), sys: sys}
		p.Start, _, _ = times(h)
		p.Exe = image(h)
		p.finish()
		runtime.AddCleanup(p, func(h windows.Handle) { windows.CloseHandle(h) }, h)
		return p, nil
	}
	c, _, ok := times(h)
	if !ok {
		windows.CloseHandle(h)
		return nil, ErrUnknown
	}
	p := &Proc{
		Identity:  Identity{PID: pid, Start: c, Exe: image(h)},
		StartedAt: time.Unix(0, c),
		done:      make(chan struct{}),
		sys:       sys,
	}
	runtime.AddCleanup(p, func(h windows.Handle) { windows.CloseHandle(h) }, h)
	go func() {
		windows.WaitForSingleObject(h, windows.INFINITE)
		p.finish()
	}()
	return p, nil
}

func (p *Proc) finish() {
	var code uint32
	if windows.GetExitCodeProcess(p.sys.h, &code) == nil {
		p.code, p.hasCode = int(int32(code)), true
	}
	close(p.done)
	// The handle stays open: Kill and Usage may still be using it, and it keeps
	// the PID from being reused. It is closed when the Proc is garbage collected.
}

func times(h windows.Handle) (created int64, cpu time.Duration, ok bool) {
	var c, e, k, u windows.Filetime
	if windows.GetProcessTimes(h, &c, &e, &k, &u) != nil {
		return 0, 0, false
	}
	return c.Nanoseconds(), time.Duration((ticks(k) + ticks(u)) * 100), true
}

func ticks(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }

func image(h windows.Handle) string {
	b := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(b))
	if windows.QueryFullProcessImageName(h, 0, &b[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(b[:n])
}

func exeOf(pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	return image(h)
}

func handleListener(port, pid int, expected *Identity) (Identity, error) {
	id := Identity{PID: pid}
	if pid <= 4 {
		return id, errors.New("不能结束系统进程")
	}
	rights := uint32(windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE)
	if expected != nil {
		rights |= windows.PROCESS_TERMINATE
	}
	h, err := windows.OpenProcess(rights, false, uint32(pid))
	if err != nil {
		return id, fmt.Errorf("无法打开占用进程 %d，请检查进程状态和系统权限：%w", pid, err)
	}
	defer windows.CloseHandle(h)
	id.Start, _, _ = times(h)
	id.Exe = image(h)
	if err := confirmListener(port, id, expected); err != nil {
		return id, err
	}
	if ev, _ := windows.WaitForSingleObject(h, 0); ev != uint32(windows.WAIT_TIMEOUT) {
		return id, errListenerChanged
	}
	var critical uint32
	if procCritical.Find() != nil {
		return id, errors.New("当前系统无法检查关键进程")
	}
	if ok, _, err := procCritical.Call(uintptr(h), uintptr(unsafe.Pointer(&critical))); ok == 0 {
		return id, fmt.Errorf("无法确认占用进程是否为关键进程：%w", err)
	}
	if critical != 0 {
		return id, errors.New("不能结束系统关键进程")
	}
	if expected == nil {
		return id, nil
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return id, fmt.Errorf("无法结束占用进程 %d：%w", pid, err)
	}
	if ev, err := windows.WaitForSingleObject(h, 5000); err != nil {
		return id, fmt.Errorf("无法确认占用进程是否退出：%w", err)
	} else if ev != windows.WAIT_OBJECT_0 {
		return id, fmt.Errorf("等待占用进程 %d 退出超时", pid)
	}
	return id, nil
}

// Usage returns CPU time used so far and resident memory.
func (p *Proc) Usage() (time.Duration, uint64, bool) {
	var m struct {
		cb, faults                            uint32
		peakWS, ws                            uintptr
		peakPaged, paged, peakNonPaged, nonPg uintptr
		pagefile, peakPagefile                uintptr
	}
	m.cb = uint32(unsafe.Sizeof(m))
	_, cpu, ok := times(p.sys.h)
	r, _, _ := procMemoryInfo.Call(uintptr(p.sys.h), uintptr(unsafe.Pointer(&m)), uintptr(m.cb))
	return cpu, uint64(m.ws), ok && r != 0 && !p.Exited()
}

// InterruptCommand is the hidden subcommand that delivers Ctrl+C.
const InterruptCommand = "__interrupt"

// Interrupt asks the program to exit with Ctrl+C. Sending it means joining the
// program's console, so a short-lived helper does that instead of the panel.
func (p *Proc) Interrupt() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, InterruptCommand, strconv.Itoa(p.PID))
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := cmd.CombinedOutput(); err != nil && !p.Exited() {
		return fmt.Errorf("无法发送退出通知：%s", strings.TrimSpace(string(out)))
	}
	return nil
}

// RunInterrupt is the helper's body.
func RunInterrupt(arg string) int {
	pid, err := strconv.Atoi(arg)
	if err != nil {
		return 2
	}
	procFreeConsole.Call()
	if r, _, err := procAttachConsole.Call(uintptr(pid)); r == 0 {
		if err == windows.ERROR_INVALID_HANDLE {
			fmt.Println("该程序没有控制台，请改用停止文件或强制结束")
		} else {
			fmt.Println(err)
		}
		return 1
	}
	procSetCtrlHandler.Call(0, 1) // the helper itself must survive the event
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_C_EVENT, 0); err != nil {
		fmt.Println(err)
		return 1
	}
	time.Sleep(100 * time.Millisecond) // delivery is asynchronous
	return 0
}

// Kill ends the program and everything it started.
func (p *Proc) Kill() error {
	defer runtime.KeepAlive(p)
	if p.Exited() {
		return nil
	}
	children, err := p.descendants()
	defer closeChildren(children)
	if e := windows.TerminateProcess(p.sys.h, 1); e != nil && !p.Exited() {
		return fmt.Errorf("无法结束进程：%w", e)
	}
	// TerminateProcess returns before handles, including listeners, close.
	for i, child := range children {
		children[i].err = windows.TerminateProcess(child.h, 1)
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, child := range children {
		ms := max(0, time.Until(deadline).Milliseconds())
		if event, e := windows.WaitForSingleObject(child.h, uint32(ms)); event != windows.WAIT_OBJECT_0 {
			cause := errors.Join(child.err, e)
			if cause == nil {
				cause = errors.New("等待退出超时")
			}
			err = errors.Join(err, fmt.Errorf("无法结束子进程 %d：%w", child.pid, cause))
		}
	}
	return err
}

type childProcess struct {
	pid int
	h   windows.Handle
	err error
}

func closeChildren(children []childProcess) {
	for _, child := range children {
		windows.CloseHandle(child.h)
	}
}

// LiveChildren is a hint to delay a restart while a child starts up.
// Only ListenerChild identifies a process the panel can take over.
func (p *Proc) LiveChildren() []Identity {
	children, _ := p.descendants()
	defer closeChildren(children)
	var live []Identity
	system, _ := windows.GetSystemDirectory()
	for _, child := range children {
		if ev, _ := windows.WaitForSingleObject(child.h, 0); ev == uint32(windows.WAIT_TIMEOUT) {
			// Windows can leave the console host alive briefly after the
			// last application exits. It cannot become the app's listener.
			if system != "" && strings.EqualFold(image(child.h), filepath.Join(system, "conhost.exe")) {
				continue
			}
			if started, _, ok := times(child.h); ok {
				live = append(live, Identity{PID: child.pid, Start: started})
			}
		}
	}
	return live
}

func (p *Proc) openChild(pid int) *Proc {
	if !p.sys.managed {
		return nil // Observe must not grant control over children.
	}
	children, _ := p.descendants()
	defer closeChildren(children)
	for _, child := range children {
		if child.pid == pid {
			// Its handle stays open until open has pinned the same PID.
			q, _ := open(pid)
			return q
		}
	}
	return nil
}

// Windows leaves the parent PID intact after exit. Pin every link and
// verify the child's parent and creation time again on the opened handle:
// the snapshot may already be stale, and old PIDs may have been reused.
func (p *Proc) descendants() ([]childProcess, error) {
	defer runtime.KeepAlive(p)
	tree := parents()
	if len(tree) == 0 {
		return nil, errors.New("无法检查子进程")
	}
	kids := map[int][]int{}
	for pid, ppid := range tree {
		kids[ppid] = append(kids[ppid], pid)
	}
	var out []childProcess
	var failure error
	var walk func(int, windows.Handle)
	walk = func(pid int, parent windows.Handle) {
		if len(kids[pid]) == 0 {
			return
		}
		var created, exited, kernel, user windows.Filetime
		if err := windows.GetProcessTimes(parent, &created, &exited, &kernel, &user); err != nil {
			failure = errors.Join(failure, fmt.Errorf("无法确认进程 %d 的启动时间：%w", pid, err))
			return
		}
		for _, k := range kids[pid] {
			if k == pid || k == p.PID {
				continue
			}
			h, err := windows.OpenProcess(access, false, uint32(k))
			if err != nil {
				if !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
					failure = errors.Join(failure, fmt.Errorf("无法检查子进程 %d：%w", k, err))
				}
				continue
			}
			var info windows.PROCESS_BASIC_INFORMATION
			err = windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil)
			c, _, ok := times(h)
			if err != nil || !ok {
				failure = errors.Join(failure, fmt.Errorf("无法确认子进程 %d 的身份", k))
				windows.CloseHandle(h)
				continue
			}
			if int(info.InheritedFromUniqueProcessId) != pid || c < created.Nanoseconds() || ticks(exited) != 0 && c > exited.Nanoseconds() {
				windows.CloseHandle(h)
				continue
			}
			out = append(out, childProcess{pid: k, h: h})
			walk(k, h)
		}
	}
	walk(p.PID, p.sys.h)
	return out, failure
}

// ListenerAncestors is only a reason to block termination. A snapshot may
// include stale parent PIDs and must never grant control of a process.
func ListenerAncestors(pid int) (map[int]bool, error) {
	tree := parents()
	return ancestorSet(pid, tree[pid], func(k int) int { return tree[k] })
}

func parents() map[int]int {
	out := map[int]int{}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		out[int(e.ProcessID)] = int(e.ParentProcessID)
	}
	return out
}

func findListeners(port int, strict bool) ([]int, bool) {
	var pids []int
	matched := false
	seen := map[int]bool{}
	for _, fam := range []struct {
		af      uintptr
		row     int
		ipLen   int
		portOff int
		pidOff  int
		ipOff   int
	}{
		{windows.AF_INET, 24, 4, 8, 20, 4},
		{windows.AF_INET6, 56, 16, 20, 52, 0},
	} {
		b := tcpTable(fam.af)
		if len(b) < 4 {
			if strict {
				return nil, true // incomplete enumeration, never assume a free port
			}
			continue
		}
		n := int(*(*uint32)(unsafe.Pointer(&b[0])))
		for i := 0; i < n && 4+(i+1)*fam.row <= len(b); i++ {
			r := b[4+i*fam.row:]
			if int(r[fam.portOff])<<8|int(r[fam.portOff+1]) != port {
				continue
			}
			// In strict mode another address can veto a choice, never create one.
			if relevant(net.IP(r[fam.ipOff : fam.ipOff+fam.ipLen])) {
				matched = true
			} else if !strict {
				continue
			}
			pid := int(*(*uint32)(unsafe.Pointer(&r[fam.pidOff])))
			if !seen[pid] {
				seen[pid] = true
				pids = append(pids, pid)
			}
		}
	}
	if !matched {
		return nil, false
	}
	return pids, true
}

func tcpTable(af uintptr) []byte {
	const ownerPIDListener = 3
	size := uint32(16 << 10)
	for range 5 {
		b := make([]byte, size)
		r, _, _ := procTCPTable.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(&size)), 0, af, ownerPIDListener, 0)
		switch windows.Errno(r) {
		case 0:
			return b
		case windows.ERROR_INSUFFICIENT_BUFFER:
			size += 4 << 10
		default:
			return nil
		}
	}
	return nil
}

// ReadSample reads machine-wide counters; dir picks the disk to report.
func ReadSample(dir string) Sample {
	s := Sample{At: time.Now()}
	var idle, kern, user windows.Filetime
	if r, _, _ := procSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kern)), uintptr(unsafe.Pointer(&user))); r != 0 {
		s.CPUTotal = ticks(kern) + ticks(user) // kernel time includes idle time
		s.CPUBusy = s.CPUTotal - ticks(idle)
	}
	var m struct {
		length, load                                   uint32
		totalPhys, availPhys, totalPage, availPage     uint64
		totalVirtual, availVirtual, availExtendVirtual uint64
	}
	m.length = uint32(unsafe.Sizeof(m))
	if r, _, _ := procMemoryStatus.Call(uintptr(unsafe.Pointer(&m))); r != 0 {
		s.MemTotal, s.MemUsed = m.totalPhys, m.totalPhys-m.availPhys
	}
	if d, err := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`); err == nil {
		var free, total, all uint64
		if windows.GetDiskFreeSpaceEx(d, &free, &total, &all) == nil {
			s.DiskTotal, s.DiskUsed = total, total-all
		}
	}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		row := windows.MibIfRow2{InterfaceIndex: uint32(i.Index)}
		// Bit 0 marks real hardware; virtual switches would count traffic twice.
		if windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row) == nil && row.InterfaceAndOperStatusFlags&1 != 0 {
			s.NetIn += row.InOctets
			s.NetOut += row.OutOctets
		}
	}
	return s
}
