package factoryd

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A move reads as its group and versions; a line of no group, whose key is
// its pin, reads without the version twice.
func TestAMoveReadsAsItsGroupAndVersions(t *testing.T) {
	for m, want := range map[bump.Move]string{
		{Group: "go", From: "1.26.10", To: "1.26.11"}:                                                        "go 1.26.10 → 1.26.11",
		{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.3"}:                                           "node v24.22.2 → v24.22.3",
		{Group: "docker.io/library/node:22-bookworm-slim", From: "22-bookworm-slim", To: "22-bookworm-slim"}: "docker.io/library/node 22-bookworm-slim: a new digest",
	} {
		if got := moveText(m); got != want {
			t.Errorf("moveText(%v) = %q, want %q", m, got, want)
		}
	}
}

// An earlier drop counts as tried again only for the same group at the
// same version.
func TestRetriedAreTheDropsOfTheSameVersion(t *testing.T) {
	drops := []BumpDrop{
		{Move: bump.Move{Group: "go", From: "1.26.10", To: "1.26.11"}},
		{Move: bump.Move{Group: "go", From: "1.26.9", To: "1.26.10"}},
		{Move: bump.Move{Group: "node", From: "v24.22.2", To: "v24.22.3"}},
	}
	moves := []bump.Move{{Group: "go", From: "1.26.10", To: "1.26.11"}, {Group: "node", From: "v24.22.2", To: "v24.22.4"}}
	if got := retried(moves, drops); !reflect.DeepEqual(got, drops[:1]) {
		t.Errorf("retried %v, want go at 1.26.11 alone", got)
	}
}

// The moves of the report tests.
var (
	kitMove    = bump.Move{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}
	goMove     = bump.Move{Group: "go", From: "1.26.10", To: "1.26.11"}
	nodeMove   = bump.Move{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.3"}
	pgMove     = bump.Move{Group: "postgresql", From: "18.1", To: "18.2"}
	pyMove     = bump.Move{Group: "python", From: "3.14.0", To: "3.14.1"}
	rustMove   = bump.Move{Group: "rust", From: "1.92.0", To: "1.93.0"}
	lintMove   = bump.Move{Group: "golangci-lint", From: "v2.6.0", To: "v2.7.0"}
	testRed    = []FailedCheck{{Name: "pr / test (pull_request)", Tail: "--- FAIL: TestX"}}
	combinedOf = BumpFiled{TaskID: "t-c", Issue: 71, PR: 2400, Moves: []bump.Move{kitMove, goMove, nodeMove, pgMove, pyMove, rustMove, lintMove},
		Waiting: []string{"group redis: 8.4.1 is missing from docker.io/library/redis"}}
)

// The report of a run whose combined pull request stayed red names each
// group by how its own card ended, with its pull request: merged, dropped
// with the check that failed, main red, no decision within the run's day,
// a card that ended another way, a group the current main no longer moves,
// a group not tried with why, and the groups that wait for a line, then
// the spend against the budget. Its note says the same on one line.
func TestTheBumpReportNamesEveryEnd(t *testing.T) {
	rep := BumpReport{Run: 12, Card: combinedOf, End: BumpCard{Status: "closed", Red: true, Checks: testRed}, SpentEUR: 1.25, BudgetEUR: 5,
		Tried: []BumpTried{
			{Move: kitMove, Issue: 72, PR: 2401, End: trialMerged, Card: BumpCard{Status: "done"}},
			{Move: goMove, Issue: 73, PR: 2402, End: trialDropped, Card: BumpCard{Status: "closed", Red: true, Checks: testRed}},
			{Move: nodeMove, Issue: 74, PR: 2403, End: trialNoDecision, Card: BumpCard{Status: "closed", Closed: true}},
			{Move: pgMove, Issue: 75, PR: 2404, End: trialEnded, Card: BumpCard{Status: "closed"}},
			{Move: pyMove, End: trialNothing, Why: "on main m2 no pin moved"},
			{Move: lintMove, Issue: 76, PR: 2405, End: trialMainRed, Card: BumpCard{Status: "closed", Red: true, Checks: []FailedCheck{{Name: "lint", OnMain: true}}}},
			{Move: rustMove, End: trialUntried, Why: "main is red, so the run tried no further group"},
		}}
	want := `Nothing for you. Update the fixed versions, run 12.

The checks "pr / test (pull_request)" of pull request #2400, which moved every group, failed after one re-run. The factory closed it and tried each group alone on the current main, each on its own card, one after the other.

Merged, each alone:
- buildkit v0.34.2 → v0.35.1, pull request #2401

Dropped, so main keeps the old version:
- go 1.26.10 → 1.26.11, pull request #2402: the checks "pr / test (pull_request)" failed after one re-run

Main turned red, so the run stopped:
- golangci-lint v2.6.0 → v2.7.0, pull request #2405: the checks "lint" fail on main too

No decision within the run's day, so main keeps the old version:
- node v24.22.2 → v24.22.3, pull request #2403

Ended with no merge, so main keeps the old version:
- postgresql 18.1 → 18.2, pull request #2404: card #75 ended closed

Nothing to move on the current main:
- python 3.14.0 → 3.14.1: on main m2 no pin moved

Not tried, so the next bump tries them:
- rust 1.92.0 → 1.93.0: main is red, so the run tried no further group

A group moves only to a version that each of its lines has. These groups wait for a line:
- group redis: 8.4.1 is missing from docker.io/library/redis

The run's cards spent 1.25 EUR of its budget of 5.00 EUR.`
	if got := rep.Text("Update the fixed versions"); got != want {
		t.Errorf("text\n%s\nwant\n%s", got, want)
	}
	note := "the checks of #2400 failed after one re-run, so each group was tried alone: merged: buildkit v0.34.2 → v0.35.1; dropped: go 1.26.10 → 1.26.11; " +
		"main turned red: golangci-lint v2.6.0 → v2.7.0; no decision: node v24.22.2 → v24.22.3; ended with no merge: postgresql 18.1 → 18.2; " +
		"nothing to move: python 3.14.0 → 3.14.1; not tried: rust 1.92.0 → 1.93.0"
	if got := rep.note(); got != note {
		t.Errorf("note\n%s\nwant\n%s", got, note)
	}
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	if got := rep.drops(at); !reflect.DeepEqual(got, []BumpDrop{{Move: goMove, PR: 2402, Checks: testRed, At: at}}) {
		t.Errorf("drops %+v: want go alone, which failed a check; a group with no decision is no drop", got)
	}
	if !rep.merged() {
		t.Error("a run that merged a trial merged")
	}
}

// The report of a run whose combined pull request ended without a red
// check of its own says how, and tries no group alone.
func TestTheBumpReportOfACombinedCardThatEnded(t *testing.T) {
	for name, c := range map[string]struct {
		end        BumpCard
		head, note string
		merged     bool
	}{
		"merged": {BumpCard{Status: "done"}, "Pull request #2400 moved every group, and it merged.\n\nMoved:\n- buildkit v0.34.2 → v0.35.1\n- go 1.26.10 → 1.26.11",
			"pull request #2400 merged: buildkit v0.34.2 → v0.35.1, go 1.26.10 → 1.26.11", true},
		"main red": {BumpCard{Status: "closed", Red: true, Checks: []FailedCheck{{Name: "lint", OnMain: true}}},
			`The checks "lint" of pull request #2400, which moved every group, failed after one re-run, and they fail on main too. Main is red, which no group caused, so the factory closed the pull request and tried no group alone. The next bump tries every group again.`,
			"the checks of #2400 failed after one re-run and fail on main too: main is red, so no group was tried alone", false},
		"no decision": {BumpCard{Status: "closed", Closed: true},
			"Pull request #2400, which moved every group, got no decision before the bump's next run. The factory closed it and tried no group alone. The next bump tries every group again.",
			"#2400 got no decision before the next run, so the factory closed it", false},
		"closed by a human": {BumpCard{Status: "closed"},
			"Card #71 of pull request #2400, which moved every group, ended closed with no merge, and no check failed. The factory tried no group alone.",
			"card #71 ended closed with no merge, so no group was tried alone", false},
	} {
		t.Run(name, func(t *testing.T) {
			rep := BumpReport{Run: 3, Card: BumpFiled{TaskID: "t-c", Issue: 71, PR: 2400, Moves: []bump.Move{kitMove, goMove}}, End: c.end}
			if want := "Nothing for you. Bump, run 3.\n\n" + c.head; rep.Text("Bump") != want {
				t.Errorf("text\n%s\nwant\n%s", rep.Text("Bump"), want)
			}
			if rep.note() != c.note || rep.merged() != c.merged {
				t.Errorf("note %q merged %v, want %q %v", rep.note(), rep.merged(), c.note, c.merged)
			}
		})
	}
}

// loopRig runs a bump run's loop in a test workflow over a script of its
// cards: each card's statuses in turn as BumpCard reads them, the last
// one standing, with the spend of each. A close of a card ends it closed
// at the next read. It records the trials filed, the cards closed and the
// report.
type loopRig struct {
	env      *testsuite.TestWorkflowEnvironment
	cards    map[string][]BumpCard
	reads    map[string]int
	trials   []string
	adapts   []AdaptInput
	closed   []string
	closedAt []time.Time
	skip     map[string]string
	reports  []BumpReport
}

func newLoopRig(t *testing.T) *loopRig {
	var ts testsuite.WorkflowTestSuite
	l := &loopRig{env: ts.NewTestWorkflowEnvironment(), cards: map[string][]BumpCard{}, reads: map[string]int{}, skip: map[string]string{}}
	l.env.RegisterWorkflowWithOptions(func(ctx workflow.Context, in RoutineRunInput, b BumpRun) error { return bumpLoop(ctx, in, b) },
		workflow.RegisterOptions{Name: "loop"})
	l.env.RegisterActivityWithOptions(func(ctx context.Context, in RoutineRunInput, n int, group string, combined int64) (BumpFiled, error) {
		l.trials = append(l.trials, group)
		if why := l.skip[group]; why != "" {
			return BumpFiled{Skip: why}, nil
		}
		i := int64(len(l.trials))
		m := map[string]bump.Move{"buildkit": kitMove, "go": goMove, "node v24.22.2": nodeMove}[group]
		return BumpFiled{TaskID: "t-" + group, Issue: 71 + i, PR: 2400 + i, Moves: []bump.Move{m}}, nil
	}, activity.RegisterOptions{Name: ActivityBumpTrial})
	l.env.RegisterActivityWithOptions(func(ctx context.Context, in RoutineRunInput, n int, adapt AdaptInput) (BumpFiled, error) {
		l.adapts = append(l.adapts, adapt)
		i := int64(len(l.adapts))
		m := map[string]bump.Move{"buildkit": kitMove, "go": goMove, "node v24.22.2": nodeMove}[adapt.Group]
		return BumpFiled{TaskID: "a-" + adapt.Group, Issue: 81 + i, PR: 2500 + i, Moves: []bump.Move{m}}, nil
	}, activity.RegisterOptions{Name: ActivityBumpAdapt})
	l.env.RegisterActivityWithOptions(func(ctx context.Context, taskID string) (BumpCard, error) {
		script := l.cards[taskID]
		c := script[min(l.reads[taskID], len(script)-1)]
		l.reads[taskID]++
		if slices.Contains(l.closed, taskID) && !Final(c.Status) {
			c.Status = "closed"
		}
		return c, nil
	}, activity.RegisterOptions{Name: ActivityBumpCard})
	l.env.RegisterActivityWithOptions(func(ctx context.Context, taskID, why string) error {
		l.closed, l.closedAt = append(l.closed, taskID), append(l.closedAt, l.env.Now())
		return nil
	}, activity.RegisterOptions{Name: ActivityBumpClose})
	l.env.RegisterActivityWithOptions(func(ctx context.Context, in RoutineRunInput, rep BumpReport) error {
		l.reports = append(l.reports, rep)
		return nil
	}, activity.RegisterOptions{Name: ActivityBumpReport})
	return l
}

// run runs the loop of a run that began now, with its combined card t-c
// of buildkit, go and node, its day a day long and its budget budget.
func (l *loopRig) run(t *testing.T, budget float64) BumpReport {
	t.Helper()
	return l.runAdapting(t, budget, 0)
}

// runAdapting is run with the run's adapt cards bounded to adapt.
func (l *loopRig) runAdapting(t *testing.T, budget float64, adapt int) BumpReport {
	t.Helper()
	start := l.env.Now()
	l.env.ExecuteWorkflow("loop", RoutineRunInput{Project: codeProject, Routine: "weekly-bump"},
		BumpRun{Run: 4, Card: BumpFiled{TaskID: "t-c", Issue: 71, PR: 2400, Moves: []bump.Move{kitMove, goMove, nodeMove}},
			Until: start.Add(bumpDay), CardUntil: start.Add(6 * 24 * time.Hour), BudgetEUR: budget, AdaptCards: adapt})
	if err := l.env.GetWorkflowError(); err != nil || len(l.reports) != 1 {
		t.Fatalf("loop error %v, reports %+v", err, l.reports)
	}
	return l.reports[0]
}

// ends are the groups of rep with how each ended.
func ends(rep BumpReport) []string {
	var out []string
	for _, tr := range rep.Tried {
		out = append(out, tr.Move.Group+": "+tr.End)
	}
	return out
}

var redCombined = BumpCard{Status: "closed", Red: true, Checks: testRed, SpentEUR: 0.4}

// A combined card that closed on a red check, which main passes, makes the
// run try each group on its own card, one after the other: the next card is
// filed only when the one before ended. The green trial merges, the red one
// is dropped, and the run reports both with the spend of every card.
func TestTheRunTriesEachGroupOnItsOwnCard(t *testing.T) {
	l := newLoopRig(t)
	l.cards["t-c"] = []BumpCard{{Status: "running"}, redCombined}
	l.cards["t-buildkit"] = []BumpCard{{Status: "in-review"}, {Status: "in-review"}, {Status: "done", SpentEUR: 0.3}}
	l.cards["t-go"] = []BumpCard{{Status: "running"}, {Status: "closed", Red: true, Checks: testRed, SpentEUR: 0.1}}
	l.cards["t-node v24.22.2"] = []BumpCard{{Status: "done", SpentEUR: 0.2}}
	rep := l.run(t, 0)
	if want := []string{"buildkit: merged", "go: dropped", "node v24.22.2: merged"}; !slices.Equal(ends(rep), want) {
		t.Errorf("ends %v, want %v", ends(rep), want)
	}
	if !slices.Equal(l.trials, []string{"buildkit", "go", "node v24.22.2"}) || len(l.closed) != 0 {
		t.Errorf("trials %v, closed %v: want the three in order and none closed", l.trials, l.closed)
	}
	// each trial was filed after the card before it ended
	if l.reads["t-buildkit"] != 3 || l.reads["t-go"] != 2 {
		t.Errorf("reads %v: want buildkit read to its end before go was filed", l.reads)
	}
	if rep.Tried[0].PR != 2401 || rep.Tried[1].PR != 2402 || rep.SpentEUR < 0.999 || rep.SpentEUR > 1.001 {
		t.Errorf("report %+v: want each trial's pull request and 1.00 EUR spent", rep)
	}
}

// A group whose trial was dropped gets an adapt card, filed with the trial's
// pull request and red checks, while the run has filed fewer than its bound.
// Buildkit and go are both dropped, and a bound of one files buildkit's card
// alone: go's entry says why none came. Buildkit's card merges, so its group
// moves, and its spend counts in the run.
func TestTheRunFilesAnAdaptCardForADroppedGroupWithinItsBound(t *testing.T) {
	l := newLoopRig(t)
	red := BumpCard{Status: "closed", Red: true, Checks: testRed, SpentEUR: 0.1}
	l.cards["t-c"] = []BumpCard{redCombined}
	l.cards["t-buildkit"] = []BumpCard{red}
	l.cards["a-buildkit"] = []BumpCard{{Status: "in-review"}, {Status: "done", SpentEUR: 0.5}}
	l.cards["t-go"] = []BumpCard{red}
	l.cards["t-node v24.22.2"] = []BumpCard{{Status: "done", SpentEUR: 0.2}}
	rep := l.runAdapting(t, 0, 1)
	if want := []string{"buildkit: adapted", "go: dropped", "node v24.22.2: merged"}; !slices.Equal(ends(rep), want) {
		t.Errorf("ends %v, want %v", ends(rep), want)
	}
	if len(l.adapts) != 1 || l.adapts[0].Group != "buildkit" || l.adapts[0].Trial != 2401 || len(l.adapts[0].Checks) != len(testRed) {
		t.Errorf("adapt cards %+v: want one, for buildkit, with its trial's pull request 2401 and its red checks", l.adapts)
	}
	if rep.Tried[0].Adapt == nil || rep.Tried[0].Adapt.Issue != 82 || rep.Tried[1].Adapt != nil || rep.Tried[1].Why != "the run filed its 1 adapt cards" {
		t.Errorf("report %+v: want buildkit's adapt card #82 and go's reason", rep.Tried)
	}
	if rep.SpentEUR < 1.299 || rep.SpentEUR > 1.301 {
		t.Errorf("spent %v, want 0.4 combined + 0.1 + 0.5 + 0.1 + 0.2 = 1.30", rep.SpentEUR)
	}
	if got := rep.drops(l.env.Now()); len(got) != 1 || got[0].Move.Group != "go" {
		t.Errorf("drops %+v, want go alone: buildkit's adapt card merged", got)
	}
}

// With no bound, the default, a dropped group files no adapt card.
func TestTheRunFilesNoAdaptCardWithoutABound(t *testing.T) {
	l := newLoopRig(t)
	red := BumpCard{Status: "closed", Red: true, Checks: testRed}
	l.cards["t-c"] = []BumpCard{redCombined}
	l.cards["t-buildkit"], l.cards["t-go"], l.cards["t-node v24.22.2"] = []BumpCard{red}, []BumpCard{red}, []BumpCard{red}
	rep := l.run(t, 0)
	if want := []string{"buildkit: dropped", "go: dropped", "node v24.22.2: dropped"}; !slices.Equal(ends(rep), want) || len(l.adapts) != 0 {
		t.Errorf("ends %v, adapt cards %v, want three drops and no card", ends(rep), l.adapts)
	}
}

// An adapt card that nobody decides within the run's day is closed by the
// run, like a trial card, and its group stays dropped, remembered with its
// version.
func TestTheRunClosesAnAdaptCardThatGotNoDecision(t *testing.T) {
	l := newLoopRig(t)
	l.cards["t-c"] = []BumpCard{redCombined}
	l.cards["t-buildkit"] = []BumpCard{{Status: "closed", Red: true, Checks: testRed}}
	l.cards["a-buildkit"] = []BumpCard{{Status: "in-review"}}
	start := l.env.Now()
	rep := l.runAdapting(t, 0, 3)
	if want := []string{"buildkit: dropped", "go: not tried", "node v24.22.2: not tried"}; !slices.Equal(ends(rep), want) {
		t.Errorf("ends %v, want %v", ends(rep), want)
	}
	if !slices.Equal(l.closed, []string{"a-buildkit"}) || l.closedAt[0].Before(start.Add(bumpDay)) {
		t.Errorf("closed %v: want the adapt card closed at the end of the day", l.closed)
	}
	if got := rep.drops(start); len(got) != 1 || got[0].Move.Group != "buildkit" {
		t.Errorf("drops %+v, want buildkit remembered", got)
	}
}

// A trial that waits past the run's day for its approval, its turn or a
// human is closed by the run: its card ends closed, which closes its pull
// request, withdraws its approval and deletes its branch. The report names
// it as no decision, and the next group is not tried, as the day is over.
func TestTheRunClosesATrialThatGotNoDecisionWithinItsDay(t *testing.T) {
	l := newLoopRig(t)
	l.cards["t-c"] = []BumpCard{redCombined}
	l.cards["t-buildkit"] = []BumpCard{{Status: "in-review"}}
	start := l.env.Now()
	rep := l.run(t, 0)
	if want := []string{"buildkit: no decision", "go: not tried", "node v24.22.2: not tried"}; !slices.Equal(ends(rep), want) {
		t.Errorf("ends %v, want %v", ends(rep), want)
	}
	if !slices.Equal(l.closed, []string{"t-buildkit"}) || l.closedAt[0].Before(start.Add(bumpDay)) || l.closedAt[0].After(start.Add(bumpDay+bumpPoll)) {
		t.Errorf("closed %v at %v: want buildkit's card closed at the end of the day", l.closed, l.closedAt)
	}
	if rep.Tried[1].Why != "the run files no card a day after it began" || len(rep.drops(start)) != 0 {
		t.Errorf("report %+v: want go not tried for the day, and no drop", rep)
	}
}

// A run stops filing trials once its cards spent its budget, and the
// report says so; a group the current main no longer moves files nothing.
func TestTheRunFilesNoTrialPastItsBudget(t *testing.T) {
	l := newLoopRig(t)
	l.skip["buildkit"] = "on main m2 no pin moved"
	l.cards["t-c"] = []BumpCard{redCombined}
	l.cards["t-go"] = []BumpCard{{Status: "done", SpentEUR: 0.7}}
	rep := l.run(t, 1)
	if want := []string{"buildkit: nothing", "go: merged", "node v24.22.2: not tried"}; !slices.Equal(ends(rep), want) {
		t.Errorf("ends %v, want %v", ends(rep), want)
	}
	if !slices.Equal(l.trials, []string{"buildkit", "go"}) || rep.Tried[2].Why != "the run's cards spent 1.10 EUR, which reached its budget of 1.00 EUR" {
		t.Errorf("trials %v, report %+v", l.trials, rep)
	}
}

// A trial whose red checks fail on main too stops the run: main is red,
// which no group caused, so no later group is tried, and nothing is
// dropped.
func TestARedMainStopsTheRun(t *testing.T) {
	l := newLoopRig(t)
	l.cards["t-c"] = []BumpCard{redCombined}
	l.cards["t-buildkit"] = []BumpCard{{Status: "closed", Red: true, Checks: []FailedCheck{{Name: "lint", OnMain: true}}}}
	rep := l.run(t, 0)
	if want := []string{"buildkit: main red", "go: not tried", "node v24.22.2: not tried"}; !slices.Equal(ends(rep), want) || len(rep.drops(time.Now())) != 0 {
		t.Errorf("ends %v, drops %v, want %v and none", ends(rep), rep.drops(time.Now()), want)
	}
}

// A combined card that merged, that closed on checks main fails too, or
// that ended another way files no trial. One that waits past its bound is
// closed there and files none either.
func TestACombinedCardThatDidNotStayRedFilesNoTrial(t *testing.T) {
	for name, c := range map[string]struct {
		script []BumpCard
		closed bool
	}{
		"merged":         {script: []BumpCard{{Status: "in-review"}, {Status: "done"}}},
		"main red":       {script: []BumpCard{{Status: "closed", Red: true, Checks: []FailedCheck{{Name: "lint", OnMain: true}}}}},
		"closed by hand": {script: []BumpCard{{Status: "closed"}}},
		"no decision":    {script: []BumpCard{{Status: "in-review"}}, closed: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLoopRig(t)
			l.cards["t-c"] = c.script
			start := l.env.Now()
			rep := l.run(t, 0)
			if len(l.trials) != 0 || len(rep.Tried) != 0 {
				t.Errorf("trials %v, tried %+v: want none", l.trials, rep.Tried)
			}
			if c.closed != (len(l.closed) == 1) || c.closed && l.closedAt[0].Before(start.Add(6*24*time.Hour)) || c.closed && !rep.End.Closed {
				t.Errorf("closed %v at %v, end %+v: want closed only at the card's own bound", l.closed, l.closedAt, rep.End)
			}
		})
	}
}

// The combined card's bound is two hours before the routine's next run,
// and the trials' bound the run's day, or that same instant when it comes
// first: the run ends before the next run is due, so its hold never holds
// a later week.
func TestABumpRunEndsBeforeTheNextRunIsDue(t *testing.T) {
	loc := time.UTC
	weekly := policy.Routine{Name: "weekly-bump", Schedule: []policy.Trigger{{Cron: "0 6 * * 0"}}, BudgetEUR: 5}
	started := time.Date(2026, 12, 6, 6, 0, 0, 0, loc)
	b := bumpBounds(weekly, 3, started, loc, BumpFiled{TaskID: "t-c"})
	if want := time.Date(2026, 12, 13, 4, 0, 0, 0, loc); !b.CardUntil.Equal(want) || !b.Until.Equal(started.Add(bumpDay)) || b.BudgetEUR != 5 {
		t.Errorf("bounds %+v: want the card's at %v, the trials' a day after the start", b, want)
	}
	daily := policy.Routine{Name: "daily", Schedule: []policy.Trigger{{Cron: "0 6 * * *"}}}
	if b := bumpBounds(daily, 3, started, loc, BumpFiled{}); !b.Until.Equal(started.Add(22*time.Hour)) || !b.CardUntil.Equal(b.Until) {
		t.Errorf("a daily bump's bounds %+v: want both 22 hours after its start", b)
	}
	merges := policy.Routine{Name: "on-merges", Schedule: []policy.Trigger{{Merges: 20}}}
	if b := bumpBounds(merges, 3, started, loc, BumpFiled{}); !b.Until.Equal(started.Add(bumpDay)) || !b.CardUntil.Equal(b.Until) {
		t.Errorf("a bump with no cron's bounds %+v: want both a day after its start", b)
	}
}

// trialRun is the code project's runner with the weekly bump over bumped,
// whose timeline writes its events into the store, as factoryd's does.
func trialRun(t *testing.T) *bumpRun {
	b := newBumpRun(t, bumped)
	b.r.timeline.Events = b.store
	return b
}

// storeEvents are the store's events of kind.
func storeEvents(s *fakeStore, kind string) []Event {
	var out []Event
	for _, e := range s.events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// A trial's card moves its group alone from the current main: the lookup
// runs with the group named, and its card of source bump carries a pull
// request that names the combined one. A second filing, a retried
// activity, finds the card filed and runs no lookup.
func TestATrialCardMovesItsGroupAloneOnce(t *testing.T) {
	b := trialRun(t)
	ctx, in := context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump"}
	f, err := b.r.BumpTrial(ctx, in, 4, "node v24.22.2", 2390)
	if err != nil {
		t.Fatal(err)
	}
	id := bumpTaskID(codeProject, "weekly-bump", 4, "node v24.22.2")
	want := BumpFiled{TaskID: id, Issue: 71, PR: 2400, Moves: []bump.Move{nodeMove}}
	if !reflect.DeepEqual(f, want) || !slices.Equal(b.only, []string{"node v24.22.2"}) {
		t.Fatalf("filed %+v, lookups %q: want %+v from a lookup of node alone", f, b.only, want)
	}
	card := onlyTask(t, b.store)
	if card.ID != id || card.Source != SourceBump || card.PRNumber != 2400 || len(b.wf.started) != 1 {
		t.Errorf("card %+v, started %v: want the trial's bump card with its pull request, started", card, b.wf.started)
	}
	if len(b.forge.pulls) != 1 || b.forge.pulls[0]["title"] != "Move node v24.22.2 → v24.22.3, alone" ||
		!strings.HasPrefix(b.forge.pulls[0]["body"].(string), "The checks of pull request #2390, which moved every group, failed after one re-run. This pull request moves one group alone on main m1.") {
		t.Errorf("pulls %v: want the trial's title and the combined pull request named", b.forge.pulls)
	}
	again, err := b.r.BumpTrial(ctx, in, 4, "node v24.22.2", 2390)
	if err != nil || !reflect.DeepEqual(again, want) || len(b.only) != 1 || len(b.forge.pulls) != 1 || len(b.store.tasks) != 1 {
		t.Errorf("a second filing %+v %v, lookups %q, pulls %d, tasks %d: want the same card, no second lookup", again, err, b.only, len(b.forge.pulls), len(b.store.tasks))
	}
	// the other run's trial of the same group is another card
	if other := bumpTaskID(codeProject, "weekly-bump", 5, "node v24.22.2"); other == id || bumpTaskID(codeProject, "weekly-bump", 4, "") == id {
		t.Errorf("ids %s and %s: want one per run and group", other, id)
	}
}

// A group the current main no longer moves files no trial card.
func TestATrialOfAGroupMainNoLongerMovesFilesNothing(t *testing.T) {
	b := newBumpRun(t, bump.Result{Files: map[string]string{}})
	b.r.timeline.Events = b.store
	f, err := b.r.BumpTrial(context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump"}, 4, "go", 2390)
	if err != nil || f.Skip != "on main m1 no pin moved" || len(b.store.tasks) != 0 || len(b.forge.pulls) != 0 {
		t.Errorf("filed %+v %v, tasks %d, pulls %d: want a skip on main m1 and nothing filed", f, err, len(b.store.tasks), len(b.forge.pulls))
	}
}

// A bump card records its red checks once, and its run reads them from a
// card that ended; the factory's close of a card closes its issue as a
// recorded close of the factory, and a card that ended closes nothing.
func TestABumpCardsRedChecksAndItsClose(t *testing.T) {
	b := trialRun(t)
	ctx := context.Background()
	b.forge.prs = map[int64]*forgePR{71: {state: "open"}}
	b.store.tasks["t-b"] = Task{ID: "t-b", Repository: "sf/ai-software-factory-code", Kind: "agent", Source: SourceBump, Status: "in-review", IssueNumber: 71, PRNumber: 2400}
	if c, err := b.r.BumpCard(ctx, "t-b"); err != nil || c.Status != "in-review" || c.Red {
		t.Fatalf("an open card reads %+v %v", c, err)
	}
	for range 2 {
		if err := b.r.BumpRed(ctx, "t-b", testRed); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(storeEvents(b.store, EventBumpRed)); n != 1 {
		t.Errorf("%d bump_red events, want one", n)
	}
	if err := b.r.BumpClose(ctx, "t-b", bumpTrialClosed); err != nil {
		t.Fatal(err)
	}
	if issue := b.forge.prs[71]; issue.state != "closed" || !slices.Equal(issue.comments, []string{bumpTrialClosed}) ||
		!slices.ContainsFunc(b.store.intakeEvents, func(e IntakeEvent) bool { return e.TaskID == "t-b" && e.Kind == IntakeFactoryClosed }) {
		t.Errorf("issue %+v, intake %+v: want #71 closed with the comment as the factory's recorded close", issue, b.store.intakeEvents)
	}
	card := b.store.tasks["t-b"]
	card.Status, card.SpentEUR = "closed", 0.25
	b.store.tasks["t-b"] = card
	if c, err := b.r.BumpCard(ctx, "t-b"); err != nil || !reflect.DeepEqual(c, BumpCard{Status: "closed", SpentEUR: 0.25, Red: true, Checks: testRed}) {
		t.Errorf("the closed card reads %+v %v", c, err)
	}
	// a card that failed after its red keeps its checks: its run goes on
	card.Status = "failed"
	b.store.tasks["t-b"] = card
	if c, err := b.r.BumpCard(ctx, "t-b"); err != nil || !c.Red || !reflect.DeepEqual(c.Checks, testRed) || c.Status != "failed" {
		t.Errorf("the failed card reads %+v %v", c, err)
	}
	intake := len(b.store.intakeEvents)
	if err := b.r.BumpClose(ctx, "t-b", bumpTrialClosed); err != nil || len(b.store.intakeEvents) != intake || len(b.forge.prs[71].comments) != 1 {
		t.Errorf("a close of an ended card: %v, intake %+v", err, b.store.intakeEvents)
	}
}

// The report ends the run once: the run's outcome and note, the drop in
// the routine's memory, and one routine_ran event whose poke is the report.
// A second run of the activity writes nothing and pokes nobody again.
func TestTheBumpReportEndsTheRunOnce(t *testing.T) {
	b := trialRun(t)
	ctx := context.Background()
	run, _, _ := b.store.BeginRoutineRun(ctx, RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: bumpDue, Trigger: "cron"}, true)
	if err := b.store.RoutineRunFiled(ctx, codeProject, "weekly-bump", run.Run, "t-c", 71, "moved go 1.26.10 → 1.26.11"); err != nil {
		t.Fatal(err)
	}
	rep := BumpReport{Run: run.Run, Card: BumpFiled{TaskID: "t-c", Issue: 71, PR: 2400, Moves: []bump.Move{goMove}}, End: redCombined, SpentEUR: 0.5,
		Tried: []BumpTried{{Move: goMove, Issue: 72, PR: 2401, End: trialDropped, Card: BumpCard{Status: "closed", Red: true, Checks: testRed}}}}
	in := RoutineRunInput{Project: codeProject, Routine: "weekly-bump"}
	for range 2 {
		if err := b.r.BumpReport(ctx, in, rep); err != nil {
			t.Fatal(err)
		}
	}
	got := b.store.routineRuns[codeProject+"/weekly-bump"][0]
	if got.Ended.IsZero() || got.Outcome != "closed" || got.Note != rep.note() || got.TaskID != "t-c" || got.CostEUR != 0.5 {
		t.Errorf("run %+v: want it ended closed with the report's note and spend", got)
	}
	if drops := b.store.bumpDrops[codeProject+"/weekly-bump"]; len(drops) != 1 || drops[0].Move != goMove || drops[0].PR != 2401 {
		t.Errorf("drops %+v: want go's", drops)
	}
	ran := storeEvents(b.store, EventRoutineRan)
	if title := b.r.cfg.Policy().Tree.Projects[codeProject].Routines[0].Title; len(ran) != 1 || ran[0].Detail["poke"] != rep.Text(title) || ran[0].Detail["outcome"] != "closed" {
		t.Errorf("routine_ran %+v: want one, its poke the report", ran)
	}
}

// The routine's run of a bump files the combined card, of source bump, and
// hands its loop the card and its bounds; a retried activity hands the same.
// While the run is in flight, its card closed or not, a later run holds,
// and once the run ended a later run files again.
func TestABumpRunInFlightHoldsTheNextRun(t *testing.T) {
	b := trialRun(t)
	ctx := context.Background()
	due := bumpDue
	in := RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: due}
	res, err := b.r.RoutineRun(ctx, in)
	if err != nil || res.Bump == nil || res.Outcome != "filed" {
		t.Fatalf("run %+v %v: want the combined card filed with its loop", res, err)
	}
	card := onlyTask(t, b.store)
	if res.Bump.Card.TaskID != card.ID || card.Source != SourceBump || !res.Bump.Until.After(due) || res.Bump.BudgetEUR != 5 {
		t.Errorf("loop %+v, card %+v", res.Bump, card)
	}
	// outside an activity, as here, the handover names no execution: the
	// workflow's own activity does
	if run := b.store.routineRuns[codeProject+"/weekly-bump"][0]; run.LoopWorkflowID != "" || run.LoopRunID != "" {
		t.Errorf("run %+v: want no execution named outside an activity", run)
	}
	if again, err := b.r.RoutineRun(ctx, in); err != nil || !reflect.DeepEqual(again.Bump, res.Bump) {
		t.Errorf("a retried run %+v %v: want the same loop", again.Bump, err)
	}
	if ran := storeEvents(b.store, EventRoutineRan); len(ran) != 1 || ran[0].Detail["poke"] != nil {
		t.Errorf("routine_ran %+v: the filing pokes nobody, the report does", ran)
	}
	card.Status = "closed"
	b.store.tasks[card.ID] = card
	held, err := b.r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: due.Add(time.Hour)})
	if want := fmt.Sprintf("held: run 1 still tries the groups of #%d alone", card.IssueNumber); err != nil || held.Outcome != "held" || held.Note != want {
		t.Errorf("the next run %+v %v: want held, %q", held, err, want)
	}
	if _, err := b.store.EndBumpRun(ctx, codeProject, "weekly-bump", 1, "closed", "", card.ID, card.IssueNumber, 0, nil); err != nil {
		t.Fatal(err)
	}
	if next, err := b.r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: due.Add(2 * time.Hour)}); err != nil || next.Outcome != "filed" {
		t.Errorf("the run after the end %+v %v: want it filed", next, err)
	}
}

// A bump run whose loop failed ends failed: no card ends it. A run of a
// routine card stays filed: its card ends it.
func TestAFailedBumpLoopEndsItsRun(t *testing.T) {
	b := trialRun(t)
	ctx := context.Background()
	in := RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue}
	if _, err := b.r.RoutineRun(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := b.r.RoutineRunFailed(ctx, in, "the bump card's read: forgejo 502"); err != nil {
		t.Fatal(err)
	}
	if run := b.store.routineRuns[codeProject+"/weekly-bump"][0]; run.Ended.IsZero() || run.Outcome != "failed" || run.Note != "the bump card's read: forgejo 502" {
		t.Errorf("run %+v: want it failed with the words", run)
	}
}

// The routine's run of a bump goes on in its loop after its activity, which
// ends the run with the report; a loop that fails records the run failed.
func TestRoutineRunWorkflowRunsTheBumpsLoop(t *testing.T) {
	for name, fail := range map[string]bool{"the loop reports": false, "the loop fails": true} {
		t.Run(name, func(t *testing.T) {
			var ts testsuite.WorkflowTestSuite
			env := ts.NewTestWorkflowEnvironment()
			env.RegisterWorkflowWithOptions(RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
			start := env.Now()
			env.RegisterActivityWithOptions(func(ctx context.Context, in RoutineRunInput) (RoutineRunResult, error) {
				return RoutineRunResult{Outcome: "filed", TaskID: "t-c", Issue: 71, Bump: &BumpRun{Run: 2, Card: BumpFiled{TaskID: "t-c", Issue: 71, PR: 2400},
					Until: start.Add(bumpDay), CardUntil: start.Add(bumpDay)}}, nil
			}, activity.RegisterOptions{Name: ActivityRoutineRun})
			env.RegisterActivityWithOptions(func(ctx context.Context, taskID string) (BumpCard, error) {
				if fail {
					return BumpCard{}, terminalError("no bump card %s", taskID)
				}
				return BumpCard{Status: "done"}, nil
			}, activity.RegisterOptions{Name: ActivityBumpCard})
			var reports []BumpReport
			env.RegisterActivityWithOptions(func(ctx context.Context, in RoutineRunInput, rep BumpReport) error {
				reports = append(reports, rep)
				return nil
			}, activity.RegisterOptions{Name: ActivityBumpReport})
			var failed []string
			env.RegisterActivityWithOptions(func(ctx context.Context, in RoutineRunInput, note string) error {
				failed = append(failed, note)
				return nil
			}, activity.RegisterOptions{Name: ActivityRoutineRunFailed})
			env.ExecuteWorkflow("RoutineRunWorkflow", RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: start})
			switch {
			case fail && (env.GetWorkflowError() == nil || len(reports) != 0 || !slices.Equal(failed, []string{"no bump card t-c"})):
				t.Errorf("err %v, reports %+v, failed %q: want the run recorded failed", env.GetWorkflowError(), reports, failed)
			case !fail && (env.GetWorkflowError() != nil || len(reports) != 1 || reports[0].End.Status != "done" || len(failed) != 0):
				t.Errorf("err %v, reports %+v, failed %q: want one report of the merged card", env.GetWorkflowError(), reports, failed)
			}
		})
	}
}

// The heal pass keeps the loop of each bump run in flight alive: an
// execution that failed or is gone is started again with the run's input,
// one that runs is left alone, and one that completed without ending the
// run has its run ended failed. A run whose loop no execution was named
// for yet is left alone.
func TestHealBumpRunsKeepsTheLoopAlive(t *testing.T) {
	for name, c := range map[string]struct {
		status  string
		started int
		ended   string
	}{
		"running":             {status: ExecutionRunning},
		"failed or ended":     {status: ExecutionDead, started: 1},
		"gone":                {status: ExecutionGone, started: 1},
		"done, run left open": {status: ExecutionDone, ended: "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			b := trialRun(t)
			ctx := context.Background()
			due := bumpDue
			in := RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: due}
			if _, err := b.r.RoutineRun(ctx, in); err != nil {
				t.Fatal(err)
			}
			healBumpRuns(ctx, b.store, b.wf)
			if len(b.wf.routineRuns) != 0 {
				t.Fatalf("started %v: a run whose loop names no execution is left alone", b.wf.routineRuns)
			}
			if err := b.store.SetBumpLoopRun(ctx, codeProject, "weekly-bump", 1, "routine/w", "run-1"); err != nil {
				t.Fatal(err)
			}
			b.wf.executionStatus = map[string]string{"routine/w run-1": c.status}
			// each pass of a dead execution asks for one start, which Temporal
			// refuses while the execution it started runs; two passes of a
			// live or an ended run start nothing
			healBumpRuns(ctx, b.store, b.wf)
			if c.started == 0 {
				healBumpRuns(ctx, b.store, b.wf)
			}
			run := b.store.routineRuns[codeProject+"/weekly-bump"][0]
			switch {
			case len(b.wf.routineRuns) != c.started:
				t.Errorf("started %v, want %d starts", b.wf.routineRuns, c.started)
			case c.started == 1 && (b.wf.routineRuns[0].Project != codeProject || b.wf.routineRuns[0].Routine != "weekly-bump" || !b.wf.routineRuns[0].Due.Equal(due)):
				t.Errorf("started %+v: want the run's own input", b.wf.routineRuns[0])
			}
			if (run.Ended.IsZero() && c.ended != "") || (!run.Ended.IsZero() && (run.Outcome != c.ended || run.Note != "the loop's workflow completed without ending the run")) {
				t.Errorf("run %+v: want outcome %q", run, c.ended)
			}
		})
	}
}

// A run's activity that hands a loop over, at the run's first filing and at
// each later start of its workflow, names the execution it runs in as the
// one that runs the loop, so the heal pass finds that execution again.
func TestTheRunsActivityNamesItsExecution(t *testing.T) {
	b := trialRun(t)
	in := RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue}
	// once runs the run's activity in its own workflow, as each start of
	// the routine's run's workflow does, with that start's workflow id
	start := 0
	once := func() RoutineRunResult {
		start++
		var ts testsuite.WorkflowTestSuite
		env := ts.NewTestWorkflowEnvironment()
		env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: fmt.Sprintf("routine/start-%d", start)})
		env.RegisterWorkflowWithOptions(func(ctx workflow.Context) error {
			return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, finishOptions()), "run").Get(ctx, nil)
		}, workflow.RegisterOptions{Name: "run"})
		var res RoutineRunResult
		env.RegisterActivityWithOptions(func(ctx context.Context) error {
			var err error
			res, err = b.r.RoutineRun(ctx, in)
			return err
		}, activity.RegisterOptions{Name: "run"})
		env.ExecuteWorkflow("run")
		if err := env.GetWorkflowError(); err != nil {
			t.Fatal(err)
		}
		return res
	}
	named := func() string { return b.store.routineRuns[codeProject+"/weekly-bump"][0].LoopWorkflowID }
	// the first start files the card and names its execution; each later
	// start finds the run in flight, hands its loop over and names that
	// start's execution in its place
	if res := once(); res.Bump == nil || res.Outcome != "filed" || named() != "routine/start-1" {
		t.Fatalf("the first start %+v, named %q: want the card filed and the execution named", res, named())
	}
	for n := 2; n <= 3; n++ {
		if res := once(); res.Outcome != "filed" || res.Bump == nil || named() != fmt.Sprintf("routine/start-%d", n) {
			t.Fatalf("the start %d %+v, named %q: want the run in flight handed to its loop and named anew", n, res, named())
		}
	}
	if run := b.store.routineRuns[codeProject+"/weekly-bump"][0]; run.LoopRunID != "default-test-run-id" || len(b.store.tasks) != 1 || len(b.forge.pulls) != 1 {
		t.Errorf("run %+v, tasks %d, pulls %d: want the execution's run id and nothing filed twice", run, len(b.store.tasks), len(b.forge.pulls))
	}
}

// An adapt card moves its group alone from the current main, as a trial
// card does, but its card has the source adapt, which no bump rule closes
// at a red check: its sessions work on it. Its title and text name the move,
// the trial's pull request and the failed check with its log. A second filing
// finds the card filed, and it is a card of its own beside the trial's.
func TestAnAdaptCardCarriesTheMoveOnItsBranchAndTheFailedCheck(t *testing.T) {
	b := trialRun(t)
	ctx, in := context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump"}
	adapt := AdaptInput{Group: "node v24.22.2", Trial: 2390, Checks: testRed}
	f, err := b.r.BumpAdapt(ctx, in, 4, adapt)
	if err != nil {
		t.Fatal(err)
	}
	id := bumpTaskID(codeProject, "weekly-bump", 4, adaptPrefix+"node v24.22.2")
	if want := (BumpFiled{TaskID: id, Issue: 71, PR: 2400, Moves: []bump.Move{nodeMove}}); !reflect.DeepEqual(f, want) {
		t.Fatalf("filed %+v, want %+v", f, want)
	}
	if id == bumpTaskID(codeProject, "weekly-bump", 4, "node v24.22.2") {
		t.Errorf("the adapt card %s has its trial card's ID", id)
	}
	card := onlyTask(t, b.store)
	if card.ID != id || card.Source != SourceAdapt || card.PRNumber != 2400 || len(b.wf.started) != 1 {
		t.Errorf("card %+v, started %v: want the adapt card with its pull request, started", card, b.wf.started)
	}
	if factoryPRSources(card.Source) {
		t.Errorf("source %s is a factory pull request's: its run would start no session", card.Source)
	}
	pull := b.forge.pulls[0]
	body, _ := pull["body"].(string)
	if pull["title"] != "Adapt the code to node v24.22.2 → v24.22.3" || !strings.Contains(body, "failed after one re-run") || !strings.Contains(body, "pull request #2390") || !strings.Contains(body, "--- FAIL: TestX") {
		t.Errorf("pull %v: want the adapt title, the trial's pull request and the failed check's log", pull)
	}
	if again, err := b.r.BumpAdapt(ctx, in, 4, adapt); err != nil || !reflect.DeepEqual(again, f) || len(b.forge.pulls) != 1 || len(b.store.tasks) != 1 {
		t.Errorf("a second filing %+v %v, pulls %d, tasks %d: want the same card", again, err, len(b.forge.pulls), len(b.store.tasks))
	}
}

// The stop of an adapt card that no rung solved ends the card: the factory
// closes its issue as itself, which ends the run with the pull request
// closed and the branch deleted, and the case is withdrawn. Any other card,
// and an adapt card's stop that is no cap or gate stop, goes to a human.
func TestAnAdaptCardsUnsolvedStopClosesTheCard(t *testing.T) {
	b := trialRun(t)
	ctx := context.Background()
	b.forge.prs = map[int64]*forgePR{71: {state: "open"}}
	adapt := Task{ID: "t-a", Repository: "sf/ai-software-factory-code", Kind: "agent", Source: SourceAdapt, Status: "running", IssueNumber: 71, PRNumber: 2400}
	b.store.tasks["t-a"] = adapt
	stop := Case{ID: 9, TaskID: "t-a", Kind: CaseSessionCap, Status: CaseOpen}
	b.store.cases = []Case{stop}
	for kind, want := range map[CaseKind]bool{CaseSessionCap: true, CaseGateStop: true, CaseBudgetFloor: true, CaseHumanCard: false, CaseAgentEscalate: false} {
		if got := endsAdapt(adapt, Case{Kind: kind}); got != want {
			t.Errorf("endsAdapt of %s = %v, want %v", kind, got, want)
		}
	}
	if endsAdapt(Task{Source: SourceBump}, stop) || endsAdapt(Task{Source: SourceWebhook}, stop) {
		t.Error("a card that is no adapt card ends at its stop")
	}
	out, err := b.r.closeAdapt(ctx, adapt, stop)
	if err != nil || out.CaseID != 9 || out.Comment != 0 {
		t.Fatalf("closeAdapt = %+v, %v; want the case 9 faced to nobody", out, err)
	}
	if len(b.forge.prs[71].comments) != 1 || !strings.Contains(b.forge.prs[71].comments[0], "did not get the checks green") || b.forge.prs[71].state != "closed" {
		t.Errorf("issue 71 %+v: want the factory's closing comment and the issue closed", b.forge.prs[71])
	}
	if got, _ := b.store.CaseByID(ctx, 9); got.Status != CaseWithdrawn {
		t.Errorf("case status %s, want withdrawn", got.Status)
	}
}
