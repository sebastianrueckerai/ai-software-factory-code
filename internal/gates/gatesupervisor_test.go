package gates_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
		}, activity.RegisterOptions{Name: factoryd.ActivitySetState})
	})
	go func() { _, _ = env.ExecuteActivity(factoryd.ActivitySetState, r.task, "x") }()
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
func g6supervise(t *testing.T, r *rig, gateActivity string, input []any, canWait, canRetry bool) factoryd.GateDecision {
	t.Helper()
	_, id, done := g6liveRun(t, r)
	defer done()
	return g6superviseOn(t, r, id, gateActivity, input, canWait, canRetry)
}

// g6superviseOn runs SuperviseGate for a trip naming the run id given.
func g6superviseOn(t *testing.T, r *rig, id, gateActivity string, input []any, canWait, canRetry bool) factoryd.GateDecision {
	t.Helper()
	alert, err := r.pg.InsertAlert(t.Context(), factoryd.Alert{Kind: factoryd.AlertGateBound, Source: gateActivity, TaskID: r.task, BoundS: 30})
	if err != nil {
		t.Fatal(err)
	}
	in := factoryd.GateSupervision{CanWait: canWait, CanRetry: canRetry, Input: input,
		Trip: factoryd.GateTrip{Activity: gateActivity, ActivityID: id, Attempt: 1, AlertID: alert,
			Started: time.Now().Add(-45 * time.Second), Bound: 30 * time.Second}}
	d, err := run[factoryd.GateDecision](t, r, factoryd.ActivitySuperviseGate, r.task, in)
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

// g6alertByID is the alert row of id.
func g6alertByID(t *testing.T, r *rig, wantDetail string) map[string]any {
	t.Helper()
	rows, err := r.pg.DB().QueryContext(t.Context(), `SELECT verdict, resolved_by, resolved_at, detail FROM alerts WHERE source = $1 ORDER BY id DESC LIMIT 1`, wantDetail)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("no gate_bound alert of %s", wantDetail)
	}
	var verdict, by string
	var resolvedAt *time.Time
	var detail []byte
	if err := rows.Scan(&verdict, &by, &resolvedAt, &detail); err != nil {
		t.Fatal(err)
	}
	m := map[string]any{"verdict": verdict, "resolved_by": by, "resolved_at": resolvedAt}
	if err := json.Unmarshal(detail, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// g6putTimeline replaces the card's timeline with lines.
func g6putTimeline(t *testing.T, r *rig, lines ...string) {
	t.Helper()
	if err := r.objects.Put(t.Context(), "sessions/"+r.task+"/timeline.jsonl", []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		t.Fatal(err)
	}
}

func TestG6SuperviseGateMergeCancels(t *testing.T) {
	r := newRig(t, nil)
	r.cfg.LastFailure = func(context.Context, string, string) (string, error) {
		return "merge: forgejo: refused: status 405: not mergeable", nil
	}
	r.build()
	r.gateway.answer(`{"action":"cancel","diagnosis":"the branch conflicts with main; no retry merges it"}`)
	d := g6supervise(t, r, factoryd.ActivityMerge, []any{r.task, r.pr, r.head, "sebastian"}, true, true)
	if d.Action != factoryd.ActionCancel || d.Diagnosis != "the branch conflicts with main; no retry merges it" {
		t.Fatalf("decision = %+v", d)
	}
	bundle := g6bundle(t, r)
	if bundle["last_error"] == "" || bundle["last_error"] != "merge: forgejo: refused: status 405: not mergeable" {
		t.Fatalf("bundle = %s", bundle)
	}
	pr := bundle["state"].(map[string]any)["pull_request"].(map[string]any)
	if pr["number"] != float64(r.pr) || pr["state"] != "open" || pr["merged"] != false || pr["head"] != r.head {
		t.Fatalf("pull request state = %s", pr)
	}
	if a := g6alertByID(t, r, factoryd.ActivityMerge); a["verdict"] != factoryd.VerdictReal || a["action"] != "cancel" {
		t.Fatalf("alert = %s", a)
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
	g6supervise(t, r, factoryd.ActivityWaitChecks, []any{r.task, r.head}, true, true)
	b, _ := json.Marshal(g6bundle(t, r))
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "eyJhbGciOiJIUzI1NiJ9") {
		t.Fatalf("bundle = %s, want the comment and the key shape scrubbed", b)
	}
}
