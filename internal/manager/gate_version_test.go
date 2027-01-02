package manager

import (
	"strconv"
	"testing"

	"lpanel/internal/gate"
)

func TestGateVersionInSnapshot(t *testing.T) {
	m := &Manager{Version: "dev-20270102-0717"}
	if m.Snapshot().Gate != nil {
		t.Fatal("unexpected gate before startup")
	}
	current := strconv.Itoa(gate.Version)
	newer := strconv.Itoa(gate.Version + 1)
	// A future v3 is newer than every legacy dev build, even when we
	// can't tell whether the one running is v1 or v2.
	legacyUpdate := ""
	if gate.Version > 2 {
		legacyUpdate = current
	}
	for _, tc := range []struct{ reported, display, update string }{
		{"dev-20261221-1304-linux", "dev-20261221-1304-linux", legacyUpdate},
		{"dev-20261218-2000", "dev-20261218-2000", legacyUpdate},
		{"dev", "dev", legacyUpdate},
		{"0.0.2", "2", legacyUpdate},
		{"0.0.3", "2", legacyUpdate},
		{"0.0.4", "2", legacyUpdate},
		{"0.0.1", "1", current},
		{"gate-1", "1", current},
		{"gate-" + current, current, ""},
		{"gate-" + newer, newer, ""},
		{"custom", "custom", ""},
		{"gate-0", "gate-0", ""},
		{"gate-invalid", "gate-invalid", ""},
		{"", "", ""},
	} {
		m.setGate(&gate.Status{Version: tc.reported, PID: 42})
		v := m.Snapshot().Gate
		if v.Version != tc.display || v.UpdateVersion != tc.update {
			t.Errorf("%q: got version %q, update %q; want %q, %q", tc.reported, v.Version, v.UpdateVersion, tc.display, tc.update)
		}
		if m.gateInfo.Version != tc.reported {
			t.Fatalf("snapshot changed the gate's reported version %q", tc.reported)
		}
	}
	st := &gate.Status{Version: "dev-20261221-1304-linux", Routes: []gate.RouteStatus{
		{Route: gate.Route{ID: "demo", Trust: []string{"127.0.0.1"}}, Upgraded: 1},
	}}
	m.setGate(st)
	for _, panel := range []string{"dev-20270102-0717", "0.0.1", "99.0.0"} {
		m.Version = panel
		v := m.Snapshot().Gate
		if v.Version != "2" || v.UpdateVersion != legacyUpdate || len(v.Routes) != 1 || v.Routes[0].Upgraded != 1 {
			t.Errorf("panel %s: unexpected gate snapshot %+v", panel, v)
		}
	}
}
