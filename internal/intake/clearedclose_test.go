package intake_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	// clearedFiredAt and clearedResolvedAt are when fp1 fires and clears;
	// clearedNever is the endsAt of a firing.
	clearedFiredAt    = "2026-09-28T20:01:29Z"
	clearedResolvedAt = "2026-09-28T20:40:29Z"
	clearedNever      = "0001-01-01T00:00:00Z"
)

// clearedNoAgents makes demo-app a project that runs no agents, so its
// alerts file held human cards.
func clearedNoAgents(r *alertRig) {
	demo := r.tree.Projects["demo-app"]
	demo.Agents = policy.AgentsNone
	r.tree.Projects["demo-app"] = demo
	r.setPolicy(r.tree)
}

// clearedPost delivers alerts and fails the test unless SigNoz is answered
// 200.
func clearedPost(t *testing.T, r *alertRig, alerts ...map[string]any) {
	t.Helper()
	if rec := r.postAlerts(alerts...); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

// clearedHeld is an alert rig whose project runs no agents, fp1 firing on
// demo-staging: its card held, waiting for its face with no issue.
func clearedHeld(t *testing.T) *alertRig {
	t.Helper()
	r := newAlertRig(t, "cleared")
	clearedNoAgents(r)
	clearedPost(t, r, sigAlert("firing", "fp1", "demo-staging", clearedFiredAt, clearedNever))
	return r
}

// clearedFaced is clearedHeld with the card faced and fp1 cleared: the
// card waits for the human on issue 1, whose one comment is the resolve's.
func clearedFaced(t *testing.T) (*alertRig, kernel.Task) {
	t.Helper()
	r := clearedHeld(t)
	id := clearedRow(t, r, "fp1").TaskID
	clearedFace(t, r, id)
	clearedPost(t, r, sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	return r, clearedTask(t, r, id)
}

type clearedLeases struct{}

func (clearedLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (clearedLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

// clearedFace faces held card id as the ladder does once a rung handed its
// case up: the case's rung 2 step, then the runner's Face, which files the
// card's issue and leaves it waiting for the human.
func clearedFace(t *testing.T, r *alertRig, id string) {
	t.Helper()
	ctx := context.Background()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = r.tree.Projects
	v := policy.Version{ID: 1, Commit: "c1", Tree: tree}
	runner, err := factoryd.NewRunner(factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-", WorkerImage: "reg/worker@sha256:abc", SandboxBaseImage: "reg/sandbox-base@sha256:bcd",
		RegistryHost: "store.test", GatewayURL: "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL: "http://forgejo-http.forgejo.svc.cluster.local:3000", Models: factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens: 8192, HeadroomTokens: 16384, EgressCanary: "example.com:443", EgressDirectIP: "192.0.2.7:443",
		Supervisor: factoryd.SupervisorConfig{RepetitionEvents: 24}, Leases: clearedLeases{}, Gates: &factoryd.GateWatch{},
		Policy: func() policy.Version { return v }, PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil },
		Workflows: r.wf, LastFailure: func(context.Context, string, string) (string, error) { return "", nil }, Timeline: r.alerts.Timeline,
	}, r.pg, nil, r.f, nil, r.alerts.Timeline.Objects, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.pg.NewestAskCase(ctx, id)
	if err != nil || c.ID == 0 {
		t.Fatalf("card %s's live ask: %+v, %v", id, c, err)
	}
	if _, err := r.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 2, Actor: "big", Found: "a human decides", Outcome: "handed_up"}); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Face(ctx, clearedTask(t, r, id), c, factoryd.Stop{}, "next", nil, nil); err != nil {
		t.Fatalf("face: %v", err)
	}
	if got := clearedTask(t, r, id); got.Status != "waiting-human" || got.IssueNumber == 0 {
		t.Fatalf("the faced card is %s on #%d, want waiting-human on its issue", got.Status, got.IssueNumber)
	}
}

// clearedRow is the alert row of fingerprint fp.
func clearedRow(t *testing.T, r *alertRig, fp string) factoryd.Alert {
	t.Helper()
	row, ok, err := r.pg.AlertByFingerprint(context.Background(), factoryd.AlertSigNoz, fp)
	if err != nil || !ok {
		t.Fatalf("alert row of %s: %v, %v", fp, ok, err)
	}
	return row
}

// clearedTask is card id.
func clearedTask(t *testing.T, r *alertRig, id string) kernel.Task {
	t.Helper()
	task, ok, err := r.pg.Task(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("task %s: %v, %v", id, ok, err)
	}
	return task
}

// clearedComments are the bodies of the bot's comments on demo-app's issue
// n.
func clearedComments(r *alertRig, n int64) []string {
	var out []string
	is := r.fj.Issue(demoRepo, n)
	if is == nil {
		return nil
	}
	for _, c := range is.Comments {
		if c.User == r.fj.BotUser {
			out = append(out, c.Body)
		}
	}
	return out
}

// clearedState is the state of demo-app's issue n, "" when there is none.
func clearedState(r *alertRig, n int64) string {
	if is := r.fj.Issue(demoRepo, n); is != nil {
		return is.State
	}
	return ""
}

// clearedCalls counts the requests to demo-app's issues that match
// method and the path's suffix after the issue number ("" for the issue
// itself), from request from on.
func clearedCalls(r *alertRig, from int, method, suffix string) int {
	n := 0
	for _, q := range r.fj.Requests()[from:] {
		rest, ok := strings.CutPrefix(q.Path, "/api/v1/repos/"+demoRepo+"/issues/")
		if !ok || q.Method != method {
			continue
		}
		if _, tail, _ := strings.Cut(rest, "/"); tail == suffix {
			n++
		}
	}
	return n
}

// clearedEvents are card id's events of kind, newest first.
func clearedEvents(t *testing.T, r *alertRig, id, kind string) []kernel.Event {
	t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), id, kind, 50)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// A faced card nobody touched closes once its alert cleared: the row
// judged unjudged by factoryd, the issue closed with the note after the
// resolve's comment, the bot's close recorded, one task_ended. A second
// pass closes nothing again.
func TestAClearedAlertClosesItsUntouchedHumanCard(t *testing.T) {
	ctx := context.Background()
	r, task := clearedFaced(t)
	if err := r.alerts.CloseCleared(ctx); err != nil {
		t.Fatal(err)
	}
	row := clearedRow(t, r, "fp1")
	if row.Verdict != factoryd.VerdictUnjudged || row.ResolvedBy != "factoryd" || row.Detail["closed"] != "cleared" {
		t.Fatalf("row %+v, want unjudged by factoryd, closed cleared", row)
	}
	if got := clearedTask(t, r, task.ID).Status; got != "closed" {
		t.Fatalf("task %s, want closed", got)
	}
	want := []string{"Resolved at " + clearedResolvedAt,
		"The alert cleared at " + clearedResolvedAt + ". Nobody touched the card, so it closes."}
	if got := clearedComments(r, task.IssueNumber); !slices.Equal(got, want) || clearedState(r, task.IssueNumber) != "closed" {
		t.Fatalf("comments %q, issue %s; want %q and the issue closed", got, clearedState(r, task.IssueNumber), want)
	}
	events, err := r.pg.IntakeEvents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(e factoryd.IntakeEvent) bool {
		return e.Kind == factoryd.IntakeFactoryClosed && e.CommentID == task.IssueNumber
	}) {
		t.Fatalf("intake events %+v: the bot's close of issue %d is not recorded", events, task.IssueNumber)
	}
	ends := clearedEvents(t, r, task.ID, kernel.EventTaskEnded)
	if len(ends) != 1 || ends[0].Detail["state"] != "closed" || ends[0].Detail["reason"] != "the alert cleared at "+clearedResolvedAt {
		t.Fatalf("task_ended %+v", ends)
	}
	from := len(r.fj.Requests())
	if err := r.alerts.CloseCleared(ctx); err != nil || clearedCalls(r, from, http.MethodPatch, "") != 0 || len(clearedComments(r, task.IssueNumber)) != 2 {
		t.Fatalf("second pass: %v, %d closes, comments %q", err, clearedCalls(r, from, http.MethodPatch, ""), clearedComments(r, task.IssueNumber))
	}
}
