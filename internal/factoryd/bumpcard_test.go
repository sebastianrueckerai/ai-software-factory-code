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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The bump's card through the real start and the real state moves: the
// bump pass files it with its pull request on its row, it starts at once
// outside the work bound, whose slots it takes none of, even over a full
// bound, and its run takes the pull request from the queue into review.
// No session starts on it: green checks land it, and a red check runs once
// more at once, which lands it when it passes.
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
			if _, err := b.r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "run-now", Due: bumpDue}); err != nil {
				t.Fatal(err)
			}
			card := bumpCard(t, b.store)
			if card.Status != "queued" || card.AdmittedAt != nil || card.QueueReason != "" || card.PRNumber != 2400 || !slices.Equal(pulled.started, []string{card.ID}) {
				t.Fatalf("card %s %v %q pr %d, started %v: want it started at once, still queued with its pull request and no slot taken",
					card.Status, card.AdmittedAt, card.QueueReason, card.PRNumber, pulled.started)
			}

			h := newWorkflowHarness(t)
			// Reconcile reads the row's status and pull request as they stand
			b.r.objects = &fakeObjectStore{}
			st, err := b.r.Reconcile(ctx, card.ID)
			if err != nil || !st.Bump || !st.FactoryPR || st.PR.Number != 2400 || st.Head != "c7" {
				t.Fatalf("Reconcile = %+v, %v: want the update's card, a factory pull request card on #2400 at c7", st, err)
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

// bumpCardRig is a bump card's run on pull request st.PR through the
// card's own path, with no session: checks answers each head's checks, a
// re-run of head h makes head h+"r", the approval is asked of the ladder,
// the merge queue's turn comes at once and its sync moves the head to
// synced (none when ""), touching a file of the pull request. A sync keeps
// the pull request's change set, as a merge of main does. It records
// the re-runs, the checks the card recorded red, the approvals asked, and
// the merges with their time.
type bumpCardRig struct {
	h        *workflowHarness
	reruns   []string
	red      [][]FailedCheck
	asked    []int64
	merged   []int64
	mergedAt []time.Time
}

func newBumpCardRig(t *testing.T, st RunState, synced string, checks func(head string) ChecksResult) *bumpCardRig {
	b := &bumpCardRig{h: newWorkflowHarness(t)}
	h := b.h
	h.state = st
	h.taskConfig = &TaskConfig{Process: "spec", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
		Stages: testWorkflowConfig.Stages, Queue: policy.QueueProject}
	h.changeSet = func(string) (string, error) { return "the moves of the pull request", nil }
	h.env.OnActivity(ActivityWaitChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (ChecksResult, error) {
		return checks(sha), nil
	})
	h.env.OnActivity(ActivityRerunChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (string, error) {
		b.reruns = append(b.reruns, sha)
		return sha + "r", nil
	})
	h.env.OnActivity(ActivityBumpRed, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID string, failed []FailedCheck) error {
		b.red = append(b.red, failed)
		return nil
	})
	h.env.OnActivity(ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID string, in ApprovalInput) error {
		b.asked = append(b.asked, in.PR.Number)
		return nil
	})
	h.env.OnActivity(ActivityEnterQueue, mock.Anything, "t1").Return(0, nil)
	h.env.OnActivity(ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(ctx context.Context, taskID string, pr int64, from string) (SyncResult, error) {
		if synced == "" || from == synced || strings.HasPrefix(from, synced) {
			return SyncResult{To: from}, nil
		}
		return SyncResult{To: synced, Overlap: []string{"go.mod"}}, nil
	})
	h.env.OnActivity(ActivityMerge, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pr int64, commit, approver, checkedHead string, met []string) (MergeResult, error) {
			b.merged, b.mergedAt = append(b.merged, pr), append(b.mergedAt, h.env.Now())
			return MergeResult{Merged: true}, nil
		})
	return b
}

// A bump card whose checks stay red after their one re-run records them
// and closes, with no session and no approval asked: its run's Finish
// closes the pull request and deletes the branch, and the bump's run
// reads the record.
func TestARedBumpCardClosesAfterItsOneReRun(t *testing.T) {
	failed := []FailedCheck{{Name: "image-build", Tail: "FAIL"}}
	b := newBumpCardRig(t, RunState{Status: "queued", Source: SourceBump, FactoryPR: true, Bump: true, PR: PullRequest{Number: 2400}, Head: "c7"}, "",
		func(string) ChecksResult {
			return ChecksResult{State: ChecksFailure, Findings: []string{"image-build: FAIL"}, Failed: failed}
		})
	want := `the checks "image-build" failed after one re-run, so the factory closes the pull request, and the update's run reports what comes next`
	if final := b.h.run(t); final != "closed" || b.h.finals[0][1] != want {
		t.Fatalf("finals %v: want closed, %q", b.h.finals, want)
	}
	if !slices.Equal(b.reruns, []string{"c7"}) || len(b.red) != 1 || !reflect.DeepEqual(b.red[0], failed) {
		t.Errorf("re-runs %v, red %v: want one re-run of c7, then its checks recorded", b.reruns, b.red)
	}
	if len(b.h.sessions) != 0 || len(b.asked) != 0 {
		t.Errorf("sessions %v, asked %v: want none", b.h.sessions, b.asked)
	}
}

// A bump card's head that the merge queue's sync moved is a new head: its
// red checks run once more there, though the card counts the synced head
// as checked anew, and stay red after that one re-run, which closes the
// card.
func TestARedHeadAfterTheQueuesSyncGetsItsOneReRun(t *testing.T) {
	b := newBumpCardRig(t, RunState{Status: "queued", Source: SourceBump, FactoryPR: true, Bump: true, PR: PullRequest{Number: 2400}, Head: "c7"}, "s1",
		func(head string) ChecksResult {
			if head == "c7" {
				return ChecksResult{State: ChecksSuccess}
			}
			return ChecksResult{State: ChecksFailure, Failed: []FailedCheck{{Name: "test"}}}
		})
	b.h.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: ChatUser, PR: 2400})
	if final := b.h.run(t); final != "closed" {
		t.Fatalf("finals %v: want closed", b.h.finals)
	}
	if !slices.Equal(b.reruns, []string{"s1"}) || len(b.red) != 1 || len(b.merged) != 0 {
		t.Errorf("re-runs %v, red %v, merged %v: want one re-run of the synced head s1, its checks recorded red, no merge", b.reruns, b.red, b.merged)
	}
}

// A trial's card holds its own pull request alone: the merge and the
// approval of the trial before it, which reach it late, count for nothing,
// and its own approval merges its own pull request.
func TestATrialCardIgnoresTheSignalsOfAnotherPullRequest(t *testing.T) {
	b := newBumpCardRig(t, RunState{Status: "queued", Source: SourceBump, FactoryPR: true, Bump: true, PR: PullRequest{Number: 2402}, Head: "g2"}, "",
		func(string) ChecksResult { return ChecksResult{State: ChecksSuccess} })
	b.h.signalAfter(10*time.Minute, SignalPRMerged, TaskSignal{Author: "factory-agent", PR: 2401})
	b.h.signalAfter(20*time.Minute, SignalApproved, TaskSignal{Author: ChatUser, PR: 2401})
	b.h.signalAfter(2*time.Hour, SignalApproved, TaskSignal{Author: ChatUser, PR: 2402})
	start := b.h.env.Now()
	if final := b.h.run(t); final != "done" {
		t.Fatalf("finals %v: want done", b.h.finals)
	}
	if !slices.Equal(b.asked, []int64{2402}) || !slices.Equal(b.merged, []int64{2402}) || b.mergedAt[0].Before(start.Add(2*time.Hour)) {
		t.Errorf("asked %v, merged %v at %v: want #2402 asked, and merged on its own approval two hours in", b.asked, b.merged, b.mergedAt)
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
