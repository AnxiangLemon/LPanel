package process

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAccountChecks(t *testing.T) {
	t.Setenv("LPANEL_TEST_INHERITED", "visible")
	dir := t.TempDir()
	exe := filepath.Join(dir, "app")
	s := Spec{Exe: exe, Dir: dir, User: strconv.Itoa(os.Geteuid()), Group: strconv.Itoa(os.Getegid())}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(s); err == nil || !strings.Contains(err.Error(), "执行权限") {
		t.Fatalf("missing execute bit: %v", err)
	}
	if err := os.Chmod(exe, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckAccess(); err != nil {
		t.Fatal(err)
	}
	if cmd, err := s.command(); err != nil || !strings.Contains(strings.Join(cmd.Env, "\n"), "LPANEL_TEST_INHERITED=visible") {
		t.Fatalf("same user did not inherit environment: %v", err)
	}
	for _, c := range []struct{ user, group string }{
		{"", "root"}, {"4294967296", ""}, {"root", "4294967295"}, {"lpanel-missing-user", ""}, {s.User, "lpanel-missing-group"},
	} {
		bad := s
		bad.User, bad.Group = c.user, c.group
		if err := bad.CheckAccess(); err == nil {
			t.Errorf("accepted unknown account: %+v", c)
		}
	}
	if os.Geteuid() != 0 {
		s.User, s.Group = "root", ""
		if err := s.CheckAccess(); err == nil || !strings.Contains(err.Error(), "切换") {
			t.Errorf("unprivileged identity switch: %v", err)
		}
	}
}

func TestDropProjectPrivileges(t *testing.T) {
	t.Setenv("LPANEL_TEST_INHERITED", "private")
	if os.Geteuid() != 0 {
		t.Skip("changing UID needs root")
	}
	u, err := user.Lookup("nobody")
	if err != nil || u.Uid == "0" {
		t.Skip("no unprivileged nobody user")
	}
	group, err := user.LookupGroupId(u.Gid)
	if err != nil {
		t.Fatal(err)
	}
	// A testing.T directory has a private parent. Only open this disposable
	// directory, never alter the test harness or the temp directory itself.
	dir, err := os.MkdirTemp("", "lpanel-user-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	exe := filepath.Join(dir, "my 'program $1")
	data := filepath.Join(dir, "file $(name)")
	s := Spec{Exe: exe, Dir: dir, User: u.Username, Group: group.Name, ReadFiles: []string{exe, data},
		Log: filepath.Join(dir, "out"), Env: []string{"LOGNAME=app"}}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.WriteFile(exe, []byte(`#!/bin/sh
[ -z "$LPANEL_TEST_INHERITED" ] || exit 1
printf '%s %s %s ' "$HOME" "$USER" "$LOGNAME"
id -g
exec /bin/sleep 30
`), 0o700))
	check(os.WriteFile(data, nil, 0o600))
	for _, step := range []struct {
		target, message string
		mode            os.FileMode
	}{{dir, "工作目录", 0o755}, {exe, "执行权限", 0o755}, {data, "必需文件", 0o644}} {
		if err := s.CheckAccess(); err == nil || !strings.Contains(err.Error(), step.message) || !strings.Contains(err.Error(), step.target) {
			t.Fatalf("expected denial of %s: %v", step.target, err)
		}
		check(os.Chmod(step.target, step.mode))
	}
	check(s.CheckAccess())
	copy := s
	copy.Interpreter = filepath.Join(dir, "private-loader")
	check(os.WriteFile(copy.Interpreter, nil, 0o700))
	if err := copy.CheckAccess(); err == nil || !strings.Contains(err.Error(), "解释器") {
		t.Fatalf("inaccessible loader passed the account check: %v", err)
	}
	if _, err := os.Stat(s.Log); !os.IsNotExist(err) {
		t.Fatal("check created a log or started the program")
	}
	p, err := Start(s)
	check(err)
	defer func() { p.Kill(); wait(t, p) }()
	q, err := Attach(p.Identity)
	check(err)
	if p.RunUser() != u.Username || q.RunUser() != u.Username {
		t.Fatalf("unexpected running identity: %q / %q", p.RunUser(), q.RunUser())
	}
	want := fmt.Sprintf("%s %s app %s\n", u.HomeDir, u.Username, u.Gid)
	for deadline := time.Now().Add(3 * time.Second); ; {
		b, _ := os.ReadFile(s.Log)
		if string(b) == want {
			break
		}
		if p.Exited() || time.Now().After(deadline) {
			t.Fatalf("env/group: expected %q, got %q", want, b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	check(q.Interrupt())
	wait(t, q)
}
