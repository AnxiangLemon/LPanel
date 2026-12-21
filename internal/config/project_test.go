package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestLaunchSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := Project{ID: "site", Name: "Site", Mode: Guard, Exe: filepath.Join(dir, "site"), Port: 8000,
		Args: []string{"--port={{port}}"}, Update: Update{Enabled: true, Slots: []int{8001, 8002}}}
	p.Normalize()
	if err := SaveProjects(dir, []Project{p}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "projects.toml"))
	if err != nil {
		t.Fatal(err)
	}
	api, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{string(raw), string(api)} {
		if strings.Contains(s, `"linux"`) || strings.Contains(s, "[project.linux]") || strings.Contains(s, "required_files") {
			t.Fatalf("unexpected new settings for legacy project: %s", s)
		}
	}
	p.Linux = Linux{Group: "app"}
	if err := p.Validate(); err == nil {
		t.Fatal("accepted group without user")
	}
	p.Linux.User = " app "
	if runtime.GOOS != "linux" {
		if err := p.Validate(); err == nil {
			t.Fatal("silently ignored Linux credentials")
		}
		p.Linux = Linux{}
	}
	p.Update.RequiredFiles = []string{"  ", ` static\app.js `, "settings.json"}
	p.Normalize()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := SaveProjects(dir, []Project{p}); err != nil {
		t.Fatal(err)
	}
	list, err := LoadProjects(dir)
	if err != nil || len(list) != 1 || list[0].Linux != p.Linux ||
		!slices.Equal(list[0].Update.RequiredFiles, []string{"static/app.js", "settings.json"}) {
		t.Fatalf("settings lost: %+v %v", list, err)
	}
	for _, path := range []string{".", "..", "sub/../a", `sub\..\a`, "/a", `C:\a`, "{{port}}", "file\x00"} {
		p.Update.RequiredFiles = []string{path}
		p.Normalize()
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "必需文件") {
			t.Errorf("accepted %q: %v", path, err)
		}
	}
	p.Update.RequiredFiles = slices.Repeat([]string{"file"}, 65)
	if err := p.Validate(); err == nil {
		t.Fatal("accepted too many required files")
	}
	p.Mode = Watch
	p.Normalize()
	if p.Linux != (Linux{}) || len(p.Update.RequiredFiles) != 0 {
		t.Fatal("watched program retained launch settings")
	}
}

func TestUpdateTimeouts(t *testing.T) {
	dir, _ := filepath.Abs(t.TempDir())
	for _, c := range []struct {
		start, drain int
		bad          string
	}{
		{0, 0, ""}, // defaults
		{-5, 30, "启动超时"},
		{60, -1, "排空超时"},
		{99999, 30, "启动超时"},
		{60, 99999, "排空超时"},
	} {
		p := Project{ID: "demo", Name: "demo", Mode: Guard, Exe: filepath.Join(dir, "demo.exe"), Workdir: dir, Port: 8080,
			Args:   []string{"-port", "{{port}}"},
			Update: Update{Enabled: true, Slots: []int{8081, 8082}, StartTimeout: c.start, DrainTimeout: c.drain}}
		p.Normalize()
		err := p.Validate()
		if c.bad == "" && err != nil || c.bad != "" && (err == nil || !strings.Contains(err.Error(), c.bad)) {
			t.Errorf("%d/%d: %v", c.start, c.drain, err)
		}
	}
}
