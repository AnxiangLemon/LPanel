package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/store"
)

// Release is one uploaded or imported version. Its files sit in a directory of
// their own and are never overwritten.
type Release struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	File     string    `json:"file"`
	Platform string    `json:"platform,omitempty"` // display only, older records may omit it
	SHA256   string    `json:"sha256"`
	Size     int64     `json:"size"`
	Created  time.Time `json:"created"`
	Deployed time.Time `json:"deployed,omitzero"`
	State    string    `json:"state,omitempty"`  // current, previous, busy; filled in for the browser
	Reused   bool      `json:"reused,omitempty"` // an upload matched this existing version
}

const (
	maxUpload   = 2 << 30
	maxUnpacked = 4 << 30
)

func (u *unit) releaseRoot() string { return filepath.Join(u.m.Dir, "releases", u.id) }

func (u *unit) exeIn(cfg config.Project, rid string) string {
	return filepath.Join(u.m.Dir, "releases", cfg.ID, rid, filepath.Base(cfg.Exe))
}

func (u *unit) loadReleases() []Release {
	names, _ := filepath.Glob(filepath.Join(u.releaseRoot(), "*.json"))
	out := []Release{}
	for _, n := range names {
		var r Release
		if store.ReadJSON(n, &r) == nil && r.ID != "" {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Release) int { return b.Created.Compare(a.Created) })
	return out
}

func (u *unit) release(id string) (Release, error) {
	for _, r := range u.loadReleases() {
		if r.ID == id {
			return r, nil
		}
	}
	return Release{}, errors.New("找不到这个版本")
}

func (u *unit) saveRelease(r Release) error {
	r.State = ""
	if err := store.WriteJSON(filepath.Join(u.releaseRoot(), r.ID+".json"), r); err != nil {
		return err
	}
	u.releasesChanged()
	return nil
}

// Browsers can skip listing every release on unrelated status snapshots.
func (u *unit) releasesChanged() {
	u.releasesRev.Add(1)
	u.m.Changed()
}

// A first import or an explicit selection while stopped reaches the gate
// without switchOver. Count it for retention only after it serves traffic.
func (u *unit) recordDeployment(inst *instance, started time.Time) {
	r, err := u.release(inst.Release)
	if err != nil || !r.Deployed.IsZero() && (!inst.Selected || !started.After(r.Deployed)) {
		return
	}
	r.Deployed = started
	if err := u.saveRelease(r); err != nil {
		u.m.log.Printf("%s：记录版本 %s 的部署时间失败：%v", u.id, inst.Release, err)
	}
}

// ensureRelease returns the version to run, importing the original program the
// first time.
func (u *unit) ensureRelease(cfg config.Project) (Release, error) {
	u.mu.Lock()
	id := u.st.Release
	u.mu.Unlock()
	if id != "" {
		r, err := u.release(id)
		if err == nil {
			r.Platform, err = inspectProgram(u.exeIn(cfg, id))
			if err == nil {
				err = checkReleaseFiles(cfg, u.exeIn(cfg, id))
			}
			if !errors.Is(err, os.ErrNotExist) {
				return r, err
			}
		}
		return Release{}, fmt.Errorf("版本 %s 的文件不完整，请重新上传或选择其他版本", id)
	}
	// The first import contains only the executable. Don't select an
	// incomplete version when the project requires additional files.
	if err := checkFirstImport(cfg); err != nil {
		return Release{}, err
	}
	f, err := os.Open(cfg.Exe)
	if err != nil {
		return Release{}, fmt.Errorf("找不到可执行文件：%s", cfg.Exe)
	}
	defer f.Close()
	r, err := u.importFile(cfg, f, filepath.Base(cfg.Exe), "首次导入")
	if err != nil {
		return Release{}, err
	}
	if err := checkReleaseFiles(cfg, u.exeIn(cfg, r.ID)); err != nil {
		return Release{}, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.st.Release = r.ID
	return r, u.save()
}

// dropUnfinishedUploads removes what uploads left behind when the panel was
// killed or the power went off midway. Only one panel runs per directory, so
// none of these is still being written.
func (m *Manager) dropUnfinishedUploads() {
	left, _ := filepath.Glob(filepath.Join(m.Dir, "releases", "*", ".upload-*"))
	for _, d := range left {
		if err := os.RemoveAll(d); err != nil {
			m.log.Printf("清理未完成的上传 %s：%v", d, err)
		} else {
			m.log.Printf("已清理未完成的上传 %s", d)
		}
	}
}

// importFile stores a program, or an archive holding one, as a new version.
func (u *unit) importFile(cfg config.Project, in io.Reader, name, label string) (Release, error) {
	root := u.releaseRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return Release{}, err
	}
	tmp, err := os.MkdirTemp(root, ".upload-")
	if err != nil {
		return Release{}, err
	}
	defer os.RemoveAll(tmp)
	exe := filepath.Base(cfg.Exe)
	ext := archiveExt(name)
	dir := filepath.Join(tmp, "files")
	raw := filepath.Join(dir, exe)
	if ext != "" {
		raw = filepath.Join(tmp, "upload"+ext)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return Release{}, err
	}
	sum, size, err := receive(raw, in)
	if err != nil {
		return Release{}, err
	}
	for _, r := range u.loadReleases() {
		// Renaming a single program to .7z must still run the archive checks.
		if r.SHA256 == sum && archiveExt(r.File) == ext {
			// Check the stored program we would actually run, including older
			// versions that predate platform checks. A missing copy can be replaced.
			r.Platform, err = inspectProgram(u.exeIn(cfg, r.ID))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return Release{}, err
			}
			r.Reused = true
			return r, nil
		}
	}
	if ext != "" {
		if err := unpack(raw, dir, ext); err != nil {
			return Release{}, err
		}
		if dir, err = locate(dir, exe); err != nil {
			return Release{}, err
		}
	}
	program := filepath.Join(dir, exe)
	platform, err := inspectProgram(program)
	if err != nil {
		return Release{}, err
	}
	if runtime.GOOS == "linux" {
		if err := os.Chmod(program, 0o755); err != nil {
			return Release{}, err
		}
	}
	now := time.Now()
	r := Release{ID: now.Format("20060102-150405") + "-" + sum[:8], Label: strings.TrimSpace(label), File: filepath.Base(name), Platform: platform, SHA256: sum, Size: size, Created: now}
	if r.Label == "" {
		r.Label = now.Format("01-02 15:04")
	}
	if err := rename(dir, filepath.Join(root, r.ID)); err != nil {
		return Release{}, err
	}
	return r, u.saveRelease(r)
}

// rename retries because antivirus tools like to open a file just written.
func rename(from, to string) (err error) {
	for i := range 8 {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(time.Duration(100*(i+1)) * time.Millisecond)
	}
	return fmt.Errorf("无法保存版本文件：%w", err)
}

func receive(path string, in io.Reader) (sum string, size int64, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	w := &uploadWriter{out: io.MultiWriter(f, h), space: diskBudget{dir: filepath.Dir(path)}}
	size, err = io.Copy(w, io.LimitReader(in, maxUpload+1))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return "", 0, fmt.Errorf("接收文件失败：%w", err)
	}
	if size > maxUpload {
		return "", 0, errors.New("文件超过 2 GB")
	}
	if size == 0 {
		return "", 0, errors.New("文件是空的")
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

// locate works only in the freshly unpacked staging directory. Prefer the
// registered name even if its contents turn out to be invalid.
func locate(dir, exe string) (string, error) {
	list, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(list) == 1 && list[0].IsDir() {
		dir = filepath.Join(dir, list[0].Name())
		list, err = os.ReadDir(dir)
		if err != nil {
			return "", err
		}
	}
	target := filepath.Join(dir, exe)
	if st, err := os.Lstat(target); err == nil {
		if !st.Mode().IsRegular() {
			return "", fmt.Errorf("压缩包中的 %s 是目录或特殊文件，请将主程序命名为 %s", exe, exe)
		}
		return dir, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var candidate string
	for _, f := range list {
		if !f.Type().IsRegular() || !possibleMain(dir, f.Name(), exe) {
			continue
		}
		if candidate != "" {
			return "", fmt.Errorf("压缩包中有多个可能的主程序，请将要启动的程序命名为 %s", exe)
		}
		candidate = filepath.Join(dir, f.Name())
	}
	if candidate == "" {
		// Distributions often ship bin/app-linux-amd64 for an installation
		// registered as app. Never guess between unrelated files under bin/.
		bin := filepath.Join(dir, "bin")
		target := filepath.Join(bin, exe)
		if st, err := os.Lstat(target); err == nil && st.Mode().IsRegular() {
			return bin, nil
		} else if errors.Is(err, os.ErrNotExist) {
			src := filepath.Join(bin, platformFilename(exe))
			if st, err := os.Lstat(src); err == nil && st.Mode().IsRegular() {
				return bin, rename(src, target)
			}
		}
		return "", fmt.Errorf("压缩包中没有找到 %s，请检查主程序名称和目录", exe)
	}
	return dir, rename(candidate, target)
}

func platformFilename(exe string) string {
	ext := ""
	if runtime.GOOS == "windows" {
		ext = filepath.Ext(exe)
	}
	return strings.TrimSuffix(exe, ext) + "-" + runtime.GOOS + "-" + nativeArch + ext
}

// The selected program always goes through the normal platform check after
// renaming. Avoid guessing between multiple Windows executables or launchers.
func possibleMain(dir, name, exe string) bool {
	if runtime.GOOS == "windows" {
		ext := strings.ToLower(filepath.Ext(exe))
		return (ext == ".exe" || ext == ".bat" || ext == ".cmd") && strings.EqualFold(filepath.Ext(name), ext)
	}
	// A ZIP created on Windows often loses executable bits. Check Linux
	// headers instead, excluding libraries that look like position-independent binaries.
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".dll") || strings.HasSuffix(lower, ".so") || strings.Contains(lower, ".so.") {
		return false
	}
	_, err := inspectProgram(filepath.Join(dir, name))
	return err == nil
}

// protected lists versions that must never be cleaned up. Callers hold mu.
func (u *unit) protected() map[string]string {
	m := map[string]string{}
	put := func(id, why string) {
		if id != "" && m[id] == "" {
			m[id] = why
		}
	}
	put(u.selectedRelease(), "current")
	// A disabled rolling deployment may be selected again when re-enabled.
	put(u.st.Release, "busy")
	if r := u.st.Restarting; r != nil {
		put(r.Target, "busy")
	}
	for _, i := range []*instance{u.st.Cur, u.st.Next, u.st.Old} {
		if i != nil {
			put(i.Release, "busy")
		}
	}
	put(u.st.Previous, "previous")
	return m
}

// Callers hold mu through removal. A candidate can already be starting before
// its process is recorded in st.Next, so protected alone is not sufficient.
func (u *unit) canRemoveRelease(id string) bool {
	return !u.removed && u.cfg.Mode != config.Watch && !u.update.switching() && u.protected()[id] == ""
}

// prune keeps the newest versions and everything still referenced. It only
// ever touches the panel's own releases directory.
func (u *unit) prune() {
	list := u.loadReleases()
	last := func(r Release) time.Time {
		if r.Deployed.After(r.Created) {
			return r.Deployed
		}
		return r.Created
	}
	slices.SortFunc(list, func(a, b Release) int { return last(b).Compare(last(a)) })
	for i, r := range list {
		// Another deployment may have started while we read the directory.
		u.mu.Lock()
		cfg := u.cfg.Update
		if cfg.Keep > 0 && i >= cfg.Keep && u.canRemoveRelease(r.ID) {
			u.removeRelease(r.ID)
		}
		u.mu.Unlock()
	}
}

func (u *unit) removeRelease(id string) error {
	if err := os.RemoveAll(filepath.Join(u.releaseRoot(), id)); err != nil {
		return fmt.Errorf("无法删除版本文件：%w", err)
	}
	if err := os.Remove(filepath.Join(u.releaseRoot(), id+".json")); err != nil {
		return err
	}
	u.releasesChanged()
	return nil
}
