// Package auth holds the single administrator password, sessions and the
// limits on failed logins.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"lpanel/internal/store"
)

var (
	ErrWrong   = errors.New("密码错误")
	ErrNotSet  = errors.New("还没有设置管理员密码")
	ErrAlready = errors.New("管理员密码已经设置过")
)

type Auth struct {
	dir string
	ttl time.Duration

	mu       sync.Mutex
	hash     []byte
	modified time.Time
	sessions map[string]time.Time // sha256(token) → expiry

	checking sync.Mutex // one bcrypt at a time keeps a flood from using all CPUs
	fails    map[string]*fail
}

type fail struct {
	n     int
	until time.Time
	last  time.Time
}

func New(dataDir string, ttl time.Duration) (*Auth, error) {
	a := &Auth{dir: dataDir, ttl: ttl, sessions: map[string]time.Time{}, fails: map[string]*fail{}}
	a.reload()
	if err := store.ReadJSON(a.sessionPath(), &a.sessions); err != nil {
		a.sessions = map[string]time.Time{}
	}
	return a, nil
}

func (a *Auth) passPath() string    { return filepath.Join(a.dir, "password") }
func (a *Auth) sessionPath() string { return filepath.Join(a.dir, "sessions.json") }

// reload notices a password set from the command line; that also ends every
// session. Callers hold mu or own a exclusively.
func (a *Auth) reload() {
	st, err := os.Stat(a.passPath())
	if err != nil {
		a.hash = nil
		return
	}
	if st.ModTime().Equal(a.modified) && a.hash != nil {
		return
	}
	b, err := os.ReadFile(a.passPath())
	if err != nil {
		return
	}
	if a.hash != nil && string(a.hash) != string(b) {
		a.sessions = map[string]time.Time{}
		a.save()
	}
	a.hash, a.modified = b, st.ModTime()
}

func (a *Auth) NeedsSetup() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reload()
	return a.hash == nil
}

func CheckPassword(p string) error {
	switch {
	case utf8.RuneCountInString(p) < 6:
		return errors.New("密码至少 6 个字符")
	case len(p) > 72:
		return errors.New("密码太长，最多 72 个字节")
	}
	return nil
}

// SetPassword stores a new password. It is also used by the passwd command.
func SetPassword(dataDir, p string) error {
	if err := CheckPassword(p); err != nil {
		return err
	}
	h, err := bcrypt.GenerateFromPassword([]byte(p), 11)
	if err != nil {
		return err
	}
	return store.WriteFile(filepath.Join(dataDir, "password"), h, 0o600)
}

func (a *Auth) Setup(p string) error {
	if !a.NeedsSetup() {
		return ErrAlready
	}
	return SetPassword(a.dir, p)
}

// Change replaces the password and ends all sessions, the caller's included.
func (a *Auth) Change(ip, old, next string) error {
	if err := a.verify(ip, old); err != nil {
		return err
	}
	if err := SetPassword(a.dir, next); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessions = map[string]time.Time{}
	a.save()
	a.hash = nil
	a.reload()
	return nil
}

func (a *Auth) Login(ip, p string) (token string, expires time.Time, err error) {
	if err := a.verify(ip, p); err != nil {
		return "", time.Time{}, err
	}
	b := make([]byte, 32)
	rand.Read(b)
	token, expires = hex.EncodeToString(b), time.Now().Add(a.ttl)
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, t := range a.sessions {
		if time.Now().After(t) {
			delete(a.sessions, k)
		}
	}
	a.sessions[key(token)] = expires
	return token, expires, a.save()
}

// verify allows 5 wrong passwords per address, then makes it wait, doubling
// from one minute up to an hour.
func (a *Auth) verify(ip, p string) error {
	a.checking.Lock()
	defer a.checking.Unlock()
	a.mu.Lock()
	a.reload()
	hash := a.hash
	now := time.Now()
	for k, f := range a.fails {
		if now.Sub(f.last) > 2*time.Hour {
			delete(a.fails, k)
		}
	}
	f := a.fails[ip]
	a.mu.Unlock()
	if hash == nil {
		return ErrNotSet
	}
	if f != nil && now.Before(f.until) {
		return fmt.Errorf("失败次数过多，请 %d 分钟后再试", int(math.Ceil(f.until.Sub(now).Minutes())))
	}
	if len(p) <= 72 && bcrypt.CompareHashAndPassword(hash, []byte(p)) == nil {
		a.mu.Lock()
		delete(a.fails, ip)
		a.mu.Unlock()
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if f == nil {
		f = &fail{}
		a.fails[ip] = f
	}
	f.n++
	f.last = now
	if f.n >= 5 {
		f.until = now.Add(min(time.Minute<<min(f.n-5, 6), time.Hour))
	}
	return ErrWrong
}

func (a *Auth) Valid(token string) bool {
	if token == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reload()
	t, ok := a.sessions[key(token)]
	return ok && a.hash != nil && time.Now().Before(t)
}

func (a *Auth) Logout(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, key(token))
	a.save()
}

func (a *Auth) save() error { return store.WriteJSON(a.sessionPath(), a.sessions) }

// key keeps usable tokens out of the sessions file.
func key(token string) string {
	s := sha256.Sum256([]byte(token))
	return hex.EncodeToString(s[:])
}
