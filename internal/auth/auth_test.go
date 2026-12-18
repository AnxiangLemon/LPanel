package auth

import (
	"strings"
	"testing"
	"time"
)

func TestLoginLimitAndSessions(t *testing.T) {
	dir := t.TempDir()
	a, _ := New(dir, time.Hour)
	if !a.NeedsSetup() {
		t.Fatal("should need setup")
	}
	if a.Setup("short") == nil {
		t.Fatal("weak password accepted")
	}
	const pw = "correct horse battery"
	if err := a.Setup(pw); err != nil {
		t.Fatal(err)
	}
	if a.Setup(pw) != ErrAlready {
		t.Fatal("setup must work only once")
	}
	tok, _, err := a.Login("1.1.1.1", pw)
	if err != nil || !a.Valid(tok) || a.Valid("x") {
		t.Fatal(err)
	}
	b, _ := New(dir, time.Hour)
	if !b.Valid(tok) {
		t.Fatal("a panel restart should keep the login")
	}
	for range 5 {
		if _, _, err := a.Login("2.2.2.2", "wrong password"); err != ErrWrong {
			t.Fatal(err)
		}
	}
	if _, _, err := a.Login("2.2.2.2", pw); err == nil || !strings.Contains(err.Error(), "分钟") {
		t.Fatal("not limited:", err)
	}
	if _, _, err := a.Login("3.3.3.3", pw); err != nil {
		t.Fatal("other addresses must not be affected:", err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := SetPassword(dir, "another password"); err != nil { // from the command line
		t.Fatal(err)
	}
	if a.Valid(tok) {
		t.Fatal("a changed password must end sessions")
	}
	a.Logout(tok)
}
