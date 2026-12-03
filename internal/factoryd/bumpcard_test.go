package factoryd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The bump's card through the real admission and the real state moves: the
// bump pass files it with its pull request on its row, the work bound
// admits it while it stays queued, and its run takes the pull request from
// the queue into review. No session starts on it: green checks land it,
// and a red check runs once more at once, which lands it when it passes.
// Over a full bound it waits queued until a slot frees.
func TestABumpCardEntersReviewFromTheQueue(t *testing.T) {
	red := ChecksResult{State: ChecksFailure, Findings: []string{"image-build: the platform ended its pod"}, Failed: []FailedCheck{{Name: "image-build"}}}
	for name, c := range map[string]struct {
		full   bool
		checks []ChecksResult
		reruns []string
	}{
		"green checks land it alone":            {checks: []ChecksResult{{State: ChecksSuccess}}},
		"a red check that passes on its re-run": {checks: []ChecksResult{red, {State: ChecksSuccess}}, reruns: []string{"c7"}},
		"a full bound keeps it queued":          {full: true, checks: []ChecksResult{{State: ChecksSuccess}}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBumpRun(t, bumped)
			pulled := &fakeWorkflows{}
			b.r.cfg.Workflows = BoundedWorkflows{Workflows: pulled, Store: b.store, Policy: func() policy.Tree { return b.r.cfg.Policy().Tree }}
			ctx, repo := context.Background(), "sf/ai-software-factory-code"
			if c.full {
				for i := range b.r.cfg.Policy().Tree.WorkInProgressOf(repo) {
					id := fmt.Sprintf("t-busy%d", i)
					b.store.tasks[id] = Task{ID: id, Repository: repo, Kind: "agent", Track: "direct", Status: "running"}
				}
			}
			if _, err := b.r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "run-now", Due: time.Now()}); err != nil {
				t.Fatal(err)
			}
			card := bumpCard(t, b.store)
			if c.full {
				if card.Status != "queued" || card.AdmittedAt != nil || len(pulled.started) > 0 || !strings.HasPrefix(card.QueueReason, WorkBoundReason) {
					t.Fatalf("card %s %v %q, started %v: want it waiting queued behind the bound", card.Status, card.AdmittedAt, card.QueueReason, pulled.started)
				}
				busy := b.store.tasks["t-busy0"]
				busy.Status = "done"
				b.store.tasks["t-busy0"] = busy
				pullQueued(ctx, b.store, b.r.cfg.Workflows, repo)
				card, _, _ = b.store.Task(ctx, card.ID)
			}
			if card.Status != "queued" || card.AdmittedAt == nil || card.PRNumber != 2400 || !slices.Equal(pulled.started, []string{card.ID}) {
				t.Fatalf("card %s %v pr %d, started %v: want it admitted and still queued with its pull request", card.Status, card.AdmittedAt, card.PRNumber, pulled.started)
			}

			h := newWorkflowHarness(t)
			// Reconcile reads the row's status and pull request as they stand
			b.r.objects = &fakeObjectStore{}
			st, err := b.r.Reconcile(ctx, card.ID)
			if err != nil || !st.Bump || !st.FactoryPR || st.PR.Number != 2400 || st.Head != "c7" {
				t.Fatalf("Reconcile = %+v, %v: want the bump's card, a factory pull request card on #2400 at c7", st, err)
			}
			h.state = st
			var moves []string
			h.setState = func(ctx context.Context, state string) error {
				err := b.r.SetState(ctx, card.ID, state)
				row, _, _ := b.store.Task(ctx, card.ID)
				moves = append(moves, state+" → "+row.Status)
				return err
			}
			n := 0
			h.env.OnActivity(ActivityWaitChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (ChecksResult, error) {
				n++
				return c.checks[min(n, len(c.checks))-1], nil
			})
			var reruns []string
			h.env.OnActivity(ActivityRerunChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (string, error) {
				reruns = append(reruns, sha)
				return "c7r", nil
			})
			copied := h.onCopy(nil, nil)
			order := h.activityOrder()
			h.signalAfter(time.Hour, SignalPRMerged, TaskSignal{Author: "sebastian", PR: 2400})
			if final := h.run(t); final != "done" {
				t.Fatalf("final = %q, finals %v, moves %v", final, h.finals, moves)
			}
			if !slices.Contains(moves, "in-review → in-review") || slices.ContainsFunc(moves, func(m string) bool { return strings.HasSuffix(m, "→ queued") }) {
				t.Errorf("moves %v: want the row in review, never left queued", moves)
			}
			if len(h.sessions) != 0 || slices.Contains(*order, ActivityRunSession) {
				t.Errorf("sessions %v: no session starts on a bump card", h.sessions)
			}
			if !slices.Equal(reruns, c.reruns) {
				t.Errorf("re-runs of %v, want %v", reruns, c.reruns)
			}
			// the pull request's head is copied before its checks
			if (*copied)[0] != "c7" || !before(*order, ActivityCopyUpstreamImages, ActivityWaitChecks) {
				t.Errorf("copies %v, order %v: want c7 copied, then checked", *copied, *order)
			}
		})
	}
}

func bumpCard(t *testing.T, s *fakeStore) Task {
	t.Helper()
	for _, c := range s.tasks {
		if c.Source == SourceBump {
			return c
		}
	}
	t.Fatal("no bump card")
	return Task{}
}

// bumpLoopRig is a red bump card's run whose trial loop tries buildkit,
// which passes, and go, whose check fails again after its re-run. Each
// trial takes the card's own path: its checks, the review, the approval
// request and the merge at the card's turn in the project's merge queue,
// whose first turn waits behind one card. It records the trials opened,
// the pull requests closed, the approvals asked, the merges, the queue's
// entries and the steps on the card.
type bumpLoopRig struct {
	h                     *workflowHarness
	trials                []string
	closed, asked, merged []int64
	entered               int
	steps                 []string
	ended                 []BumpOutcome
}

func newBumpLoopRig(t *testing.T, st RunState) *bumpLoopRig {
	b := &bumpLoopRig{h: newWorkflowHarness(t)}
	h := b.h
	h.state = st
	h.taskConfig = &TaskConfig{Process: "spec", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
		Stages: testWorkflowConfig.Stages, Queue: policy.QueueProject}
	red := ChecksResult{State: ChecksFailure, Failed: []FailedCheck{{Name: "pr / test (pull_request)", Tail: "FAIL"}}}
	h.env.OnActivity(ActivityWaitChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (ChecksResult, error) {
		if sha == "g1" {
			return ChecksResult{State: ChecksSuccess}, nil
		}
		return red, nil
	})
	h.env.OnActivity(ActivityRerunChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (string, error) { return sha + "r", nil })
	h.env.OnActivity(ActivityBumpClose, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(ctx context.Context, taskID string, pr int64, why string) (bool, error) {
		b.closed = append(b.closed, pr)
		return false, nil
	})
	h.env.OnActivity(ActivityBumpPlan, mock.Anything, "t1").Return(func(ctx context.Context, taskID string) (BumpPlan, error) {
		return BumpPlan{Groups: []bump.Move{{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}, {Group: "go", From: "1.26.10", To: "1.26.11"}},
			Until: time.Now().Add(1000 * time.Hour)}, nil
	})
	trials := map[string]BumpTrial{
		"buildkit": {Move: bump.Move{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}, PR: 2401, Head: "g1"},
		"go":       {Move: bump.Move{Group: "go", From: "1.26.10", To: "1.26.11"}, PR: 2402, Head: "g2"},
	}
	h.env.OnActivity(ActivityBumpTrial, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, group string) (BumpTrial, error) {
		b.trials = append(b.trials, group)
		return trials[group], nil
	})
	h.env.OnActivity(ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID string, in ApprovalInput) error {
		b.asked = append(b.asked, in.PR.Number)
		return nil
	})
	h.env.OnActivity(ActivityEnterQueue, mock.Anything, "t1").Return(func(ctx context.Context, taskID string) (int, error) {
		b.entered++
		if b.entered == 1 {
			return 1, nil
		}
		return 0, nil
	})
	h.env.OnActivity(ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(ctx context.Context, taskID string, pr int64, from string) (SyncResult, error) {
		return SyncResult{To: from}, nil
	})
	h.env.OnActivity(ActivityMerge, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pr int64, commit, approver, checkedHead string, met []string) (MergeResult, error) {
			b.merged = append(b.merged, pr)
			return MergeResult{Merged: true}, nil
		})
	h.env.OnActivity(ActivityBumpStep, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID string, s BumpStep) error {
		b.steps = append(b.steps, s.Line)
		return nil
	})
	h.env.OnActivity(ActivityBumpEnd, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID string, o BumpOutcome) error {
		b.ended = append(b.ended, o)
		return nil
	})
	// the approval of buildkit's trial; go's never asks
	h.signalAfter(2*time.Hour, SignalApproved, TaskSignal{Author: ChatUser, PR: 2401})
	return b
}

// A bump card whose pull request stays red after its one re-run takes the
// trial loop, with no session: it records the loop's start, closes the
// pull request, and tries each group alone on the card's own path. The
// first trial's checks pass, its approval is asked as the bump's own pull
// request's is, and it merges at the card's turn in the merge queue, which
// it waits for once, with that wait a step on the card. The second
// trial's check fails again after its re-run: it is closed and dropped,
// and no approval is asked for it. The card ends done with both named.
func TestARedBumpCardTakesTheTrialLoop(t *testing.T) {
	b := newBumpLoopRig(t, RunState{Status: "queued", Source: SourceBump, FactoryPR: true, Bump: true, PR: PullRequest{Number: 2400}, Head: "c7"})
	if final := b.h.run(t); final != "done" || b.h.finals[0][1] != "the trial loop merged buildkit and dropped go" {
		t.Fatalf("finals %v: want done, the trial loop merged buildkit and dropped go", b.h.finals)
	}
	if len(b.h.sessions) != 0 {
		t.Errorf("sessions %v: no session starts on a bump card", b.h.sessions)
	}
	if !slices.Equal(b.trials, []string{"buildkit", "go"}) || !slices.Equal(b.closed, []int64{2400, 2402}) ||
		!slices.Equal(b.asked, []int64{2401}) || !slices.Equal(b.merged, []int64{2401}) {
		t.Errorf("trials %v, closed %v, asked %v, merged %v: want both groups tried, #2400 and #2402 closed, #2401 asked and merged",
			b.trials, b.closed, b.asked, b.merged)
	}
	if b.entered < 2 {
		t.Errorf("the merge queue was entered %d times: want the trial's turn taken again after its wait", b.entered)
	}
	want := []string{
		`The checks "pr / test (pull_request)" of pull request #2400 failed after one re-run. The factory closes it and tries each group alone.`,
		"Waiting for its turn in the merge queue: pull request #2401, 1 ahead of it.",
		"Merged alone: buildkit v0.34.2 → v0.35.1, pull request #2401.",
		`Dropped: go 1.26.10 → 1.26.11, pull request #2402: the checks "pr / test (pull_request)" failed after one re-run.`,
	}
	if !slices.Equal(b.steps, want) {
		t.Errorf("steps\n%q\nwant\n%q", b.steps, want)
	}
	if len(b.ended) != 1 || len(b.ended[0].Merged) != 1 || b.ended[0].Merged[0].PR != 2401 || len(b.ended[0].Dropped) != 1 || b.ended[0].Dropped[0].PR != 2402 {
		t.Errorf("ended %+v: want #2401 merged and #2402 dropped", b.ended)
	}
}

// A run of a bump card whose loop began goes back into the loop, whatever
// its pull request shows: the bump's own closed by the factory, which no
// longer reads as a human's close, or a trial's still open, which the
// group's new trial replaces. It records no new start, closes the bump's
// pull request again, which is no error, and tries the plan's groups.
func TestARestartedBumpCardGoesBackIntoItsLoop(t *testing.T) {
	begun := &BumpStep{Step: bumpBegun, PR: 2400, Checks: []FailedCheck{{Name: "pr / test (pull_request)"}}}
	for name, st := range map[string]RunState{
		"the bump's pull request closed by the factory": {Status: "in-review", Source: SourceBump, FactoryPR: true, Bump: true,
			PR: PullRequest{Number: 2400}, Head: "c7", PRClosed: true, Trials: begun},
		"a trial's pull request open": {Status: "in-review", Source: SourceBump, FactoryPR: true, Bump: true,
			PR: PullRequest{Number: 2401}, Head: "g0", Trials: begun},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBumpLoopRig(t, st)
			if final := b.h.run(t); final != "done" || b.h.finals[0][1] != "the trial loop merged buildkit and dropped go" {
				t.Fatalf("finals %v: want the loop run to its end", b.h.finals)
			}
			if !slices.Equal(b.closed, []int64{2400, 2402}) || !slices.Equal(b.trials, []string{"buildkit", "go"}) {
				t.Errorf("closed %v, trials %v", b.closed, b.trials)
			}
			if len(b.steps) == 0 || strings.Contains(b.steps[0], "failed after one re-run. The factory closes it") {
				t.Errorf("steps %q: want no second start", b.steps)
			}
			if len(b.h.sessions) != 0 {
				t.Errorf("sessions %v", b.h.sessions)
			}
		})
	}
}

// The heal pass's signal that reaches the run while a trial waits for its
// approval is the trial's: a human's close of the trial's pull request
// ends that trial, which the loop names and closes, and the loop goes on
// with the next group. A close of the bump's own pull request, which the
// loop closed, counts for no trial.
func TestAClosedTrialEndsThatTrialAlone(t *testing.T) {
	b := newBumpLoopRig(t, RunState{Status: "queued", Source: SourceBump, FactoryPR: true, Bump: true, PR: PullRequest{Number: 2400}, Head: "c7"})
	b.h.signalAfter(time.Hour, SignalPRClosed, TaskSignal{Author: healAuthor, PR: 2400})
	b.h.signalAfter(90*time.Minute, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 2401})
	if final := b.h.run(t); final != "closed" || b.h.finals[0][1] != "the trial loop merged no group and dropped go" {
		t.Fatalf("finals %v: want closed, go dropped and buildkit not merged", b.h.finals)
	}
	if len(b.merged) != 0 || !slices.Equal(b.closed, []int64{2400, 2401, 2402}) {
		t.Errorf("merged %v, closed %v: want #2401 closed by the loop too", b.merged, b.closed)
	}
	if len(b.ended) != 1 || !slices.Equal(b.ended[0].Skipped, []string{"buildkit v0.34.2 → v0.35.1: sebastian closed it"}) {
		t.Errorf("ended %+v: want buildkit not tried to the end, closed by sebastian", b.ended)
	}
}

// A bump card's run that a factoryd from before this one began on the
// agent's path, so its history holds no Bump, reaches RunSession, which
// refuses the card of a pull request the factory opened from the row
// alone, before any namespace or token: no session starts on it.
func TestRunSessionRefusesTheCardOfAFactoryPullRequest(t *testing.T) {
	store := newFakeStore()
	store.tasks["t-bump"] = Task{ID: "t-bump", Repository: "sf/ai-software-factory-code", Kind: "agent", Source: SourceBump, Status: "running", PRNumber: 2400}
	r := &Runner{store: store}
	_, err := r.RunSession(context.Background(), SessionInput{TaskID: "t-bump"})
	if !isTerminal(err) || !strings.Contains(err.Error(), "no session works on it") {
		t.Fatalf("RunSession = %v: want a terminal refusal", err)
	}
}
