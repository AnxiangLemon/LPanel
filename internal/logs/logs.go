// Package logs rotates the output the panel collects and reads log files for
// the browser. Nothing is cached: every view reads from disk.
package logs

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// Rotate copies path to path.1 and empties it once it exceeds max bytes. The
// program keeps its handle, so renaming is not an option. Lines written
// between copy and truncate are lost.
func Rotate(path string, max int64, keep int) error {
	st, err := os.Stat(path)
	if err != nil || st.Size() <= max {
		return nil
	}
	shift(path, keep)
	if keep > 1 {
		if err := copyFile(path, path+".1"); err != nil {
			return err
		}
	}
	return os.Truncate(path, 0)
}

// shift makes room for a new path.1; the live file counts towards keep.
func shift(path string, keep int) {
	os.Remove(path + "." + strconv.Itoa(keep-1))
	for i := keep - 2; i >= 1; i-- {
		os.Rename(path+"."+strconv.Itoa(i), path+"."+strconv.Itoa(i+1))
	}
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// Writer is a rotating file for the panel's and the gate's own messages.
type Writer struct {
	Path string
	Max  int64
	Keep int

	mu   sync.Mutex
	f    *os.File
	size int64
}

func (w *Writer) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil && w.size+int64(len(b)) > w.Max {
		w.f.Close()
		w.f = nil
		if w.Keep > 1 {
			shift(w.Path, w.Keep)
			os.Rename(w.Path, w.Path+".1")
		} else {
			os.Remove(w.Path)
		}
	}
	if w.f == nil {
		f, err := os.OpenFile(w.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			return 0, err
		}
		w.f, w.size = f, 0
		if st, err := f.Stat(); err == nil {
			w.size = st.Size()
		}
	}
	n, err := w.f.Write(b)
	w.size += int64(n)
	return n, err
}

// Source is one readable log of a project. The browser refers to it by name
// only, so it can never ask for a path outside this list.
type Source struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Time int64  `json:"time"`
	path string
}

const Console = "控制台输出"

// Sources lists the collected output and the files matching the project's
// registered patterns, newest first.
func Sources(console string, globs []string) []Source {
	out := []Source{}
	if console != "" {
		s := Source{Name: Console, path: console}
		if st, err := os.Stat(console); err == nil {
			s.Size, s.Time = st.Size(), st.ModTime().UnixMilli()
		}
		out = append(out, s)
	}
	var files []Source
	seen := map[string]bool{}
	for _, g := range globs {
		root := globRoot(g)
		names, _ := filepath.Glob(g)
		for _, p := range names {
			st, err := os.Stat(p)
			if err != nil || !st.Mode().IsRegular() || seen[p] || !inside(root, p) {
				continue
			}
			seen[p] = true
			name, err := filepath.Rel(root, p)
			if err != nil {
				name = p
			}
			files = append(files, Source{Name: filepath.ToSlash(name), Size: st.Size(), Time: st.ModTime().UnixMilli(), path: p})
		}
	}
	slices.SortStableFunc(files, func(a, b Source) int { return int(min(max(b.Time-a.Time, -1), 1)) })
	if len(files) > 200 {
		files = files[:200]
	}
	names := map[string]int{}
	for i := range files { // two patterns may yield the same relative name
		n := files[i].Name
		if names[n]++; names[n] > 1 {
			files[i].Name = files[i].path
		}
	}
	return append(out, files...)
}

// globRoot is the longest directory in front of any wildcard.
func globRoot(g string) string {
	if i := strings.IndexAny(g, "*?["); i >= 0 {
		return filepath.Dir(g[:i] + "x")
	}
	return filepath.Dir(g)
}

// inside refuses links that lead out of the registered directory.
func inside(root, p string) bool {
	r, err1 := filepath.EvalSymlinks(root)
	q, err2 := filepath.EvalSymlinks(p)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(r, q)
	return err == nil && filepath.IsLocal(rel)
}

// Find resolves a name the browser sent.
func Find(list []Source, name string) (Source, bool) {
	i := slices.IndexFunc(list, func(s Source) bool { return s.Name == name })
	if i < 0 {
		return Source{}, false
	}
	return list[i], true
}

func (s Source) Open() (*os.File, error) { return os.Open(s.path) }

// Chunk is a run of whole lines between two offsets.
type Chunk struct {
	Lines []string `json:"lines"`
	Start int64    `json:"start"`
	End   int64    `json:"end"`
	Reset bool     `json:"reset,omitempty"` // the file was emptied or replaced
}

const chunkSize = 64 << 10

// Before returns the lines that end at offset end; end < 0 means end of file.
func (s Source) Before(end int64) (Chunk, error) {
	f, err := s.Open()
	if errors.Is(err, os.ErrNotExist) {
		return Chunk{Lines: []string{}}, nil
	}
	if err != nil {
		return Chunk{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Chunk{}, err
	}
	if end < 0 || end > st.Size() {
		end = st.Size()
	}
	start := max(0, end-chunkSize)
	b := make([]byte, end-start)
	n, err := f.ReadAt(b, start)
	if err != nil && err != io.EOF {
		return Chunk{}, err
	}
	b = b[:n]
	if start > 0 { // drop the first, partial line
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b, start = b[i+1:], start+int64(i)+1
		}
	}
	return Chunk{Lines: split(b), Start: start, End: start + int64(len(b))}, nil
}

// After returns complete lines written since offset from.
func (s Source) After(from int64) (Chunk, error) {
	f, err := s.Open()
	if errors.Is(err, os.ErrNotExist) {
		return Chunk{Start: from, End: from}, nil
	}
	if err != nil {
		return Chunk{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Chunk{}, err
	}
	c := Chunk{Start: from, End: from}
	if st.Size() < from {
		c = Chunk{Reset: true}
	}
	if st.Size() == c.End {
		return c, nil
	}
	b := make([]byte, min(st.Size()-c.End, 256<<10))
	n, err := f.ReadAt(b, c.End)
	if err != nil && err != io.EOF {
		return Chunk{}, err
	}
	b = b[:n]
	i := bytes.LastIndexByte(b, '\n')
	if i < 0 {
		if len(b) < cap(b) || len(b) < 256<<10 {
			return c, nil // the line is still being written
		}
		i = len(b) - 1 // one enormous line: hand it out in pieces
	}
	c.Lines, c.End = split(b[:i+1]), c.End+int64(i)+1
	return c, nil
}

// Search returns the last limit lines that match, reading at most the newest
// 64 MB so that one huge file cannot tie up the panel.
func (s Source) Search(text, level string, limit int) ([]string, error) {
	f, err := s.Open()
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > 64<<20 {
		f.Seek(-64<<20, io.SeekEnd)
	}
	text = strings.ToLower(text)
	out := []string{}
	r := bufio.NewReaderSize(f, chunkSize)
	for {
		b, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			err = nil
		}
		if len(b) > 0 {
			line := decode(b)
			if (text == "" || strings.Contains(strings.ToLower(line), text)) && (level == "" || Level(line) == level) {
				if out = append(out, line); len(out) >= 2*limit {
					out = slices.Clone(out[len(out)-limit:])
				}
			}
		}
		if err == io.EOF {
			return out[max(0, len(out)-limit):], nil
		}
		if err != nil {
			return nil, err
		}
	}
}

var (
	levelRe = regexp.MustCompile(`(?i)\b(error|err|fatal|panic|warning|warn|info|debug|trace)\b|错误|警告`)
	ansiRe  = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
)

// Level guesses a line's level from its first level-like word. The browser
// applies the same rule to live lines.
func Level(line string) string {
	if len(line) > 200 {
		line = line[:200]
	}
	switch strings.ToLower(levelRe.FindString(line)) {
	case "error", "err", "fatal", "panic", "错误":
		return "error"
	case "warning", "warn", "警告":
		return "warn"
	case "info":
		return "info"
	case "debug", "trace":
		return "debug"
	}
	return ""
}

func split(b []byte) []string {
	b = bytes.TrimSuffix(b, []byte("\n"))
	if len(b) == 0 {
		return []string{}
	}
	parts := bytes.Split(b, []byte("\n"))
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = decode(p)
	}
	return out
}

// decode takes UTF-8 and falls back to GBK, line by line, because older
// Windows programs write the system code page.
func decode(b []byte) string {
	b = bytes.TrimRight(b, "\r\n")
	if !utf8.Valid(b) {
		if g, err := simplifiedchinese.GB18030.NewDecoder().Bytes(b); err == nil {
			b = g
		}
	}
	s := string(b)
	if strings.IndexByte(s, 0x1b) >= 0 {
		s = ansiRe.ReplaceAllString(s, "")
	}
	return strings.ToValidUTF8(s, "�")
}
