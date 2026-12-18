package logs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(s)
	f.Close()
}

func TestFollow(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.log")
	s := Source{path: p}
	if c, err := s.Before(-1); err != nil || len(c.Lines) != 0 {
		t.Fatal("a missing file should read as empty", c, err)
	}
	write(t, p, "one\ntwo\npart")
	c, _ := s.Before(-1)
	if strings.Join(c.Lines, ",") != "one,two,part" {
		t.Fatal(c)
	}
	c, _ = s.After(8)
	if len(c.Lines) != 0 || c.End != 8 {
		t.Fatal("an unfinished line must wait", c)
	}
	write(t, p, "ial\nnext\n")
	c, _ = s.After(8)
	if strings.Join(c.Lines, ",") != "partial,next" {
		t.Fatal(c)
	}
	os.Truncate(p, 0)
	write(t, p, "new\n")
	c, _ = s.After(c.End)
	if !c.Reset || len(c.Lines) != 1 || c.Lines[0] != "new" {
		t.Fatal("truncation not noticed", c)
	}
}

func TestBeforePages(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.log")
	line := strings.Repeat("y", 99) + "\n"
	write(t, p, strings.Repeat(line, 2000))
	s, end, n := Source{path: p}, int64(-1), 0
	for end != 0 {
		c, err := s.Before(end)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range c.Lines {
			if len(l) != 99 {
				t.Fatalf("broken line of %d", len(l))
			}
		}
		n, end = n+len(c.Lines), c.Start
	}
	if n != 2000 {
		t.Fatalf("got %d lines", n)
	}
}

func TestDecodeAndSearch(t *testing.T) {
	gbk, _ := simplifiedchinese.GBK.NewEncoder().String("连接失败 error")
	p := filepath.Join(t.TempDir(), "a.log")
	write(t, p, "\x1b[31mERROR\x1b[0m 红色\r\n"+gbk+"\nINFO 一切正常\n")
	s := Source{path: p}
	c, _ := s.Before(-1)
	if c.Lines[0] != "ERROR 红色" || c.Lines[1] != "连接失败 error" {
		t.Fatalf("%q", c.Lines)
	}
	if got, _ := s.Search("失败", "error", 10); len(got) != 1 {
		t.Fatal(got)
	}
	if got, _ := s.Search("", "info", 10); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestRotate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.log")
	for i := range 5 {
		write(t, p, strings.Repeat(string(rune('a'+i)), 20))
		if err := Rotate(p, 10, 3); err != nil {
			t.Fatal(err)
		}
	}
	names, _ := filepath.Glob(p + "*")
	one, _ := os.ReadFile(p + ".1")
	if len(names) != 3 || !strings.HasPrefix(string(one), "eeee") {
		t.Fatal(names, string(one))
	}
}

func TestSourcesStayInside(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "secret.txt"), "x")
	write(t, filepath.Join(dir, "logs", "8083", "a.log"), "x")
	write(t, filepath.Join(dir, "logs", "8084", "a.log"), "x")
	os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(dir, "logs", "8084", "link.log")) // may need rights on Windows
	list := Sources("", []string{filepath.Join(dir, "logs", "*", "*.log")})
	if len(list) != 2 {
		t.Fatalf("%+v", list)
	}
	if _, ok := Find(list, "8083/a.log"); !ok {
		t.Fatalf("%+v", list)
	}
	if _, ok := Find(list, "../secret.txt"); ok {
		t.Fatal("escaped the registered directory")
	}
}

func TestWriter(t *testing.T) {
	for keep := 1; keep <= 3; keep++ {
		p := filepath.Join(t.TempDir(), "p.log")
		w := &Writer{Path: p, Max: 50, Keep: keep}
		for range 10 {
			w.Write([]byte(strings.Repeat("z", 19) + "\n"))
		}
		names, _ := filepath.Glob(p + "*")
		w.f.Close()
		if len(names) != keep {
			t.Fatal(keep, names)
		}
	}
}
