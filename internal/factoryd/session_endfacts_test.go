package factoryd

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// measuredWork feeds a report session's supervisor n reads, the first n-1 of 7 ms and perRead
// bytes each and the last with what is left of toolMs and toolBytes, then the model call that
// ended its last step with finish, out and reasoning tokens, and returns what the work measured.
func measuredWork(t *testing.T, n, toolMs, toolBytes, perRead int, finish string, out, reasoning float64, ran time.Duration) (sessionWork, []string) {
	t.Helper()
	s, err := NewSupervisor(SupervisorConfig{NoProgressAfter: time.Hour, WallClockCap: 10 * time.Hour, RepetitionEvents: 1000, ReadOnly: true}, time.Unix(0, 0), time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for i := 1; i <= n; i++ {
		ms, bytes := 7, perRead
		if i == n {
			ms, bytes = toolMs-7*(n-1), toolBytes-perRead*(n-1)
		}
		p := fmt.Sprintf("/workspace/repo/f%d.go", i)
		paths = append(paths, p)
		s.Event(harness.Event{Kind: harness.EventToolCall, Detail: map[string]any{"tool": "read", "status": "completed",
			"args": map[string]any{"filePath": p}, "duration_ms": float64(ms), "bytes": float64(bytes)}}, time.Unix(int64(i), 0))
	}
	s.Event(harness.Event{Kind: harness.EventModelCall, Detail: map[string]any{"reason": finish,
		"tokens": map[string]any{"output": out, "reasoning": reasoning}}}, time.Unix(100, 0))
	w := s.Work()
	w.ran = ran
	return w, paths
}

// The two criteria sessions of 2026-12-22 that filed nothing: each last model step was cut at
// 65536 output tokens, then the supervisor stopped the session, and their reads took 304 ms and
// 202 ms of 33 and 29 minutes and 55031 and 43638 bytes. The finding names the cut with its
// numbers, the stop with its kind and the way on from the cut, and lists the reads as a fact with
// no advice to read less.
func TestAPlannerSessionThatFiledNothingIsToldItsMeasuredCause(t *testing.T) {
	tools := []string{policy.ToolFileCriteria, policy.ToolManual, policy.ToolDigest}
	for _, c := range []struct {
		name                              string
		reads, toolMs, toolBytes, perRead int
		output, reasoning                 float64
		ran                               time.Duration
		trip, wantTokens, wantTool        string
	}{
		{"s-ef37a435acdc", 41, 304, 55031, 1342, 4391, 61145, 1969125 * time.Millisecond,
			"no harness events for 23m9s, a model call open for 23m9s", "65536 output tokens, 61145 of them reasoning", "55031 bytes in 304ms"},
		{"s-05b0725bcf05", 27, 202, 43638, 1600, 4008, 61528, 1748378 * time.Millisecond,
			"no harness events for 23m13s, a model call open for 23m13s", "65536 output tokens, 61528 of them reasoning", "43638 bytes in 202ms"},
	} {
		t.Run(c.name, func(t *testing.T) {
			work, paths := measuredWork(t, c.reads, c.toolMs, c.toolBytes, c.perRead, "length", c.output, c.reasoning, c.ran)
			out := sessionOutcome{trip: &sessionfacts.Trip{Kind: sessionfacts.TripNoProgress, Detail: c.trip},
				result: &harness.Result{Summary: "opencode serve: context canceled"}, work: work}
			got := noPlanFindings(stepPlanCriteria, policy.StepChange{}, "", out.endWhy(4*time.Hour), work, tools)
			want := []string{
				"plan: the session ended without filing through the file_criteria tool",
				"plan: the session ended without a last message: its last model step to end was cut at its output limit (finish reason length) after " +
					c.wantTokens + "; then the supervisor stopped the session on no_progress: " + c.trip,
				"plan: a model step cut at its output limit loses the answer it was writing: file earlier and smaller",
				fmt.Sprintf("the planner session read %d files before it ended, %s of tool calls: %s. Their text ended with it", c.reads, c.wantTool, strings.Join(paths, ", ")),
			}
			if !slices.Equal(got, want) {
				t.Fatalf("findings =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// A step with a put tool stores one item per call; reads that took half the session's time are
// what the work measured, and the finding says how to read less; a session whose time ran out
// says so after the cut; a session that went idle keeps the worker's words, which name the cut.
func TestTheWayOnFollowsTheMeasuredCause(t *testing.T) {
	work, _ := measuredWork(t, 2, 600, 100, 50, "length", 2000, 62000, time.Second)
	got := noPlanFindings(stepPlanCards, policy.StepChange{}, "", "x", work, []string{policy.ToolPutCard, policy.ToolFileCards})
	if want := "plan: a model step cut at its output limit loses the answer it was writing: store one item per call with put_card"; got[2] != want {
		t.Fatalf("cut finding = %q, want %q", got[2], want)
	}
	replan := noPlanFindings(StepPlanReplan, policy.StepChange{}, "", "x", work, []string{policy.ToolPutSpec, policy.ToolPutCriterion, policy.ToolPutCard, policy.ToolPlanDrop, policy.ToolFileReplan})
	if want := "plan: a model step cut at its output limit loses the answer it was writing: store one item per call with put_spec, put_criterion and put_card"; replan[2] != want {
		t.Fatalf("replan's cut finding = %q, want %q", replan[2], want)
	}
	if want := "the planner session read 2 files before it ended, 100 bytes in 600ms of tool calls: /workspace/repo/f1.go, /workspace/repo/f2.go. Their text ended with it: outline the code files and read only the ranges the plan needs."; got[3] != want {
		t.Fatalf("reads finding = %q, want %q", got[3], want)
	}
	wall := sessionOutcome{trip: &sessionfacts.Trip{Kind: sessionfacts.TripWallClock}, work: work}
	if got, want := wall.endWhy(4*time.Hour), "its last model step to end was cut at its output limit (finish reason length) after 64000 output tokens, 62000 of them reasoning; then the session's 4h of agent time ran out before it reported: report early, and a large report in parts"; got != want {
		t.Fatalf("why = %q, want %q", got, want)
	}
	idle := sessionOutcome{result: &harness.Result{Summary: "the agent's last model step finished on \"length\""}, work: work}
	if got := idle.endWhy(4 * time.Hour); got != idle.result.Summary {
		t.Fatalf("why = %q, want the worker's words", got)
	}
}

// A stored filing's line names the tool, the revision a hand-in stored and the part's own summary.
func TestAStoredFilingsLineNamesWhatWasStored(t *testing.T) {
	for _, c := range []struct {
		tool     string
		revision int
		raw      string
		want     string
	}{
		{policy.ToolFileSpec, 0, `{"spec":{"outcome":"o"},"summary":" Board text first, then the API. "}`, "file_spec stored: Board text first, then the API."},
		{policy.ToolFileCards, 3, `{"outline":[]}`, "file_cards stored the plan as revision 3"},
		{policy.ToolFileScreening, 0, `{"verdict":"clear","reasons":[]}`, "file_screening stored"},
		{policy.ToolFileSpec, 0, `{"summary":"` + strings.Repeat("x", 3000) + `"}`, "file_spec stored: " + strings.Repeat("x", 2000-len("file_spec stored: ")) + "…"},
	} {
		if got := filedSummary(c.tool, c.revision, []byte(c.raw)); got != c.want {
			t.Errorf("%s = %.80q, want %.80q", c.tool, got, c.want)
		}
	}
}
