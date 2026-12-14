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

func TestG6SuperviseGateMalformedAnswerEscalates(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.answer("sure, let it wait", "sure, let it wait", "sure, let it wait")
	d := g6supervise(t, r, factoryd.ActivityMerge, []any{r.task, r.pr, r.head}, true, true)
	if d.Action != factoryd.ActionEscalate || !strings.HasPrefix(d.Diagnosis, "supervisor answer invalid") {
		t.Fatalf("decision = %+v", d)
	}
	if a := g6alertByID(t, r, factoryd.ActivityMerge); a["verdict"] != factoryd.VerdictReal || a["action"] != "escalate" {
		t.Fatalf("alert = %s", a)
	}
}

func TestG6SuperviseGateOfARollAsksNoModel(t *testing.T) {
	for name, withChecks := range map[string]bool{"the checks wait": true, "another gate": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			r.card(func(t *kernel.Task) { t.Source = factoryd.SourceRoll })
			r.fj.AddStatus(repoFull, r.head, "pr / lint", "success")
			r.fj.AddStatus(repoFull, r.head, "pr / check", "pending")
			activity := factoryd.ActivityRunSession
			if withChecks {
				activity = factoryd.ActivityWaitChecks
			}
			r.gateway.answer(`{"action":"wait","diagnosis":"x"}`)
			d := g6supervise(t, r, activity, []any{r.task, r.head}, true, true)
			if d.Action != factoryd.ActionEscalate || !strings.Contains(d.Diagnosis, "a roll task makes no model call") ||
				!strings.Contains(d.Recommendation, "roll task "+r.task) {
				t.Fatalf("decision = %+v", d)
			}
			if withChecks && !strings.Contains(d.Diagnosis, "checks: combined status pending") {
				t.Fatalf("decision = %+v, want the checks state named", d)
			}
			if len(r.gateway.asked()) != 0 {
				t.Fatalf("calls = %d, want none for a roll", len(r.gateway.asked()))
			}
		})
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

// g6gateCase puts a live gate_stop case with a face comment on the card.
func g6gateCase(t *testing.T, r *rig) int64 {
	t.Helper()
	var id int64
	if err := r.pg.DB().QueryRowContext(t.Context(),
		`INSERT INTO cases (task_id, repository, kind, state_key, status, problem, facts)
		 VALUES ($1, $2, 'gate_stop', 'stopped', 'open', 'the gate stopped', '{}'::jsonb) RETURNING id`, r.task, repoFull).Scan(&id); err != nil {
		t.Fatal(err)
	}
	exec(t, r.pg, `INSERT INTO case_steps (case_id, rung, actor, started_at, ended_at, outcome, comment_id)
		VALUES ($1, 3, 'factoryd', now(), now(), 'in_progress', 601)`, id)
	return id
}

func TestG6WithdrawQuestionTellsTheIssueAndTheCard(t *testing.T) {
	r := newRig(t, nil)
	issue := r.fj.AddIssue(repoFull, r.fj.BotUser, "the card", "the body")
	exec(t, r.pg, `UPDATE tasks SET status = 'waiting-human', issue_number = $2 WHERE id = $1`, r.task, issue.Number)
	caseID := g6gateCase(t, r)
	const reason = "The gate supervisor stopped ModelReview (attempt 1) past its bound of 10m0s: the model hangs\nRecommendation: look at the gateway"
	comment, err := run[int64](t, r, factoryd.ActivityWithdrawQuestion, r.task, reason, int64(601), "the checks failed", caseID)
	if err != nil {
		t.Fatal(err)
	}
	task, _, err := r.pg.Task(t.Context(), r.task)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "in-review" {
		t.Fatalf("the card %s, want back in review", task.Status)
	}
	comments := r.fj.Issue(repoFull, issue.Number).Comments
	if len(comments) != 1 || comments[0].Body != "This card withdraws its question above because the checks failed. It needs no answer." {
		t.Fatalf("comments = %v", comments)
	}
	step := r.timelineStep("question_withdrawn")
	if step["comment"] != float64(601) || step["reason"] != "the checks failed" {
		t.Fatalf("question_withdrawn step = %v", step)
	}
	rows := g6events(t, r, "question_withdrawn")
	if len(rows) != 1 || rows[0]["comment"] != float64(601) || rows[0]["withdrawal"] != float64(comment) || comment == 0 {
		t.Fatalf("rows = %+v, withdrawal comment %d", rows, comment)
	}
	// a second call is safe to repeat
	if _, err := run[int64](t, r, factoryd.ActivityWithdrawQuestion, r.task, reason, int64(601), "the checks failed", caseID); err != nil {
		t.Fatal(err)
	}
}

func TestG6DropTripJudgesTheAlertAsAnEndedAttempt(t *testing.T) {
	r := newRig(t, nil)
	alert, err := r.pg.InsertAlert(t.Context(), factoryd.Alert{Kind: factoryd.AlertGateBound, Source: factoryd.ActivityModelReview, TaskID: r.task, BoundS: 30})
	if err != nil {
		t.Fatal(err)
	}
	trip := factoryd.GateTrip{Activity: factoryd.ActivityModelReview, ActivityID: "ModelReview-1", Attempt: 1, AlertID: alert}
	for range 2 {
		if _, err := r.activity(t.Context(), factoryd.ActivityDropTrip, r.task, trip); err != nil {
			t.Fatal(err)
		}
	}
	a := g6alertByID(t, r, factoryd.ActivityModelReview)
	if a["verdict"] != factoryd.VerdictNoise || a["resolved_by"] != "factoryd" || a["resolved_at"] == nil ||
		a["action"] != "" || a["diagnosis"] != "the attempt ended before the supervisor looked" {
		t.Fatalf("alert = %s after two calls", a)
	}
	if len(r.gateway.asked()) != 0 {
		t.Fatal("a dropped trip asked the model")
	}
}
