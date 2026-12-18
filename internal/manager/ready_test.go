package manager

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lpanel/internal/config"
	"lpanel/internal/process"
)

func TestReadyWithinStartTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		seconds int
		slow    bool
	}{
		{"fast", 1, false},
		{"late third reply", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 3 && tc.slow {
					select {
					case <-r.Context().Done():
						return
					case <-time.After(3 * time.Second):
					}
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer s.Close()
			cfg := config.Project{
				Health: config.Health{Type: "http", Path: "/", Status: 200, Timeout: 10},
				Update: config.Update{StartTimeout: tc.seconds},
			}
			p := &process.Proc{Identity: process.Identity{PID: os.Getpid()}}
			inst := &instance{Port: s.Listener.Addr().(*net.TCPAddr).Port}
			_, err := new(unit).ready(context.Background(), &cfg, p, inst)
			if calls.Load() != 3 {
				t.Fatalf("got %d checks, expected 3: %v", calls.Load(), err)
			}
			if !tc.slow && err != nil {
				t.Fatal(err)
			}
			if tc.slow && (err == nil || !strings.Contains(err.Error(), "没有就绪")) {
				t.Fatalf("a late successful reply must not trigger a switch: %v", err)
			}
		})
	}
}
