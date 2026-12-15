package planning_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

var (
	maintenanceTracks = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}
	specTracks        = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder},
		Plan: &policy.Track{Class: "planner", Plan: &policy.PlanShape{MinCards: 1, MaxCards: 12, Foundation: true, Integration: true}}}
)

// Intake's track rule is the same for every process. Human wins, then agent
// or bug asks for direct, then plan for plan where the process has a plan
// track. Backlog, improvement and a missing plan track file no card. No track
// label files a direct card whose track is open where the process has a plan
// track: the track step decides it.
func TestAnIssuesLabelsPickItsTrack(t *testing.T) {
	for _, tc := range []struct {
		labels            []string
		maintenance, spec string
		open              bool // open on spec; maintenance has no plan track, so never open
	}{
		{nil, "direct", "direct", true},
		{[]string{"question", "priority/p1"}, "direct", "direct", true},
		{[]string{"bug"}, "direct", "direct", false},
		{[]string{"agent"}, "direct", "direct", false},
		{[]string{"plan"}, "", "plan", false},
		{[]string{"backlog"}, "", "", false},
		{[]string{"improvement"}, "", "", false},
		{[]string{"improvement", "bug"}, "direct", "direct", false},
		{[]string{"backlog", "agent"}, "direct", "direct", false},
		{[]string{"plan", "agent"}, "direct", "direct", false},
		{[]string{"plan", "backlog"}, "", "plan", false},
		{[]string{"human"}, "human", "human", false},
		{[]string{"human", "agent"}, "human", "human", false},
		{[]string{"human", "plan"}, "human", "human", false},
		{[]string{"state/queued"}, "direct", "direct", true},
	} {
		if got, open := factoryd.IssueTrack(tc.labels, maintenanceTracks); got != tc.maintenance || open {
			t.Errorf("maintenance %q = %q open %v, want %q, not open", tc.labels, got, open, tc.maintenance)
		}
		if got, open := factoryd.IssueTrack(tc.labels, specTracks); got != tc.spec || open != tc.open {
			t.Errorf("spec %q = %q open %v, want %q open %v", tc.labels, got, open, tc.spec, tc.open)
		}
	}
}
