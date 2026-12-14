package upkeep_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// bumpStep is the state a scripted card reads in at one read of it.
type bumpStep struct {
	status string
	spent  float64
	red    []factoryd.FailedCheck
}

var (
	bumpRedMain = []factoryd.FailedCheck{{Name: "lint", OnMain: true}}
	bumpThree   = bumpUpdated{
		units: []factoryd.Move{bumpKit, bumpGoMove, bumpNodeMove},
		files: map[string]string{"web/package.json": "{}\n"},
	}
	bumpMoveText = map[string]string{"combined": "", "buildkit": "buildkit v0.34.2 → v0.35.1", "go": "go 1.26.10 → 1.26.11", "node": "node v24.22.2 → v24.22.3"}
)

// bumpLoopRig runs the weekly bump's workflow over the real activities, but
// for the read of a card, which first moves the card to the next step of its
// script: the card stands for the checks and the review that decide it.
type bumpLoopRig struct {
	*bumpRig
	script map[string][]bumpStep
	// nothing are the groups whose lookup moves nothing on the current main.
	nothing map[string]bool
	// failRead makes the read of the combined card fail for good.
	failRead bool

	mu    sync.Mutex
	reads map[string]int
	// pulls is the number of pull requests held at each read of a card, by key.
	pulls map[string][]int
}

func newBumpLoopRig(t *testing.T, tweak func(*policy.Routine)) *bumpLoopRig {
	t.Helper()
	files := bumpMain()
	delete(files, "upstream-images.txt")
	l := &bumpLoopRig{script: map[string][]bumpStep{}, nothing: map[string]bool{}, reads: map[string]int{}, pulls: map[string][]int{}}
	l.bumpRig = newBumpRigTree(t, files, func(tree *policy.Tree) {
		p := tree.Projects[bumpProject]
		routines := slices.Clone(p.Routines)
		for i := range routines {
			if routines[i].Name == "weekly-bump" && tweak != nil {
				tweak(&routines[i])
			}
		}
		p.Routines = routines
		tree.Projects[bumpProject] = p
	}, bumpThree)
	l.pod = func(kind string, secret map[string]string) (string, int32) {
		if kind != "update pod" {
			return "", 0
		}
		if only, _ := strings.CutSuffix(secret["names"], "\n"); l.nothing[strings.Fields(only + " x")[0]] {
			return bumpUpdateLog(t, bumpUpdated{}), 0
		}
		return bumpUpdateLog(t, bumpThree), 0
	}
	return l
}

// keyOf names the card id in the script: "combined", the group of a trial
// card, "adapt " and the group of an adapt card.
func (l *bumpLoopRig) keyOf(ctx context.Context, id string) (string, error) {
	card, ok, err := l.store.Task(ctx, id)
	if err != nil || !ok {
		return "", err
	}
	title, _, _ := strings.Cut(card.Objective, "\n\n")
	switch {
	case strings.HasPrefix(title, "Move "):
		return strings.Fields(strings.TrimPrefix(title, "Move "))[0], nil
	case strings.HasPrefix(title, "Adapt the code to "):
		return "adapt " + strings.Fields(strings.TrimPrefix(title, "Adapt the code to "))[0], nil
	}
	return "combined", nil
}

func (l *bumpLoopRig) readCard(ctx context.Context, id string) (factoryd.BumpCard, error) {
	key, err := l.keyOf(ctx, id)
	if err != nil {
		return factoryd.BumpCard{}, err
	}
	if l.failRead && key == "combined" {
		return factoryd.BumpCard{}, temporal.NewNonRetryableApplicationError("no bump card "+id, "terminal", nil)
	}
	l.mu.Lock()
	n := l.reads[key]
	l.reads[key]++
	steps := l.script[key]
	pulls := 0
	for i := int64(1); l.fj.Issue(bumpRepo, i) != nil; i++ {
		if l.fj.Issue(bumpRepo, i).Pull != nil {
			pulls++
		}
	}
	l.pulls[key] = append(l.pulls[key], pulls)
	l.mu.Unlock()
	step := bumpStep{status: "waiting-agent"}
	if len(steps) > 0 {
		step = steps[min(n, len(steps)-1)]
	}
	if !kernel.Final(step.status) && l.closedByFactory(id) {
		step.status = "closed"
	}
	if err := bumpSetCardErr(ctx, l.bumpRig, id, step.status, step.spent); err != nil {
		return factoryd.BumpCard{}, err
	}
	if step.red != nil {
		if err := l.runner.BumpRed(ctx, id, step.red); err != nil {
			return factoryd.BumpCard{}, err
		}
	}
	return l.runner.BumpCard(ctx, id)
}

// closedByFactory says the factory closed the issue of card id.
func (l *bumpLoopRig) closedByFactory(id string) bool {
	card, ok, _ := l.store.Task(context.Background(), id)
	is := l.fj.Issue(bumpRepo, card.IssueNumber)
	return ok && is != nil && is.State == "closed"
}

// run runs the workflow of the weekly bump to its end.
func (l *bumpLoopRig) run(t *testing.T) error {
	t.Helper()
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(factoryd.RoutineRunWorkflow)
	for name, fn := range map[string]any{
		factoryd.ActivityRoutineRun:       l.runner.RoutineRun,
		factoryd.ActivityRoutineRunFailed: l.runner.RoutineRunFailed,
		factoryd.ActivityBumpTrial:        l.runner.BumpTrial,
		factoryd.ActivityBumpAdapt:        l.runner.BumpAdapt,
		factoryd.ActivityBumpClose:        l.runner.BumpClose,
		factoryd.ActivityBumpReport:       l.runner.BumpReport,
		factoryd.ActivityBumpCard:         l.readCard,
	} {
		env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
	}
	env.ExecuteWorkflow(factoryd.RoutineRunWorkflow, factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue})
	if !env.IsWorkflowCompleted() {
		t.Fatal("the workflow did not complete")
	}
	return env.GetWorkflowError()
}

// titles are the titles of the pull requests of the code repository, in order.
func (l *bumpLoopRig) titles() []string {
	var out []string
	for i := int64(1); l.fj.Issue(bumpRepo, i) != nil; i++ {
		if is := l.fj.Issue(bumpRepo, i); is.Pull != nil {
			out = append(out, is.Title)
		}
	}
	return out
}

func (l *bumpLoopRig) record(t *testing.T) (factoryd.RoutineRun, string) {
	t.Helper()
	runs := bumpRuns(t, l.bumpRig)
	if len(runs) != 1 {
		t.Fatalf("%d runs, want one", len(runs))
	}
	var poke string
	for _, e := range bumpEvents(t, l.bumpRig, runs[0].TaskID, factoryd.EventRoutineRan) {
		if p, _ := e.Detail["poke"].(string); p != "" {
			poke = p
		}
	}
	return runs[0], poke
}

var (
	bumpRedStep = bumpStep{status: "closed", red: bumpRed}
	bumpDone    = func(spent float64) bumpStep { return bumpStep{status: "done", spent: spent} }
	bumpClosed  = func(spent float64) bumpStep { return bumpStep{status: "closed", spent: spent, red: bumpRed} }
)

// A combined card that closed on a red check, which main passes, makes the
// run try each group on its own card in turn. The green trial merges, the
// red one is dropped, and both are reported.
func TestTheRunTriesEachGroupOnItsOwnCard(t *testing.T) {
	l := newBumpLoopRig(t, nil)
	l.script["combined"] = []bumpStep{{status: "running"}, {status: "closed", spent: 0.4, red: bumpRed}}
	l.script["buildkit"] = []bumpStep{{status: "in-review"}, {status: "in-review"}, bumpDone(0.3)}
	l.script["go"] = []bumpStep{{status: "running"}, bumpClosed(0.1)}
	l.script["node"] = []bumpStep{bumpDone(0.2)}
	if err := l.run(t); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Update the fixed versions of outside software every week", "Move buildkit v0.34.2 → v0.35.1, alone", "Move go 1.26.10 → 1.26.11, alone", "Move node v24.22.2 → v24.22.3, alone"}; !slices.Equal(l.titles(), want) {
		t.Errorf("pull requests %q, want the combined one, then each group alone in order", l.titles())
	}
	run, poke := l.record(t)
	note := "the checks of #1 failed after one re-run, so each unit was tried alone: merged: buildkit v0.34.2 → v0.35.1, node v24.22.2 → v24.22.3; dropped: go 1.26.10 → 1.26.11"
	if run.Outcome != "done" || run.Note != note || run.CostEUR < 0.999 || run.CostEUR > 1.001 || run.Ended.IsZero() {
		t.Errorf("run %+v, want done with %q and 1.00 EUR spent", run, note)
	}
	if !strings.Contains(poke, "Merged, each alone:\n- buildkit v0.34.2 → v0.35.1, pull request #3\n- node v24.22.2 → v24.22.3, pull request #7\n") ||
		!strings.Contains(poke, "Dropped, so main keeps the old version:\n- go 1.26.10 → 1.26.11, pull request #5: the checks \"pr / test (pull_request)\" failed after one re-run\n") ||
		!strings.Contains(poke, "spent 1.00 EUR of its budget of 5.00 EUR") {
		t.Errorf("poke %q", poke)
	}
	if drops, err := l.store.BumpDrops(t.Context(), bumpProject, "weekly-bump"); err != nil || len(drops) != 1 || drops[0].Move != bumpGoMove || drops[0].PR != 5 {
		t.Errorf("drops %+v %v, want go's alone", drops, err)
	}
	// each trial is filed after the card before it ended
	if kit, goes := l.pulls["buildkit"], l.pulls["go"]; kit[len(kit)-1] != 2 || goes[0] != 3 {
		t.Errorf("pull requests held at buildkit's last read %v and go's first %v: want 2 and 3", kit, goes)
	}
}

// A group whose trial was dropped gets an adapt card while the run has
// filed fewer than its bound. The group past the bound gets an entry saying
// why none came.
func TestTheRunFilesAnAdaptCardForADroppedGroupWithinItsBound(t *testing.T) {
	l := newBumpLoopRig(t, func(r *policy.Routine) { r.AdaptCards = 1 })
	l.script["combined"] = []bumpStep{{status: "closed", spent: 0.4, red: bumpRed}}
	l.script["buildkit"] = []bumpStep{bumpClosed(0.1)}
	l.script["adapt buildkit"] = []bumpStep{{status: "in-review"}, bumpDone(0.5)}
	l.script["go"] = []bumpStep{bumpClosed(0.1)}
	l.script["node"] = []bumpStep{bumpDone(0.2)}
	if err := l.run(t); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Update the fixed versions of outside software every week", "Move buildkit v0.34.2 → v0.35.1, alone", "Adapt the code to buildkit v0.34.2 → v0.35.1", "Move go 1.26.10 → 1.26.11, alone", "Move node v24.22.2 → v24.22.3, alone"}; !slices.Equal(l.titles(), want) {
		t.Errorf("pull requests %q, want the adapt card of buildkit alone", l.titles())
	}
	run, poke := l.record(t)
	note := "the checks of #1 failed after one re-run, so each unit was tried alone: merged: node v24.22.2 → v24.22.3; adapted: buildkit v0.34.2 → v0.35.1; dropped: go 1.26.10 → 1.26.11"
	if run.Outcome != "done" || run.Note != note || run.CostEUR < 1.299 || run.CostEUR > 1.301 {
		t.Errorf("run %+v, want done with %q and 1.30 EUR spent: 0.4 + 0.1 + 0.5 + 0.1 + 0.2", run, note)
	}
	if !strings.Contains(poke, "adapt card #6 (pull request #5) merged") || !strings.Contains(poke, "and no adapt card was filed: the run filed its 1 adapt cards") {
		t.Errorf("poke %q: want buildkit's adapt card and go's reason", poke)
	}
	if drops, err := l.store.BumpDrops(t.Context(), bumpProject, "weekly-bump"); err != nil || len(drops) != 1 || drops[0].Move != bumpGoMove {
		t.Errorf("drops %+v %v, want go alone: buildkit's adapt card merged", drops, err)
	}
	var adapt int
	for _, c := range bumpCards(t, l.bumpRig) {
		if c.Source == factoryd.SourceAdapt {
			adapt++
		}
	}
	if adapt != 1 {
		t.Errorf("%d adapt cards, want one", adapt)
	}
}

// With no bound, the default, a dropped group files no adapt card.
func TestTheRunFilesNoAdaptCardWithoutABound(t *testing.T) {
	l := newBumpLoopRig(t, nil)
	l.script["combined"] = []bumpStep{{status: "closed", red: bumpRed}}
	l.script["buildkit"], l.script["go"], l.script["node"] = []bumpStep{bumpClosed(0)}, []bumpStep{bumpClosed(0)}, []bumpStep{bumpClosed(0)}
	if err := l.run(t); err != nil {
		t.Fatal(err)
	}
	run, _ := l.record(t)
	if want := "the checks of #1 failed after one re-run, so each unit was tried alone: dropped: buildkit v0.34.2 → v0.35.1, go 1.26.10 → 1.26.11, node v24.22.2 → v24.22.3"; run.Note != want {
		t.Errorf("note %q, want %q", run.Note, want)
	}
	if got := len(l.titles()); got != 4 {
		t.Errorf("%d pull requests %q, want the combined one and three trials", got, l.titles())
	}
}

// An adapt card that nobody decides within the run's day is closed by the
// run, like a trial card, and its group stays dropped, remembered with its
// version.
func TestTheRunClosesAnAdaptCardThatGotNoDecision(t *testing.T) {
	l := newBumpLoopRig(t, func(r *policy.Routine) { r.AdaptCards = 3 })
	l.script["combined"] = []bumpStep{{status: "closed", red: bumpRed}}
	l.script["buildkit"] = []bumpStep{bumpClosed(0)}
	l.script["adapt buildkit"] = []bumpStep{{status: "in-review"}}
	if err := l.run(t); err != nil {
		t.Fatal(err)
	}
	run, poke := l.record(t)
	if want := "the checks of #1 failed after one re-run, so each unit was tried alone: dropped: buildkit v0.34.2 → v0.35.1; not tried: go 1.26.10 → 1.26.11, node v24.22.2 → v24.22.3"; run.Note != want {
		t.Errorf("note %q, want %q", run.Note, want)
	}
	adapt := l.fj.Issue(bumpRepo, 6)
	if adapt == nil || adapt.State != "closed" || len(adapt.Comments) != 1 || !strings.HasPrefix(adapt.Comments[0].Body, "No decision came") {
		t.Errorf("the adapt card's issue %+v, want it closed by the run with its reason", adapt)
	}
	if !strings.Contains(poke, "and adapt card #6 (pull request #5) ended closed with no merge") {
		t.Errorf("poke %q: want the adapt card named", poke)
	}
	if drops, err := l.store.BumpDrops(t.Context(), bumpProject, "weekly-bump"); err != nil || len(drops) != 1 || drops[0].Move != bumpKit {
		t.Errorf("drops %+v %v, want buildkit remembered", drops, err)
	}
}

// The run closes a trial that waits past the run's day. Its card ends
// closed with its pull request closed, and no further group is tried.
func TestTheRunClosesATrialThatGotNoDecisionWithinItsDay(t *testing.T) {
	l := newBumpLoopRig(t, nil)
	l.script["combined"] = []bumpStep{{status: "closed", red: bumpRed}}
	l.script["buildkit"] = []bumpStep{{status: "in-review"}}
	if err := l.run(t); err != nil {
		t.Fatal(err)
	}
	run, poke := l.record(t)
	if want := "the checks of #1 failed after one re-run, so each unit was tried alone: no decision: buildkit v0.34.2 → v0.35.1; not tried: go 1.26.10 → 1.26.11, node v24.22.2 → v24.22.3"; run.Note != want {
		t.Errorf("note %q, want %q", run.Note, want)
	}
	trial := l.fj.Issue(bumpRepo, 4)
	if trial == nil || trial.State != "closed" || len(trial.Comments) != 1 || !strings.HasPrefix(trial.Comments[0].Body, "No decision came within the update's day") {
		t.Errorf("the trial card's issue %+v, want it closed by the run with its reason", trial)
	}
	if !strings.Contains(poke, "- go 1.26.10 → 1.26.11: the run files no card a day after it began") {
		t.Errorf("poke %q: want go not tried for the day", poke)
	}
	if drops, err := l.store.BumpDrops(t.Context(), bumpProject, "weekly-bump"); err != nil || len(drops) != 0 {
		t.Errorf("drops %+v %v, want none: a card with no decision is no drop", drops, err)
	}
}

// A run stops filing trials once its cards spent its budget, and the
// report says so; a group the current main no longer moves files nothing.
func TestTheRunFilesNoTrialPastItsBudget(t *testing.T) {
	l := newBumpLoopRig(t, func(r *policy.Routine) { r.BudgetEUR = 1 })
	l.nothing["buildkit"] = true
	l.script["combined"] = []bumpStep{{status: "closed", spent: 0.4, red: bumpRed}}
	l.script["go"] = []bumpStep{bumpDone(0.7)}
	if err := l.run(t); err != nil {
		t.Fatal(err)
	}
	run, poke := l.record(t)
	if want := "the checks of #1 failed after one re-run, so each unit was tried alone: merged: go 1.26.10 → 1.26.11; nothing to move: buildkit v0.34.2 → v0.35.1; not tried: node v24.22.2 → v24.22.3"; run.Note != want {
		t.Errorf("note %q, want %q", run.Note, want)
	}
	if !strings.Contains(poke, "- node v24.22.2 → v24.22.3: the run's cards spent 1.10 EUR, which reached its budget of 1.00 EUR") || len(l.titles()) != 2 {
		t.Errorf("poke %q, pull requests %q: want node held back by the budget and one trial", poke, l.titles())
	}
}

// A trial whose red checks fail on main too stops the run: main is red,
// which no group caused, so no later group is tried, and nothing is
// dropped.
func TestARedMainStopsTheRun(t *testing.T) {
	l := newBumpLoopRig(t, nil)
	l.script["combined"] = []bumpStep{{status: "closed", red: bumpRed}}
	l.script["buildkit"] = []bumpStep{{status: "closed", red: bumpRedMain}}
	if err := l.run(t); err != nil {
		t.Fatal(err)
	}
	run, _ := l.record(t)
	if want := "the checks of #1 failed after one re-run, so each unit was tried alone: main turned red: buildkit v0.34.2 → v0.35.1; not tried: go 1.26.10 → 1.26.11, node v24.22.2 → v24.22.3"; run.Note != want {
		t.Errorf("note %q, want %q", run.Note, want)
	}
	if drops, err := l.store.BumpDrops(t.Context(), bumpProject, "weekly-bump"); err != nil || len(drops) != 0 {
		t.Errorf("drops %+v %v, want none", drops, err)
	}
}

// A combined card that merged, that closed on checks main fails too, or
// that ended another way files no trial. One that waits past its bound is
// closed there and files none either.
func TestACombinedCardThatDidNotStayRedFilesNoTrial(t *testing.T) {
	for name, c := range map[string]struct {
		script []bumpStep
		closed bool
		note   string
	}{
		"merged":         {[]bumpStep{{status: "in-review"}, bumpDone(0)}, false, "pull request #1 merged: buildkit v0.34.2 → v0.35.1, go 1.26.10 → 1.26.11, node v24.22.2 → v24.22.3"},
		"main red":       {[]bumpStep{{status: "closed", red: bumpRedMain}}, false, "the checks of #1 failed after one re-run and fail on main too: main is red, so no unit was tried alone"},
		"closed by hand": {[]bumpStep{{status: "closed"}}, false, "card #2 ended closed with no merge, so no unit was tried alone"},
		"no decision":    {[]bumpStep{{status: "in-review"}}, true, "#1 got no decision before the next run, so the factory closed it"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newBumpLoopRig(t, nil)
			l.script["combined"] = c.script
			if err := l.run(t); err != nil {
				t.Fatal(err)
			}
			run, _ := l.record(t)
			if run.Note != c.note || len(l.titles()) != 1 {
				t.Errorf("note %q, %d pull requests: want %q and the combined one alone", run.Note, len(l.titles()), c.note)
			}
			if closed := l.fj.Issue(bumpRepo, 2).State == "closed"; closed != c.closed {
				t.Errorf("the combined card's issue closed %v, want %v: only a card with no decision is closed by the run", closed, c.closed)
			}
		})
	}
}

// The routine's run of a bump goes on in its loop after its activity,
// which ends the run with the report; a loop that fails records the run
// failed.
func TestARunWhoseLoopFailsIsRecordedFailed(t *testing.T) {
	l := newBumpLoopRig(t, nil)
	l.failRead = true
	if err := l.run(t); err == nil {
		t.Fatal("the workflow did not fail")
	}
	runs := bumpRuns(t, l.bumpRig)
	if len(runs) != 1 || runs[0].Outcome != "failed" || !strings.HasPrefix(runs[0].Note, "no bump card ") || runs[0].Ended.IsZero() {
		t.Errorf("runs %+v: want the run failed with the words of the loop's error", runs)
	}
}
