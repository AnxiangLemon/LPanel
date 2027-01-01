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

func TestLegacyRestartProjects(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "app")
	path := filepath.Join(dir, "projects.toml")
	raw := "[[project]]\nid='worker'\nname='Worker'\nmode='guard'\nexe='" + exe + "'\n" +
		"[[project]]\nid='site'\nname='Site'\nmode='manual'\nexe='" + exe + "'\nport=8080\n[project.health]\ntype='http'\npath='/ready'\n" +
		"[[project]]\nid='old'\nname='Old'\nmode='manual'\nexe='" + exe + "'\n[project.update]\nenabled=false\nkeep=-1\nrequired_files=['../file']\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := LoadProjects(dir)
	if err != nil || len(list) != 3 {
		t.Fatalf("could not read previous projects: %+v %v", list, err)
	}
	for _, p := range list[:2] {
		if p.Exe != exe || p.Update.Enabled || p.Update.Keep != 3 || p.Update.StartTimeout != 60 || len(p.Update.Slots) != 0 {
			t.Fatalf("unexpected restart defaults: %+v", p)
		}
	}
	if list[0].Port != 0 || list[0].Mode != Guard || list[1].Health.Path != "/ready" || list[1].Mode != Manual {
		t.Fatal("changed existing settings")
	}
	if list[2].Validate() == nil || list[2].Update.ValidateRelease() == nil {
		t.Fatal("accepted dormant invalid options for a new deployment")
	}
	for _, invalid := range []Update{{StartTimeout: -1}, {Keep: 51}, {RequiredFiles: []string{"../file"}}} {
		p := list[0]
		p.Update = invalid
		p.Normalize()
		if p.Validate() == nil {
			t.Fatalf("accepted invalid restart settings: %+v", invalid)
		}
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != raw {
		t.Fatal("loading old projects rewrote their configuration")
	}
}
