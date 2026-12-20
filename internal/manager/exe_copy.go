package manager

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// A project can live under the panel directory, but its standalone copy
// must never overwrite the panel, its state or any managed version.
func validateExeTarget(panelDir, dest string) error {
	base := filepath.Base(dest)
	if !filepath.IsAbs(dest) || !filepath.IsLocal(base) || runtime.GOOS == "windows" && strings.TrimRight(base, ". ") != base {
		return errors.New("同步主程序需要有效的完整文件路径")
	}
	protected := errors.New("主程序不能同步到面板程序、配置或内部目录")
	var roots []os.FileInfo
	for _, name := range []string{"releases", "bin", "data", "logs"} {
		st, err := os.Stat(filepath.Join(panelDir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		roots = append(roots, st)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return err
	}
	// Compare directory identities, including aliases of the panel directory.
	// EvalSymlinks can leave NTFS junctions, which Lstat won't treat as dirs.
	for dir := parent; ; dir = filepath.Dir(dir) {
		st, err := os.Lstat(dir)
		if err != nil || !st.IsDir() {
			return errors.New("同步主程序的目标目录不存在或包含无法确认位置的目录联接")
		}
		for _, root := range roots {
			if os.SameFile(st, root) {
				return protected
			}
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	target, err := os.Lstat(dest)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if target != nil && !target.Mode().IsRegular() {
		return errors.New("主程序只能同步到普通文件，不能是目录或链接")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	for _, path := range []string{
		self, filepath.Join(panelDir, "config.toml"),
		filepath.Join(panelDir, "projects.toml"), filepath.Join(panelDir, "projects.toml.bak"),
	} {
		if sameProgramPath(dest, path) {
			return protected
		}
	}
	return nil
}

type exeCopyReader struct {
	ctx context.Context
	src io.Reader
}

func (r exeCopyReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

// Stage the complete program beside dest. The caller rechecks which release
// is live before renaming the temporary file, or discards it on cancellation.
func prepareExeCopy(ctx context.Context, panelDir, src, dest string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := validateExeTarget(panelDir, dest); err != nil {
		return "", err
	}
	st, err := os.Lstat(src)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("当前版本的主程序不是普通文件")
	}
	if _, err := inspectProgram(src); err != nil {
		return "", err
	}
	mode := st.Mode().Perm()
	old, err := os.Lstat(dest)
	if err == nil {
		mode = old.Mode().Perm()
		if (runtime.GOOS == "windows" || mode&0o100 != 0) && sameContext(ctx, src, dest) {
			return "", ctx.Err()
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dest), ".lpanel-sync-*")
	if err != nil {
		return "", err
	}
	// Wrap the input to avoid an uninterruptible whole-file transfer.
	n, err := io.Copy(out, exeCopyReader{ctx, in})
	if err == nil && n != st.Size() {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = setExePermissions(out, old, mode|0o100)
	}
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close(), ctx.Err()); err != nil {
		os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}
