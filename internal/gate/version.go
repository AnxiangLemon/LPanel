package gate

import (
	"slices"
	"strconv"
	"strings"
)

// Version is the gate bundled with this panel. Increment it only for changes
// that require replacing a running gate, independently of panel releases.
const Version = 2

// Revision returns the highest possible gate revision and whether it is exact.
// Zero means the build is unknown and must not trigger a restart prompt.
func (s Status) Revision() (revision int, exact bool) {
	if number, ok := strings.CutPrefix(s.Version, "gate-"); ok {
		n, err := strconv.ParseUint(number, 10, 31)
		if err != nil || n == 0 {
			return 0, false
		}
		return int(n), true
	}

	// Legacy gates reported the panel build. Both v1 and v2 used dev labels.
	// Only v2 returned trusted proxies, but an empty list is omitted on both.
	switch strings.TrimPrefix(s.Version, "v") {
	case "0.0.1":
		return 1, true
	case "0.0.2", "0.0.3", "0.0.4":
		return 2, true
	}
	if s.Version == "dev" || strings.HasPrefix(s.Version, "dev-") {
		return 2, slices.ContainsFunc(s.Routes, func(r RouteStatus) bool { return len(r.Trust) > 0 })
	}
	return 0, false
}
