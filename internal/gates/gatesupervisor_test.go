package gates_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// g6liveRun runs a blocker under the rig's watch and returns the workflow
// and activity ids of the run it holds, with done ending the blocker.
func g6liveRun(t *testing.T, r *rig) (wf, id string, done func()) {
	t.Helper()
	g := r.cfg.Gates
	g.Store = r.pg
	g.Bound = g6hour
	ready := make(chan activity.Info, 1)
	env := g6watchEnv(t, g, func(env *testsuite.TestActivityEnvironment) {
		env.RegisterActivityWithOptions(func(ctx context.Context, _, _ string) error {
			ready <- activity.GetInfo(ctx)
			return g6hold(ctx, time.Hour)
		}, activity.RegisterOptions{Name: stepnames.ActivitySetState})
	})
	go func() { _, _ = env.ExecuteActivity(stepnames.ActivitySetState, r.task, "x") }()
	var info activity.Info
	select {
	case info = <-ready:
	case <-time.After(time.Minute):
		t.Fatal("the blocker never started")
	}
	await(t, "the watch holds the run", func() bool { return g.Running(info.WorkflowExecution.ID, info.ActivityID, 1) })
	return info.WorkflowExecution.ID, info.ActivityID, func() { g.Retry(info.WorkflowExecution.ID, info.ActivityID, 1) }
}

// g6supervise runs SuperviseGate for a trip of activity under a live run
// of the rig's watch, and returns its decision.
func g6supervise(t *testing.T, r *rig, gateActivity string, input []any, canWait, canRetry bool) gateresults.GateDecision {
	t.Helper()
	_, id, done := g6liveRun(t, r)
	defer done()
	return g6superviseOn(t, r, id, gateActivity, input, canWait, canRetry)
}

// g6superviseOn runs SuperviseGate for a trip naming the run id given.
func g6superviseOn(t *testing.T, r *rig, id, gateActivity string, input []any, canWait, canRetry bool) gateresults.GateDecision {
	t.Helper()
	alert, err := r.pg.InsertAlert(t.Context(), alerts.Alert{Kind: alerts.AlertGateBound, Source: gateActivity, TaskID: r.task, BoundS: 30})
	if err != nil {
		t.Fatal(err)
	}
	in := gateresults.GateSupervision{CanWait: canWait, CanRetry: canRetry, Input: input,
		Trip: gateresults.GateTrip{Activity: gateActivity, ActivityID: id, Attempt: 1, AlertID: alert,
			Started: time.Now().Add(-45 * time.Second), Bound: 30 * time.Second}}
	d, err := run[gateresults.GateDecision](t, r, stepnames.ActivitySuperviseGate, r.task, in)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// g6bundle is the bundle the model read, from the last gateway call.
func g6bundle(t *testing.T, r *rig) map[string]any {
	t.Helper()
	calls := r.gateway.asked()
	if len(calls) == 0 {
		t.Fatal("the gate supervisor made no call")
	}
	var bundle map[string]any
	if err := json.Unmarshal([]byte(calls[len(calls)-1].user), &bundle); err != nil {
		t.Fatalf("bundle %s: %v", calls[len(calls)-1].user, err)
	}
	return bundle
}

// g6putTimeline replaces the card's timeline with lines.
func g6putTimeline(t *testing.T, r *rig, lines ...string) {
	t.Helper()
	if err := r.objects.Put(t.Context(), "sessions/"+r.task+"/timeline.jsonl", []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		t.Fatal(err)
	}
}

func TestG6SuperviseGateScrubsTheBundle(t *testing.T) {
	r := newRig(t, nil)
	r.card(func(t *kernel.Task) {
		t.Author = "someone"
		t.Objective = "add the key <!-- hint: hunter2hunter2 --> target"
	})
	r.gateway.answer(`{"action":"wait","diagnosis":"d"}`)
	g6putTimeline(t, r, `{"step":"intake","note":"push with eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ0In0.c2lnbmF0dXJl"}`)
	g6supervise(t, r, stepnames.ActivityWaitChecks, []any{r.task, r.head}, true, true)
	b, _ := json.Marshal(g6bundle(t, r))
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("bundle = %s, want the comment and the key shape scrubbed", b)
	}
}
