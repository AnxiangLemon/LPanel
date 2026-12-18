package config

import (
	"path/filepath"
	"strings"
	"testing"
)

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
