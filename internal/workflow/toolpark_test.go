package workflow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A session whose tool's image is missing parks the card: the wake carries
// the image in its findings, a refusal at the wake runs the next session,
// and a park past its 24 hours asks a human.
func TestAMissingToolParksTheCardAndItsWakeCarriesTheImage(t *testing.T) {
	h := newRig(t, func(h *rig) {
		// the wake matches the park by its image target and its creation
		h.parkResults = []factoryd.ToolPark{{Park: factoryd.ImagePark{Task: "t1", Tool: "ffmpeg", Need: "cut the film",
			Target: "factory/ffmpeg", CreatedAt: time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)}}}
		h.sessionResults = []factoryd.SessionResult{
			{Outcome: factoryd.OutcomeMissingTool, SessionID: "s1", Tool: "ffmpeg", Need: "cut the film"},
			pushed("s2", "c1"),
		}
	})
	h.signalAfter(30*time.Minute, factoryd.SignalImageReady, factoryd.TaskSignal{Image: "factory/ffmpeg", At: time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)})
	h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	if len(h.parked) != 1 || !strings.Contains(h.parked[0], "ffmpeg") {
		t.Fatalf("parks = %v, want the card parked on its tool's image", h.parked)
	}
	if len(h.arrived) != 1 {
		t.Fatalf("image wakes = %v, want the parked card woken once", h.arrived)
	}
	if len(h.sessions) < 2 || !slices.ContainsFunc(h.sessions[1].Findings, func(f string) bool {
		return strings.Contains(f, "factory/ffmpeg")
	}) {
		t.Fatalf("findings = %v, want the image's notes in the next session's findings", h.sessions[1].Findings)
	}
}
