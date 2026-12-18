// Package store keeps the panel's own files: atomic writes and the audit trail.
package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// WriteFile replaces path atomically. Antivirus tools on Windows may hold the
// target for a moment, so the rename is retried briefly.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	for i := 0; ; i++ {
		if err = os.Rename(tmp, path); err == nil || i == 5 {
			return err
		}
		time.Sleep(time.Duration(50*(i+1)) * time.Millisecond)
	}
}

func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(path, b, 0o600)
}

// ReadJSON leaves v unchanged when the file does not exist.
func ReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// Actor is who asked for something.
type Actor struct {
	User string
	IP   string
}

var System = Actor{User: "系统", IP: "本机"}

type Entry struct {
	Time    time.Time `json:"time"`
	User    string    `json:"user"`
	IP      string    `json:"ip"`
	Project string    `json:"project,omitempty"`
	Action  string    `json:"action"`
	OK      bool      `json:"ok"`
	Detail  string    `json:"detail,omitempty"`
}

// Audit appends one JSON line per operation, one file per month. It is never
// cleaned up together with ordinary logs.
type Audit struct {
	dir string
	mu  sync.Mutex
}

func NewAudit(dir string) *Audit { return &Audit{dir: dir} }

func (a *Audit) Add(who Actor, project, action string, err error, detail string) {
	e := Entry{Time: time.Now(), User: who.User, IP: who.IP, Project: project, Action: action, OK: err == nil, Detail: detail}
	if err != nil {
		e.Detail = err.Error()
	}
	b, _ := json.Marshal(e)
	a.mu.Lock()
	defer a.mu.Unlock()
	f, ferr := os.OpenFile(filepath.Join(a.dir, "audit-"+e.Time.Format("2006-01")+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

// Recent returns the newest entries first; project "" means all.
func (a *Audit) Recent(project string, limit int) []Entry {
	files, _ := filepath.Glob(filepath.Join(a.dir, "audit-*.jsonl"))
	slices.Sort(files)
	slices.Reverse(files)
	out := []Entry{}
	for _, name := range files {
		var ring []Entry
		f, err := os.Open(name)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			if project != "" && !strings.Contains(sc.Text(), project) {
				continue
			}
			var e Entry
			if json.Unmarshal(sc.Bytes(), &e) != nil || project != "" && e.Project != project {
				continue
			}
			if ring = append(ring, e); len(ring) > 2*limit {
				ring = slices.Clone(ring[len(ring)-limit:])
			}
		}
		f.Close()
		slices.Reverse(ring)
		if out = append(out, ring...); len(out) >= limit {
			return out[:limit]
		}
	}
	return out
}
