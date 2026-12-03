package factoryd

import (
	"context"
	"fmt"
	"reflect"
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
			card := routineCard(t, b.store)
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

func routineCard(t *testing.T, s *fakeStore) Task {
	t.Helper()
	for _, c := range s.tasks {
		if c.Source == "routine" {
			return c
		}
	}
	t.Fatal("no routine card")
	return Task{}
}

// A bump card whose pull request stays red after its one re-run takes the
// trial loop, with no session: the loop closes the pull request, tries the
// one group alone, which passes and merges, records its end and the card
// ends done with the merge named.
func TestARedBumpCardTakesTheTrialLoop(t *testing.T) {
	h := newWorkflowHarness(t)
	h.state = RunState{Status: "queued", Source: SourceRoutine, FactoryPR: true, Bump: true, PR: PullRequest{Number: 2400}, Head: "c7"}
	red := ChecksResult{State: ChecksFailure, Failed: []FailedCheck{{Name: "pr / test (pull_request)", Tail: "FAIL"}}}
	h.env.OnActivity(ActivityWaitChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (ChecksResult, error) {
		if sha == "g1" {
			return ChecksResult{State: ChecksSuccess}, nil
		}
		return red, nil
	})
	h.env.OnActivity(ActivityRerunChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (string, error) { return sha + "r", nil })
	var closed []int64
	h.env.OnActivity(ActivityBumpClose, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(ctx context.Context, taskID string, pr int64, why string) error {
		closed = append(closed, pr)
		return nil
	})
	h.env.OnActivity(ActivityBumpPlan, mock.Anything, "t1").Return(BumpPlan{Groups: []bump.Move{{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}}}, nil)
	h.env.OnActivity(ActivityBumpTrial, mock.Anything, "t1", "buildkit").Return(BumpTrial{Move: bump.Move{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}, PR: 2401, Head: "g1", Base: "m1"}, nil)
	h.env.OnActivity(ActivityBumpLand, mock.Anything, "t1", mock.Anything, "g1").Return(BumpLanded{Merged: true}, nil)
	var ended []BumpOutcome
	h.env.OnActivity(ActivityBumpEnd, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID string, o BumpOutcome) error {
		ended = append(ended, o)
		return nil
	})
	if final := h.run(t); final != "done" || h.finals[0][1] != "the trial loop merged buildkit" {
		t.Fatalf("finals %v: want done, the trial loop merged buildkit", h.finals)
	}
	if len(h.sessions) != 0 {
		t.Errorf("sessions %v: no session starts on a bump card", h.sessions)
	}
	if !slices.Equal(closed, []int64{2400}) || len(ended) != 1 || len(ended[0].Merged) != 1 || ended[0].Merged[0].PR != 2401 ||
		!reflect.DeepEqual(ended[0].Red, red.Failed) {
		t.Errorf("closed %v, ended %+v: want #2400 closed, #2401 merged, the red check named", closed, ended)
	}
}
