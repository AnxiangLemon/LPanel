package manager

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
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
	name = strings.ToLower(name)
	if strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz") {
		return ".tar.gz" // reuse identical uploads under either spelling
	}
	switch ext := filepath.Ext(name); ext {
	case ".zip", ".7z":
		return ext
	default:
		return ""
	}
}

// All formats use the same staging directory, path checks and output budget.
func unpack(src, dir, ext string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	dst := extraction{root: root, left: maxUnpacked, space: diskBudget{dir: dir}}
	switch ext {
	case ".tar.gz":
		return dst.tarGz(src)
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

func (d *extraction) tarGz(src string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return errors.New("tar.gz 压缩包无法打开，请检查文件格式及完整性")
	}
	defer gz.Close()
	// Bound the entire stream, including headers and padding not counted by add.
	stream := &io.LimitedReader{R: gz, N: maxUnpacked + 64<<20}
	tr := tar.NewReader(stream)
	open := func() (io.ReadCloser, error) { return io.NopCloser(tr), nil }
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("tar.gz 压缩包不完整或已损坏：%w", err)
		}
		switch h.Typeflag {
		case tar.TypeXGlobalHeader:
			continue // metadata emitted by e.g. git archive
		case tar.TypeDir, tar.TypeReg:
			if err := d.add(h.Name, h.FileInfo().Mode(), uint64(h.Size), 0, open); err != nil {
				return err
			}
		default:
			return fmt.Errorf("压缩包中有不支持的文件类型：%s", h.Name)
		}
	}
	// tar ends before gzip's trailer. Read through padding to verify the CRC.
	if _, err := io.Copy(io.Discard, stream); err != nil {
		return fmt.Errorf("tar.gz 压缩包不完整或已损坏：%w", err)
	}
	if stream.N == 0 {
		return errors.New("tar.gz 解压数据（含文件头及填充）超过限制")
	}
	return nil
}

type extraction struct {
	root  *os.Root
	left  uint64
	space diskBudget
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
	if err := d.space.reserve(size); err != nil {
		return err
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
