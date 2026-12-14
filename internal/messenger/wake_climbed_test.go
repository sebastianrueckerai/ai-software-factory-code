package messenger_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A case handed to rung 2 wakes one turn on the venue member's inbox, its
// birth kind case_climbed and the case named, and the cursor moves past the
// event.
func TestAClimbedCaseWakesOneTurnOnTheInbox(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	id := wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	conv, err := r.s.EnsureInbox(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != factoryd.EventCaseClimbed ||
		!strings.Contains(c.text, "Raise the month cap?") || len(c.cases) != 1 {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d about the one case", c, conv)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < id {
		t.Fatalf("the cursor %d stayed behind the event %d", got, id)
	}
}

// Autonomy never gates a climbed case: manual, assisted and autonomous
// projects are all woken.
func TestAClimbedCaseWakesAtEveryLevel(t *testing.T) {
	r := wakeNewRig(t, "wake", map[string]policy.ProjectConfig{
		"auto":     {Repository: "sf/auto", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
		"assisted": {Repository: "sf/assisted", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}, Escalation: &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}},
		"manual":   {Repository: "sf/manual", Autonomy: policy.AutonomyManual, Notify: []string{"sebastian"}},
	})
	for _, repo := range []string{"sf/auto", "sf/assisted", "sf/manual"} {
		wakeClimb(t, r.s, repo, "t-"+repo, "Merge the branch?")
	}
	r.drain(t)
	var projects []string
	for _, c := range r.starter.recorded() {
		if c.birth != factoryd.EventCaseClimbed {
			t.Fatalf("a wake = %+v, want case_climbed", c)
		}
		projects = append(projects, c.project)
	}
	if slices.Sort(projects); !slices.Equal(projects, []string{"assisted", "auto", "manual"}) {
		t.Fatalf("woken projects %v, want all three", projects)
	}
}

// Cases of one batch wake one turn that names them all, and every case
// carries its mark.
func TestClimbedCasesOfOneBatchWakeOneTurn(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	wakeClimb(t, r.s, "sf/wake", "t-2", "Fund the build?")
	wakeClimb(t, r.s, "sf/wake", "t-3", "Merge the branch?")
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 || len(calls[0].cases) != 3 {
		t.Fatalf("wakes %+v, want 1 naming three cases", calls)
	}
	for _, want := range []string{"Raise the month cap?", "Fund the build?", "Merge the branch?", "t-1", "t-2", "t-3"} {
		if !strings.Contains(calls[0].text, want) {
			t.Fatalf("the wake text %q misses %q", calls[0].text, want)
		}
	}
	if keys := wakeKeys(t, r.s, "sf/wake"); wakeCaseMarks(keys) != 3 {
		t.Fatalf("the marks are %v, want one for each of the three cases", keys)
	}
}

// A reprocessed batch wakes once: the row read again, with the cursor set
// back, finds its mark standing. The same case handed to rung 2 again by a
// row of its own wakes a second time.
func TestTheSameRowWakesOnceAndAClimbAgainWakes(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	first := wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	wakeSetCursor(t, r.s, "sf/wake", first-1)
	r.advance(11 * time.Second)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	again := wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	wakeSetCursor(t, r.s, "sf/wake", first-1)
	r.advance(11 * time.Second)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 2 || len(calls[1].cases) != 1 {
		t.Fatalf("%d wakes, want a second one on the case: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < again {
		t.Fatalf("the cursor %d stayed behind the second climb %d", got, again)
	}
}

// No approval row wakes: a merge's, a plan's, a criteria gap's and a criteria
// rerun's rows start no turn and leave no mark. A climbed case after them
// wakes alone, and its pass moves the cursor past them all.
func TestApprovalRowsWakeNobody(t *testing.T) {
	r := wakeNewRig(t, "wake", map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, MergeRule: policy.MergeAuto,
			Notify: []string{"sebastian"}, Approvers: []string{"sebastian"}},
	})
	approval := func(task string, issue int64, detail map[string]any) {
		t.Helper()
		if _, err := r.s.Record(t.Context(), kernel.Event{Repository: "sf/wake", TaskID: task, IssueNumber: issue,
			Kind: factoryd.EventApprovalRequested, Via: factoryd.ViaFactoryd, Detail: detail}); err != nil {
			t.Fatalf("record the approval: %v", err)
		}
	}
	approval("t-merge", 40, map[string]any{"approval": int64(3), "kind": factoryd.ApprovalMerge, "pr": int64(12), "class": "medium", "factory": false, "red_checks": false})
	for i, kind := range []string{factoryd.ApprovalPlan, factoryd.ApprovalCriteria, factoryd.ApprovalCriteriaRerun} {
		approval("t-plan", 50, map[string]any{"approval": int64(i + 4), "kind": kind})
	}
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes, want 0: %+v", len(calls), calls)
	}
	if keys := wakeKeys(t, r.s, "sf/wake"); len(keys) != 0 {
		t.Fatalf("the marks are %v, want none", keys)
	}
	last := wakeClimb(t, r.s, "sf/wake", "t-1", "Use a replica?")
	r.drain(t)
	want := "Wake: 1 case waits for the factory agent: t-1.\nt-1: Use a replica?"
	if calls := r.starter.recorded(); len(calls) != 1 || calls[0].text != want {
		t.Fatalf("the wakes are %+v, want one with text %q", calls, want)
	}
	if got := wakeCursorOf(t, r.s, "sf/wake"); got < last {
		t.Fatalf("the cursor %d stayed behind the climb %d", got, last)
	}
}
