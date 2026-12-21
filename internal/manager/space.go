package manager

import (
	"fmt"
	"io"
)

// Check the filesystem containing the staging area. The incoming file and
// extracted files coexist until the version has been committed. Recheck every
// 16 MiB rather than making a system call on each buffer or tiny file.
type diskBudget struct {
	dir  string
	left uint64
}

func (b *diskBudget) reserve(n uint64) error {
	if n <= b.left {
		b.left -= n
		return nil
	}
	free, err := diskAvailable(b.dir)
	if err != nil {
		// A volume may not report space. File writes still report ENOSPC.
		b.left = 16 << 20
		return nil
	}
	if err := checkSpace(free, n); err != nil {
		return err
	}
	b.left = min(16<<20, free-n)
	return nil
}

func checkSpace(free, need uint64) error {
	if need > free {
		return fmt.Errorf("版本目录磁盘空间不足，当前可用 %d 字节，写入至少需要 %d 字节", free, need)
	}
	return nil
}

type uploadWriter struct {
	out   io.Writer
	space diskBudget
}

func (w *uploadWriter) Write(p []byte) (int, error) {
	if err := w.space.reserve(uint64(len(p))); err != nil {
		return 0, err
	}
	return w.out.Write(p)
}
