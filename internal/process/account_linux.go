package process

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func accountID(s string) (uint32, error) {
	id, err := strconv.ParseUint(s, 10, 32)
	if err != nil || id == 1<<32-1 {
		return 0, fmt.Errorf("无效的 UID 或 GID：%q", s)
	}
	return uint32(id), nil
}

// Resolve the account on each launch. A missing account must not prevent
// unrelated projects from loading, or fall back to the panel's privileges.
func (s Spec) credentials(cmd *exec.Cmd) (*syscall.Credential, error) {
	if s.User == "" {
		if s.Group != "" {
			return nil, errors.New("Linux 运行组需要同时指定运行用户")
		}
		return nil, nil
	}
	var u *user.User
	var err error
	if strings.Trim(s.User, "0123456789") == "" {
		if _, err = accountID(s.User); err == nil {
			u, err = user.LookupId(s.User)
		}
	} else {
		u, err = user.Lookup(s.User)
	}
	if err != nil {
		return nil, fmt.Errorf("Linux 运行用户 %q 无法解析：%w", s.User, err)
	}
	uid, err := accountID(u.Uid)
	if err != nil {
		return nil, err
	}
	group := u.Gid
	if s.Group != "" {
		var g *user.Group
		if strings.Trim(s.Group, "0123456789") == "" {
			if _, err = accountID(s.Group); err == nil {
				g, err = user.LookupGroupId(s.Group)
			}
		} else {
			g, err = user.LookupGroup(s.Group)
		}
		if err != nil {
			return nil, fmt.Errorf("Linux 运行组 %q 无法解析：%w", s.Group, err)
		}
		group = g.Gid
	}
	gid, err := accountID(group)
	if err != nil {
		return nil, err
	}
	if int(uid) != os.Geteuid() {
		// Do not pass the panel's private environment across user boundaries.
		// Explicit project variables are applied after these defaults.
		cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	}
	cmd.Env = append(cmd.Env, "HOME="+u.HomeDir, "USER="+u.Username, "LOGNAME="+u.Username)
	if int(uid) == os.Geteuid() && int(gid) == os.Getegid() {
		return nil, nil
	}
	if os.Geteuid() != 0 {
		return nil, errors.New("当前面板没有切换 Linux 运行用户或组的权限")
	}
	groups, err := u.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("无法查询用户 %q 的附加组：%w", s.User, err)
	}
	cred := &syscall.Credential{Uid: uid, Gid: gid}
	for _, g := range groups {
		id, err := accountID(g)
		if err != nil {
			return nil, err
		}
		if id != gid && g != u.Gid {
			cred.Groups = append(cred.Groups, id)
		}
	}
	return cred, nil
}

func (s Spec) prepare(cmd *exec.Cmd) error {
	cred, err := s.credentials(cmd)
	if err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: cred}
	dir := s.Dir
	if dir == "" {
		dir = "."
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("工作目录不存在或无法访问：%s", dir)
	}
	if st, err := os.Stat(cmd.Path); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("找不到可执行文件：%s", cmd.Path)
	}
	paths := append([]string{dir, cmd.Path, s.Interpreter}, s.ReadFiles...)
	index, err := deniedPath(cred, paths)
	if err != nil {
		return err
	}
	who := s.User
	if who == "" {
		who = strconv.Itoa(os.Geteuid())
	}
	switch index {
	case -1:
		return nil
	case 0:
		return fmt.Errorf("运行用户 %s 无法进入工作目录，请检查目录及父目录权限：%s", who, dir)
	case 1:
		return fmt.Errorf("运行用户 %s 无法执行程序，请检查执行权限及父目录权限：%s", who, cmd.Path)
	case 2:
		return fmt.Errorf("运行用户 %s 无法执行解释器或动态加载器：%s", who, s.Interpreter)
	default:
		return fmt.Errorf("运行用户 %s 无法读取必需文件：%s", who, paths[index])
	}
}

// Let the kernel evaluate parent traversal, ACLs and mount options. Never
// change credentials of the panel itself, or run any part of the upload.
func deniedPath(cred *syscall.Credential, paths []string) (int, error) {
	if cred == nil {
		for i, path := range paths {
			if i == 2 && path == "" {
				continue
			}
			mode := uint32(unix.X_OK)
			if i >= 3 {
				mode = unix.R_OK
			}
			if err := unix.Faccessat(unix.AT_FDCWD, path, mode, unix.AT_EACCESS); err != nil {
				return i, nil
			}
		}
		return -1, nil
	}
	// One unprivileged check for all paths. Only positional arguments carry
	// user data. The exit code identifies the first failure.
	const check = `[ -x "$1" ] || exit 1
[ -x "$2" ] || exit 2
[ -z "$3" ] || [ -x "$3" ] || exit 3
shift 3
n=4
for file do
	[ -r "$file" ] || exit "$n"
	n=$((n+1))
done`
	cmd := exec.Command("/bin/sh", append([]string{"-c", check, "lpanel-check"}, paths...)...)
	cmd.Dir, cmd.Env = "/", []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() > 0 && exit.ExitCode() <= len(paths) {
			return exit.ExitCode() - 1, nil
		}
		return -1, fmt.Errorf("无法切换用户检查运行权限：%w", err)
	}
	return -1, nil
}

type procAccount struct{ uid, name string }

// The effective user can change after exec. Refresh during ordinary usage
// sampling, and only look up a name when the UID changes.
func (p *Proc) refreshUser() {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", p.PID))
	if err != nil {
		return
	}
	_, b, _ = bytes.Cut(b, []byte("\nUid:"))
	line, _, _ := bytes.Cut(b, []byte{'\n'})
	fields := bytes.Fields(line)
	if len(fields) < 2 {
		return
	}
	uid := string(fields[1])
	if old := p.sys.account.Load(); old != nil && old.uid == uid {
		return
	}
	name := uid
	if uid == "0" {
		name = "root"
	} else if u, err := user.LookupId(uid); err == nil {
		name = u.Username
	}
	p.sys.account.Store(&procAccount{uid, name})
}

func (p *Proc) RunUser() string {
	if a := p.sys.account.Load(); a != nil {
		return a.name
	}
	return ""
}
