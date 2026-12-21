package logs

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func Rotate(path string, max int64, keep int) error {
	return RotateContext(context.Background(), path, max, keep)
}

// RotateContext must keep the original file open: the program keeps appending
// to it even when the panel is restarted. Copy any tail that arrived during
// the copy and close. A write between the final stat and truncate can still
// be lost without cooperation from the program.
func RotateContext(ctx context.Context, path string, max int64, keep int) error {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() <= max {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	live, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer live.Close()
	current, err := live.Stat()
	if err != nil || !os.SameFile(st, current) || current.Size() <= max {
		return err
	}
	if keep <= 1 {
		return live.Truncate(0)
	}
	return copyAndTruncate(ctx, live, current.Size(), keep)
}

func copyAndTruncate(ctx context.Context, live *os.File, size int64, keep int) error {
	path := live.Name()
	tmp := path + "." + rand.Text() + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	copied, err := stage(ctx, live, out, size)
	if err = errors.Join(err, out.Close(), ctx.Err()); err != nil {
		return err // the original log and its previous backups are intact
	}
	archive := path + ".1"
	if err := shift(path, keep); err != nil {
		return err
	}
	if err := os.Rename(tmp, archive); err != nil {
		return err
	}
	// Windows requires closing the temporary file before renaming it. Finish
	// those expensive steps before taking the last snapshots of the tail.
	tail, err := os.OpenFile(archive, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	err = finishRotation(live, tail, copied)
	return errors.Join(err, tail.Close())
}

// Limit each transfer so shutdown need not wait for an entire large log.
// If writes outpace copying, defer rotation before shifting any old backups.
func stage(ctx context.Context, live, out *os.File, size int64) (int64, error) {
	var copied int64
	end := size
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := io.CopyN(out, live, min(1<<20, end-copied))
		if err != nil {
			return 0, err
		}
		copied += n
		if copied < end {
			continue
		}
		current, err := live.Stat()
		if err != nil {
			return 0, err
		}
		end = current.Size()
		if end < copied || end-size > max(size, 1<<20) {
			return 0, errors.New("文件仍在快速变化，保留当前日志，下次重试")
		}
		if end-copied <= 64<<10 {
			return copied, nil
		}
	}
}

func finishRotation(live, out *os.File, copied int64) error {
	for range 4 { // fixed snapshots also terminate with a continuous writer
		st, err := live.Stat()
		if err != nil {
			return err
		}
		if st.Size() < copied {
			return io.ErrUnexpectedEOF
		}
		if st.Size() == copied {
			break
		}
		n, err := io.CopyN(out, live, st.Size()-copied)
		if err != nil {
			return err
		}
		copied += n
	}
	return live.Truncate(0)
}

// TrimArchives counts only the named console logs and their numbered backups.
// Even when the live logs alone exceed the budget, never delete a live file.
func TrimArchives(ctx context.Context, dir string, names map[string]bool, max int64) (bool, error) {
	if max <= 0 || len(names) == 0 {
		return false, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	var total int64
	var archives []os.FileInfo
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		name := entry.Name()
		live := names[name]
		if !live {
			i := strings.LastIndexByte(name, '.')
			if i < 0 || !names[name[:i]] {
				continue
			}
			n, err := strconv.Atoi(name[i+1:])
			if err != nil || n < 1 || strconv.Itoa(n) != name[i+1:] {
				continue
			}
		}
		st, err := entry.Info()
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		total += st.Size()
		if !live {
			archives = append(archives, st)
		}
	}
	if total <= max {
		return false, nil
	}
	slices.SortFunc(archives, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	for _, a := range archives {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		path := filepath.Join(dir, a.Name())
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		total -= a.Size()
		if total <= max {
			return false, nil
		}
	}
	return true, nil
}
