package manager

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"lpanel/internal/config"
)

func TestBackgroundLogRotation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		var output bytes.Buffer
		panel := &config.Panel{Logs: config.Logs{MaxSizeMB: 1, Keep: 2, MaxTotalMB: 1}}
		m := &Manager{Dir: dir, Panel: panel, log: log.New(&output, "", 0)}
		m.ctx, m.cancel = context.WithCancel(t.Context())
		defer m.cancel()
		file := func(name string) string { return filepath.Join(dir, "logs", name+".out.log") }
		for _, id := range []string{"a", "b", "watched"} {
			p := config.Project{ID: id, Mode: config.Guard}
			if id == "watched" {
				p.Mode = config.Watch
			}
			m.units = append(m.units, &unit{m: m, id: id, cfg: p})
			if err := os.WriteFile(file(id), make([]byte, 600<<10), 0o640); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file(id)+".1", []byte("old"), 0o640); err != nil {
				t.Fatal(err)
			}
		}
		m.logWG.Go(m.rotateLoop)
		time.Sleep(22 * time.Second)
		synctest.Wait()
		if strings.Count(output.String(), "max_total_mb") != 1 {
			t.Fatalf("expected one warning for persistent excess, got %q", output.String())
		}
		for _, id := range []string{"a", "b", "watched"} {
			if fi, err := os.Stat(file(id)); err != nil || fi.Size() != 600<<10 {
				t.Fatal("changed current log", id, err)
			}
			_, err := os.Stat(file(id) + ".1")
			if os.IsNotExist(err) != (id != "watched") {
				t.Fatal("unexpected archive status", id, err)
			}
		}
		m.Close()
		if err := os.Truncate(file("a"), 2<<20); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Second)
		if fi, err := os.Stat(file("a")); err != nil || fi.Size() != 2<<20 {
			t.Fatal("worker still active after shutdown", err)
		}
	})
}
