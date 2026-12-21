package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLogBudget(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  int
	}{
		{"", 0},
		{"[logs]\nmax_size_mb = 100\nkeep = 3\n", 0},
		{"[logs]\nmax_total_mb = 512\n", 512},
		{"[logs]\nmax_total_mb = -1\n", -1},
		{"[logs]\nmax_total_mb = 8796093022208\n", -1}, // 2^63 bytes
	} {
		dir := t.TempDir()
		if tc.input != "" {
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.input), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		p, err := Load(dir)
		if tc.want < 0 {
			if err == nil || !strings.Contains(err.Error(), "max_total_mb") {
				t.Fatalf("accepted invalid budget %q: %v", tc.input, err)
			}
		} else if err != nil || p.Logs.MaxTotalMB != tc.want {
			t.Fatalf("%q: got %+v, %v", tc.input, p, err)
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	load := func(body string) (*Panel, error) {
		dir := t.TempDir()
		if body != "" {
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return Load(dir)
	}
	loopback := []string{"127.0.0.1", "::1"}
	for name, body := range map[string]string{"new file": "", "older file without [gate]": "[web]\nlisten = \"127.0.0.1:17880\"\n"} {
		p, err := load(body)
		if err != nil || !slices.Equal(p.Gate.TrustedProxies, loopback) {
			t.Fatalf("%s: %v %v", name, p, err)
		}
	}
	p, err := load("[gate]\ntrusted_proxies = []\n")
	if err != nil || len(p.Gate.TrustedProxies) != 0 {
		t.Fatalf("empty list must trust nobody: %v %v", p.Gate.TrustedProxies, err)
	}
	p, err = load("[gate]\ntrusted_proxies = [\"10.0.0.5\"]\n")
	if err != nil || !slices.Equal(p.Gate.TrustedProxies, []string{"10.0.0.5"}) {
		t.Fatalf("a list replaces the default: %v %v", p.Gate.TrustedProxies, err)
	}
	if _, err := load("[gate]\ntrusted_proxies = [\"nginx\"]\n"); err == nil || !strings.Contains(err.Error(), "trusted_proxies") {
		t.Fatal("invalid entry:", err)
	}
}
