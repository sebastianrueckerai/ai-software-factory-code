package planning_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// quietPlanStore holds the plan's read until the activity beats.
type quietPlanStore struct {
	*factoryd.PGStore
	beat <-chan struct{}
}

func (s quietPlanStore) PlanRevision(ctx context.Context, taskID string, revision int) (plans.PlanRevision, bool, error) {
	select {
	case <-s.beat:
		return s.PGStore.PlanRevision(ctx, taskID, revision)
	case <-time.After(3 * activityio.HeartbeatEvery):
		return plans.PlanRevision{}, false, errors.New("no heartbeat while the request ran")
	}
}

// Every step of a plan's request is under its heartbeats: a silent attempt
// times out and its retry runs beside it.
func TestRequestPlanBeatsWhileItRuns(t *testing.T) {
	w := newWorld(t)
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Repository: repo, Status: "running"})
	beat := make(chan struct{}, 1)
	r, err := factoryd.NewRunner(w.cfg, quietPlanStore{PGStore: w.pg, beat: beat}, w.kubeC, w.fj, nil, w.objects, w.labelDoor())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.WaitRungs)
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	env.SetTestTimeout(time.Minute)
	env.SetOnActivityHeartbeatListener(func(*activity.Info, converter.EncodedValues) {
		select {
		case beat <- struct{}{}:
		default:
		}
	})
	r.RegisterActivities(env)
	if _, err := env.ExecuteActivity(plans.ActivityRequestPlan, "t-plan", 0, int64(0)); err != nil {
		t.Fatal(err)
	}
}

// staleStore reads every task as status, as an attempt read it before
// another attempt moved it.
type staleStore struct {
	*factoryd.PGStore
	status string
}

func (s staleStore) Task(ctx context.Context, id string) (kernel.Task, bool, error) {
	t, ok, err := s.PGStore.Task(ctx, id)
	t.Status = s.status
	return t, ok, err
}

// readStale rebuilds the runner over a store that reads every task as status.
func (w *world) readStale(status string) {
	w.t.Helper()
	r, err := factoryd.NewRunner(w.cfg, staleStore{w.pg, status}, w.kubeC, w.fj, nil, w.objects, w.labelDoor())
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(r.WaitRungs)
	w.runner = r
}

// A second attempt of a plan's request that read the plan running, before the
// first moved it to waiting-human, ends well and asks nothing twice.
func TestRequestPlanHoldsWhenAnotherAttemptMovedThePlan(t *testing.T) {
	w := newWorld(t)
	p := testPlan()
	p.Questions = questQuestions()
	first := questRequest(w, p)
	before, err := w.pg.ApprovalRequests(t.Context(), "pending")
	if err != nil || len(before) != 1 || w.task("t-plan").Status != "waiting-human" {
		t.Fatalf("after the first attempt: approvals %+v (%v), plan %s", before, err, w.task("t-plan").Status)
	}
	w.readStale("running")
	second, err := w.requestPlan("t-plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if second.Comment != first.Comment || len(w.f.Issue(repo, 1).Comments) != 1 {
		t.Errorf("the second attempt's comment %d, the first's %d, %d on the issue; want one", second.Comment, first.Comment, len(w.f.Issue(repo, 1).Comments))
	}
	after, err := w.pg.ApprovalRequests(t.Context(), "pending")
	if err != nil || len(after) != 1 || after[0].ID != before[0].ID {
		t.Errorf("approvals %+v (%v), want the first attempt's %d alone", after, err, before[0].ID)
	}
	if got := w.task("t-plan").Status; got != "waiting-human" {
		t.Errorf("plan %s, want waiting-human", got)
	}
	if labels := w.f.Issue(repo, 1).Labels; !slices.Contains(labels, "state/waiting-human") {
		t.Errorf("labels %v, want state/waiting-human", labels)
	}
}

// A second attempt of a dependency ask that read the card queued, before the
// first moved it to waiting-deps, answers the same wait.
func TestDependenciesHoldWhenAnotherAttemptMovedTheCard(t *testing.T) {
	w := newWorld(t)
	w.depsFile("t-c", "queued", "")
	a := w.depsFile("t-a", "running", "")
	if err := w.pg.AddTaskDeps(t.Context(), "t-c", []string{"t-a"}); err != nil {
		t.Fatal(err)
	}
	w.depsAsk("t-c")
	w.readStale("queued")
	if d := w.depsAsk("t-c"); !slices.Equal(d.Waiting, []int64{a.IssueNumber}) {
		t.Errorf("second attempt = %+v, want waiting on #%d", d, a.IssueNumber)
	}
	if got := w.task("t-c").Status; got != "waiting-deps" {
		t.Errorf("card %s, want waiting-deps", got)
	}
}
