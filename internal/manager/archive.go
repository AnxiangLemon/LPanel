package manager

import (
	"archive/zip"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/bodgit/sevenzip"
)

func archiveExt(name string) string {
	switch ext := strings.ToLower(filepath.Ext(name)); ext {
	case ".zip", ".7z":
		return ext
	default:
		return ""
	}
}

// Both formats use the same staging directory, path checks and output budget.
func unpack(src, dir, ext string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	dst := extraction{root: root, left: maxUnpacked}
	switch ext {
	case ".zip":
		z, err := zip.OpenReader(src)
		if err != nil {
			return errors.New("压缩包无法打开")
		}
		defer z.Close()
		for _, f := range z.File {
			// archive/zip checks the CRC when the reader reaches EOF.
			if err := dst.add(f.Name, f.Mode(), f.UncompressedSize64, 0, f.Open); err != nil {
				return err
			}
		}
	case ".7z":
		z, err := sevenzip.OpenReader(src)
		if err != nil {
			return errors.New("7z 压缩包无法打开，请检查文件是否完整、未加密且未分卷")
		}
		defer z.Close()
		// Read in archive order and close each file before opening the next
		// so that solid archives can reuse the same decompression stream.
		for _, f := range z.File {
			if err := dst.add(f.Name, f.Mode(), f.UncompressedSize, f.CRC32, f.Open); err != nil {
				return err
			}
		}
	default:
		return errors.New("不支持的压缩包格式")
	}
	return nil
}

type extraction struct {
	root *os.Root
	left uint64
}

func (d *extraction) add(name string, mode os.FileMode, size uint64, crc uint32, open func() (io.ReadCloser, error)) error {
	path := filepath.FromSlash(strings.ReplaceAll(name, `\`, "/"))
	if !filepath.IsLocal(path) {
		return fmt.Errorf("压缩包中有不允许的路径：%s", name)
	}
	if !mode.IsRegular() && !mode.IsDir() {
		return fmt.Errorf("压缩包中有不支持的文件类型：%s", name)
	}
	if mode.IsDir() || strings.HasSuffix(path, string(filepath.Separator)) {
		return d.root.MkdirAll(path, 0o755)
	}
	if size > d.left {
		return errors.New("解压后的文件超过 4 GB")
	}
	if err := d.root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	in, err := open()
	if err != nil {
		return fmt.Errorf("解压 %s 失败：%w", name, err)
	}
	out, err := d.root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644|mode.Perm()&0o111)
	if err != nil {
		in.Close()
		return err
	}
	// 7z exposes per-file CRCs but does not verify them on read. Zero is
	// also used for entries that have no stored checksum.
	var src io.Reader = io.LimitReader(in, int64(size)+1)
	h := crc32.NewIEEE()
	if crc != 0 {
		src = io.TeeReader(src, h)
	}
	n, err := io.Copy(out, src)
	if err = errors.Join(err, in.Close(), out.Close()); err != nil {
		return fmt.Errorf("解压 %s 失败：%w", name, err)
	}
	if n != int64(size) || (crc != 0 && h.Sum32() != crc) {
		return fmt.Errorf("解压 %s 失败：文件大小或校验和不匹配", name)
	}
	d.left -= size
	return nil
}
