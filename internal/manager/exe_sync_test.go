package manager

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lpanel/internal/config"
)

func TestExeSyncSwitchAndRollback(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	p.Update.SyncExe = true
	_, err := b.m.Put(p, me)
	b.must(err)
	cfg := filepath.Join(p.Workdir, "config.json")
	b.must(os.WriteFile(cfg, []byte("local"), 0o600))
	b.must(b.m.Start(p.ID, me))
	first := b.until("first import", routed)
	if first.ExeSync == nil || first.ExeSync.Status != "pending" {
		t.Fatalf("first import should not sync: %+v", first.ExeSync)
	}
	original, err := os.ReadFile(p.Exe)
	b.must(err)
	b.must(os.Remove(p.Exe))
	b.must(b.m.Restart(p.ID, me))
	b.until("restart", func(v View) bool { return routed(v) && v.PID != first.PID })

	// An archive may supply a differently named program and its own config.
	build := "build" + filepath.Ext(p.Exe)
	path := filepath.Join(t.TempDir(), build)
	program(t, path, ver("v2", "aaaa", "ok"))
	raw, err := os.ReadFile(path)
	b.must(err)
	var zipData bytes.Buffer
	z := zip.NewWriter(&zipData)
	for name, data := range map[string][]byte{build: raw, "config.json": []byte("from package")} {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		b.must(err)
		_, err = w.Write(data)
		b.must(err)
	}
	b.must(z.Close())
	next, err := b.m.Upload(p.ID, me, &zipData, "update.zip", "v2")
	b.must(err)
	if _, err := os.Stat(p.Exe); !os.IsNotExist(err) {
		t.Fatalf("restart or upload recreated the source: %v", err)
	}
	for _, step := range []struct {
		rid  string
		want []byte
	}{{next.ID, raw}, {first.Release, original}} {
		b.must(b.m.Deploy(p.ID, me, step.rid))
		v := b.until("synced deployment", func(v View) bool {
			return routed(v) && v.Release == step.rid && v.Update != nil && v.Update.Status == "done" &&
				v.ExeSync != nil && v.ExeSync.Status == "synced"
		})
		standalone, err := os.ReadFile(p.Exe)
		b.must(err)
		if v.Exe == p.Exe || !bytes.Equal(standalone, step.want) {
			t.Fatalf("standalone executable differs from running release %s", step.rid)
		}
		if got, err := os.ReadFile(cfg); err != nil || string(got) != "local" {
			t.Fatalf("shared configuration changed: %s, %v", got, err)
		}
	}
}

func TestExeSyncRequiresConfirmation(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	p.Health = config.Health{Type: "http"}
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	first := b.until("traffic", routed)
	b.must(os.Remove(p.Exe))
	p.Update.SyncExe = true
	_, err = b.m.Put(p, me)
	b.must(err)
	if b.view().Pending {
		t.Fatal("enabling sync requires a restart")
	}
	for _, mode := range []string{"crash", "badconfirm"} {
		b.must(b.m.Deploy(p.ID, me, b.upload(ver("bad", "aaaa", mode), mode)))
		if mode == "badconfirm" {
			// The candidate is now receiving traffic, but not yet confirmed.
			b.until("confirmation", func(v View) bool { return v.Update.Step == stepConfirm })
			client := http.Client{Timeout: 10 * time.Second}
			r, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/download", p.Port))
			b.must(err)
			r.Body.Close() // signal the fixture to end the download
			if r.Header.Get("X-Version") != "bad" {
				t.Fatal("candidate never received traffic")
			}
		}
		v := b.until("failed switch", func(v View) bool { return routed(v) && v.Update.Status == "failed" })
		if v.Release != first.Release || v.ExeSync == nil || v.ExeSync.Status != "pending" {
			t.Fatalf("failed %s changed release or sync state: %+v", mode, v.ExeSync)
		}
		if _, err := os.Stat(p.Exe); !os.IsNotExist(err) {
			t.Fatalf("enabling sync or a failed %s deployment wrote the source: %v", mode, err)
		}
	}
}

func TestExeSyncStoppedDeploymentAndRetry(t *testing.T) {
	b := newBench(t)
	b.add(true, ver("v1", "aaaa", "ok"))
	p := b.p
	p.Update.SyncExe = true
	_, err := b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Start(p.ID, me))
	first := b.until("traffic", routed)
	b.must(b.m.Stop(p.ID, me))
	b.until("stop", func(v View) bool { return v.Phase == Stopped && v.Task == nil })

	// An unavailable destination must not roll back a successful deployment.
	b.must(os.Remove(p.Exe))
	b.must(os.Mkdir(p.Exe, 0o755))
	next := b.upload(ver("v2", "aaaa", "ok"), "v2")
	b.must(b.m.Deploy(p.ID, me, next))
	v := b.until("copy failure", func(v View) bool {
		return routed(v) && v.ExeSync != nil && v.ExeSync.Status == "failed"
	})
	if got, _, err := b.get("/"); err != nil || got != "v2" || v.Release != next {
		t.Fatalf("copy failure disturbed traffic: %s, %v", got, err)
	}
	b.must(os.Remove(p.Exe))
	if err := b.m.RetryExeSync(p.ID, me, first.Release); err == nil {
		t.Fatal("accepted retry for an inactive version")
	}
	b.must(b.m.RetryExeSync(p.ID, me, next))
	b.until("retry", func(v View) bool { return v.ExeSync != nil && v.ExeSync.Status == "synced" })
	if !same(v.Exe, p.Exe) {
		t.Fatal("retry did not restore the serving version")
	}
	p.Update.SyncExe = false
	_, err = b.m.Put(p, me)
	b.must(err)
	b.must(b.m.Deploy(p.ID, me, first.Release))
	rolled := b.until("rollback without sync", func(v View) bool {
		return routed(v) && v.Release == first.Release && v.Update.Status == "done"
	})
	if rolled.ExeSync != nil || !same(v.Exe, p.Exe) {
		t.Fatal("disabled sync changed the standalone copy")
	}
}
