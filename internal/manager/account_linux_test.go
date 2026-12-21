package manager

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxProjectAccount(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	b := newBench(t)
	if os.Geteuid() == 0 {
		account, err = user.Lookup("nobody")
		if err != nil || account.Uid == "0" {
			t.Skip("no unprivileged nobody user")
		}
		// Both the temporary project directory and its test-only parent
		// must be traversable by the managed program.
		b.must(os.Chmod(filepath.Dir(b.dir), 0o711))
		b.must(os.Chmod(b.dir, 0o711))
	}
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	p.Linux.User = account.Uid
	_, err = b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	old := b.until("serving first version", routed)
	if old.RunUser != account.Username {
		t.Fatalf("expected %q, got %q", account.Username, old.RunUser)
	}
	next := b.upload(ver("v2", "aaaa", "ok"), "v2")
	path := b.m.all()[0].exeIn(p, next)
	b.must(os.Chmod(path, 0o644))
	if err := b.m.Deploy(p.ID, me, next); err == nil || !strings.Contains(err.Error(), "执行权限") ||
		b.view().PID != old.PID {
		t.Fatalf("non-executable release affected running program: %v", err)
	}
	b.must(os.Chmod(path, 0o755))
	b.must(b.m.Deploy(p.ID, me, next))
	current := b.until("serving next version", func(v View) bool { return routed(v) && v.Release == next })
	b.reopen()
	adopted := b.until("adopting version", routed)
	if adopted.PID != current.PID || current.RunUser != account.Username || adopted.RunUser != account.Username {
		t.Fatalf("account after switch and adoption: %q / %q", current.RunUser, adopted.RunUser)
	}
	p.Linux.User = ""
	_, err = b.m.Put(p, me)
	b.must(err)
	if v := b.view(); !v.Pending || v.RunUser != account.Username || v.PID != adopted.PID {
		t.Fatalf("editing the account changed the running user: %+v", v)
	}
	b.reopen()
	if v := b.until("adopting pending account edit", routed); !v.Pending || v.RunUser != account.Username || v.PID != adopted.PID {
		t.Fatalf("lost pending account edit on adoption: %+v", v)
	}
}

func TestRestartKeepsProcessOnInvalidAccount(t *testing.T) {
	b := newBench(t)
	b.add(false, "")
	p := b.p
	b.must(b.m.Start(p.ID, me))
	old := b.until("running", running)
	p.Linux.User = "lpanel-account-not-present"
	_, err := b.m.Put(p, me)
	b.must(err)
	if err := b.m.Restart(p.ID, me); err == nil || !strings.Contains(err.Error(), p.Linux.User) {
		t.Fatalf("invalid account must prevent restart: %v", err)
	}
	if v := b.view(); !running(v) || !v.Pending || v.PID != old.PID || v.RunUser != old.RunUser {
		t.Fatalf("invalid account affected original process: %+v", v)
	}
}
