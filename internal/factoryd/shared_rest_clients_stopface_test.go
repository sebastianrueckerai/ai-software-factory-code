package factoryd

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// stopFace is the face of the stop the harness's trip prefix asked: a
// session needs min(5m, 20m), 300 seconds, to start, the trip's head, and
// more, the facts the harness keeps no row of (money, an open pull request,
// a plan's).
func stopFace(t *testing.T, h *workflowHarness, prefix string, more map[string]any) string {
	t.Helper()
	i := slices.IndexFunc(h.trips, func(in TripInput) bool { return strings.HasPrefix(in.Reason, prefix) })
	if i < 0 {
		t.Fatalf("trips %+v, want one asking %q", h.trips, prefix)
	}
	in, u := h.trips[i], h.tripUsage[i]
	facts := map[string]any{"attempts": u.Attempts, "session_cap": testWorkflowConfig.MaxSessions + u.SessionsAdded(),
		"agent_time_s": u.AgentTime.Seconds(), "agent_time_cap_s": (testWorkflowConfig.WallClockCap + u.TimeAdded()).Seconds(), "session_least_s": 300}
	if in.Head != "" {
		facts["head"] = in.Head
	}
	maps.Copy(facts, more)
	maps.Copy(facts, in.Extra)
	return tripNext(Case{Kind: in.Kind, Facts: facts})
}
