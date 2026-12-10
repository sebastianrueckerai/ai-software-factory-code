//go:build intake_cleared

package intake_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
func clearedFaced(t *testing.T) (*alertRig, factoryd.Task) {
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
func clearedTask(t *testing.T, r *alertRig, id string) factoryd.Task {
	t.Helper()
	task, ok, err := r.pg.Task(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("task %s: %v, %v", id, ok, err)
	}
	return task
}

// clearedStates are the states of the rig's cards by their alert's
// fingerprint, and their ids.
func clearedStates(t *testing.T, r *alertRig) (map[string]string, map[string]string) {
	t.Helper()
	rows, err := r.pg.NewestAlertRows(context.Background(), factoryd.AlertSigNoz, "")
	if err != nil {
		t.Fatal(err)
	}
	status, ids := map[string]string{}, map[string]string{}
	for _, row := range rows {
		status[row.Fingerprint], ids[row.Fingerprint] = clearedTask(t, r, row.TaskID).Status, row.TaskID
	}
	return status, ids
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

// clearedIssueCalls counts every request to demo-app's issues from request
// from on.
func clearedIssueCalls(r *alertRig, from int) int {
	n := 0
	for _, q := range r.fj.Requests()[from:] {
		if strings.HasPrefix(q.Path, "/api/v1/repos/"+demoRepo+"/issues") {
			n++
		}
	}
	return n
}

// clearedCloses are the words of factoryd's closes of card id that had no
// issue.
func clearedCloses(t *testing.T, r *alertRig, id string) []string {
	t.Helper()
	events, err := r.pg.IntakeEvents(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Kind == factoryd.IntakeFactoryClosed && e.CommentID == 0 {
			out = append(out, e.Body)
		}
	}
	return out
}

// clearedConfirmed says whether factoryd's close of card id on issue (0
// for none) is recorded and confirmed.
func clearedConfirmed(t *testing.T, r *alertRig, id string, issue int64) bool {
	t.Helper()
	var ok bool
	if err := r.pg.DB().QueryRowContext(context.Background(), `SELECT EXISTS (SELECT 1 FROM intake_events
		WHERE task_id = $1 AND kind = $2 AND comment_id = $3 AND confirmed_at IS NOT NULL)`, id, factoryd.IntakeFactoryClosed, issue).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// clearedEvents are card id's events of kind, newest first.
func clearedEvents(t *testing.T, r *alertRig, id, kind string) []factoryd.Event {
	t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), id, kind, 50)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// clearedWithdrawn fails unless card id's one question_withdrawn row, by
// the factory, carries reason and the moments said, and the live ask it
// names ended withdrawn with that reason.
func clearedWithdrawn(t *testing.T, r *alertRig, id, reason string, said factoryd.Moments) {
	t.Helper()
	rows := clearedEvents(t, r, id, factoryd.EventQuestionWithdrawn)
	if len(rows) != 1 {
		t.Fatalf("card %s has %d question_withdrawn rows, want 1: %+v", id, len(rows), rows)
	}
	row := rows[0]
	if row.Actor != factoryd.FactoryDecider || row.Via != factoryd.ViaFactoryd || row.Detail["reason"] != reason {
		t.Fatalf("withdrawn row = %+v, want the factory's with reason %q", row, reason)
	}
	got := factoryd.MomentsOf(row.Detail)
	if len(got) != len(said) {
		t.Fatalf("row moments = %+v, want %+v", got, said)
	}
	for i := range said {
		if !got[i].At.Equal(said[i].At) || got[i].Layout != said[i].Layout {
			t.Fatalf("row moments = %+v, want %+v", got, said)
		}
	}
	caseID, err := strconv.ParseInt(fmt.Sprint(row.Detail["case_id"]), 10, 64)
	if err != nil {
		t.Fatalf("the row's case_id %v: %v", row.Detail["case_id"], err)
	}
	c, err := r.pg.CaseByID(context.Background(), caseID)
	if err != nil || c.TaskID != id || c.Status != factoryd.CaseWithdrawn || c.Resolution == nil || c.Resolution.Reason != reason {
		t.Fatalf("the row's case = %+v (%v), want card %s's, withdrawn with %q", c, err, id, reason)
	}
}

// A cleared alert's held card, untouched as it has no issue, closes with
// no forge call: factoryd records its close, which the next heal confirms.
// The card stores the record's first sentence as why it closed.
func TestAClearedAlertClosesItsHeldCard(t *testing.T) {
	ctx := context.Background()
	r := clearedHeld(t)
	clearedPost(t, r, sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	id := clearedRow(t, r, "fp1").TaskID
	from := len(r.fj.Requests())
	if err := r.alerts.CloseCleared(ctx); err != nil {
		t.Fatal(err)
	}
	row, got := clearedRow(t, r, "fp1"), clearedTask(t, r, id)
	if row.Verdict != factoryd.VerdictUnjudged || row.Detail["closed"] != "cleared" || got.Status != "closed" ||
		got.ClosingReason != "The alert cleared at "+clearedResolvedAt+"." {
		t.Fatalf("row %+v, task %s for %q; want the row closed cleared, the card closed for the alert's clearing", row, got.Status, got.ClosingReason)
	}
	want := []string{"The alert cleared at " + clearedResolvedAt + ". Nobody touched the card, so it closes."}
	if got := clearedCloses(t, r, id); !slices.Equal(got, want) || clearedIssueCalls(r, from) != 0 {
		t.Fatalf("factory closes %q, %d calls to the issues; want %q and no forge call", got, clearedIssueCalls(r, from), want)
	}
	if err := r.in.HealFactoryCloses(ctx); err != nil || !clearedConfirmed(t, r, id, 0) || clearedTask(t, r, id).Status != "closed" || clearedIssueCalls(r, from) != 0 {
		t.Fatalf("heal: %v, confirmed %v, task %s, %d calls to the issues", err, clearedConfirmed(t, r, id, 0), clearedTask(t, r, id).Status, clearedIssueCalls(r, from))
	}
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
	ends := clearedEvents(t, r, task.ID, factoryd.EventTaskEnded)
	if len(ends) != 1 || ends[0].Detail["state"] != "closed" || ends[0].Detail["reason"] != "the alert cleared at "+clearedResolvedAt {
		t.Fatalf("task_ended %+v", ends)
	}
	from := len(r.fj.Requests())
	if err := r.alerts.CloseCleared(ctx); err != nil || clearedCalls(r, from, http.MethodPatch, "") != 0 || len(clearedComments(r, task.IssueNumber)) != 2 {
		t.Fatalf("second pass: %v, %d closes, comments %q", err, clearedCalls(r, from, http.MethodPatch, ""), clearedComments(r, task.IssueNumber))
	}
}

// A touched card stays, its row marked touched: the next pass reads
// nothing of it. reads counts the touch's Forgejo reads on the first pass:
// a store row needs none, a comment the comments, the noise label both.
func TestAClearedAlertKeepsATouchedCard(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		touch func(*testing.T, *alertRig, factoryd.Task)
		reads int
	}{
		"a human's comment": {func(t *testing.T, r *alertRig, task factoryd.Task) {
			req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/repos/%s/issues/%d/comments", r.fj.URL, demoRepo, task.IssueNumber),
				strings.NewReader(`{"body":"on it"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.SetBasicAuth(writer, "writer-pw")
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil || res.StatusCode != http.StatusCreated {
				t.Fatalf("the human's comment: %v, %v", res, err)
			}
			res.Body.Close()
		}, 1},
		"an intake row": {func(t *testing.T, r *alertRig, task factoryd.Task) {
			if _, err := r.pg.InsertIntakeEvent(ctx, factoryd.IntakeEvent{TaskID: task.ID, Kind: "issue_comment", Author: writer, CommentID: 5}); err != nil {
				t.Fatal(err)
			}
		}, 0},
		"the noise label": {func(_ *testing.T, r *alertRig, task factoryd.Task) {
			r.fj.Label(demoRepo, task.IssueNumber, writer, factoryd.LabelNoise, true)
		}, 2},
		"a park": {func(t *testing.T, r *alertRig, task factoryd.Task) {
			if _, err := r.pg.Record(ctx, factoryd.Event{Repository: demoRepo, TaskID: task.ID, Kind: factoryd.EventQuestionAnswered,
				Actor: writer, Detail: map[string]any{"answer": factoryd.AnswerPark}}); err != nil {
				t.Fatal(err)
			}
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r, task := clearedFaced(t)
			if _, err := r.pg.InsertIntakeEvent(ctx, factoryd.IntakeEvent{TaskID: task.ID, Kind: "issue_comment", Author: r.fj.BotUser, CommentID: 4}); err != nil {
				t.Fatal(err)
			}
			tt.touch(t, r, task)
			for pass := 1; pass <= 2; pass++ {
				from := len(r.fj.Requests())
				if err := r.alerts.CloseCleared(ctx); err != nil {
					t.Fatal(err)
				}
				row := clearedRow(t, r, "fp1")
				if row.Verdict != "" || row.Detail["touched"] != true || clearedTask(t, r, task.ID).Status != "waiting-human" ||
					len(clearedComments(r, task.IssueNumber)) != 1 || clearedState(r, task.IssueNumber) != "open" {
					t.Fatalf("pass %d: row %+v, task %s, comments %q, issue %s: want the row marked touched and nothing else changed",
						pass, row, clearedTask(t, r, task.ID).Status, clearedComments(r, task.IssueNumber), clearedState(r, task.IssueNumber))
				}
				reads := clearedCalls(r, from, http.MethodGet, "comments") + clearedCalls(r, from, http.MethodGet, "labels")
				if reads != tt.reads || clearedIssueCalls(r, from) != reads {
					t.Fatalf("pass %d read the issue %d times (%d calls), want %d reads and no other call", pass, reads, clearedIssueCalls(r, from), tt.reads)
				}
				tt.reads = 0
			}
		})
	}
}

// An agent card is no human card: the clear changes nothing of it.
func TestAClearedAlertLeavesAnAgentCard(t *testing.T) {
	r := newAlertRig(t, "cleared")
	clearedPost(t, r, sigAlert("firing", "fp1", "demo-staging", clearedFiredAt, clearedNever))
	clearedPost(t, r, sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	task := clearedTask(t, r, clearedRow(t, r, "fp1").TaskID)
	if task.Kind == "human" {
		t.Fatalf("task %+v should be an agent card", task)
	}
	from := len(r.fj.Requests())
	if err := r.alerts.CloseCleared(context.Background()); err != nil {
		t.Fatal(err)
	}
	if row := clearedRow(t, r, "fp1"); row.Verdict != "" || clearedTask(t, r, task.ID).Status != task.Status || clearedCalls(r, from, http.MethodPatch, "") != 0 {
		t.Fatalf("row %+v, task %s, %d closes: nothing should change", row, clearedTask(t, r, task.ID).Status, clearedCalls(r, from, http.MethodPatch, ""))
	}
}

// The close of the issue fails after the card closed and its row was
// judged: the intent row stays unconfirmed, and the heal, past two
// minutes, closes the issue without a second comment.
func TestAClearedAlertWhoseCloseFailsIsHealed(t *testing.T) {
	ctx := context.Background()
	r, task := clearedFaced(t)
	r.fj.FailTimes(fmt.Sprintf("PATCH /api/v1/repos/%s/issues/%d", demoRepo, task.IssueNumber), 1, http.StatusInternalServerError, `{"message":"boom"}`)
	if err := r.alerts.CloseCleared(ctx); err == nil {
		t.Fatal("CloseCleared = nil, want the failed close")
	}
	row := clearedRow(t, r, "fp1")
	if row.Verdict != factoryd.VerdictUnjudged || clearedTask(t, r, task.ID).Status != "closed" || clearedState(r, task.IssueNumber) != "open" ||
		clearedConfirmed(t, r, task.ID, task.IssueNumber) {
		t.Fatalf("row %+v, task %s, issue %s, confirmed %v: want judged, closed card, open issue, an unconfirmed row",
			row, clearedTask(t, r, task.ID).Status, clearedState(r, task.IssueNumber), clearedConfirmed(t, r, task.ID, task.IssueNumber))
	}
	if err := r.in.HealFactoryCloses(ctx); err != nil || clearedState(r, task.IssueNumber) != "open" {
		t.Fatalf("heal of a young row: %v, issue %s; want nothing", err, clearedState(r, task.IssueNumber))
	}
	res, err := r.pg.DB().ExecContext(ctx, `UPDATE intake_events SET created_at = now() - interval '3 minutes' WHERE task_id = $1 AND kind = $2`,
		task.ID, factoryd.IntakeFactoryClosed)
	if n, _ := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("the close is not recorded once: %v, %d rows", err, n)
	}
	if err := r.in.HealFactoryCloses(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"Resolved at " + clearedResolvedAt,
		"The alert cleared at " + clearedResolvedAt + ". Nobody touched the card, so it closes."}
	if got := clearedComments(r, task.IssueNumber); clearedState(r, task.IssueNumber) != "closed" || !slices.Equal(got, want) ||
		!clearedConfirmed(t, r, task.ID, task.IssueNumber) {
		t.Fatalf("issue %s, comments %q, confirmed %v; want closed, %q, confirmed", clearedState(r, task.IssueNumber), got, clearedConfirmed(t, r, task.ID, task.IssueNumber), want)
	}
}

// A judged alert leaves its card waiting: the store changes neither half.
func TestAClearedAlertAlreadyJudgedKeepsItsCard(t *testing.T) {
	ctx := context.Background()
	r, task := clearedFaced(t)
	row := clearedRow(t, r, "fp1")
	if err := r.pg.ResolveAlert(ctx, row.ID, factoryd.AlertSigNoz, factoryd.VerdictReal, writer, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.CloseClearedCard(ctx, row.ID, task.ID, "The alert cleared."); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if got := clearedTask(t, r, task.ID).Status; got != "waiting-human" {
		t.Fatalf("task %s, want waiting-human", got)
	}
	if err := r.alerts.CloseCleared(ctx); err != nil || clearedTask(t, r, task.ID).Status != "waiting-human" || clearedState(r, task.IssueNumber) != "open" {
		t.Fatalf("the pass: %v, task %s, issue %s; want the judged row's card kept", err, clearedTask(t, r, task.ID).Status, clearedState(r, task.IssueNumber))
	}
}

// Only a card that waits closes: a row whose card ended, a row whose card
// is gone, a row of an alert that never cleared and one that fired again
// keep everything as it is.
func TestAClearedAlertLeavesACardThatDoesNotWait(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]func(*testing.T) (*alertRig, factoryd.Task){
		"a final card": func(t *testing.T) (*alertRig, factoryd.Task) {
			r, task := clearedFaced(t)
			if _, err := r.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, task.ID); err != nil {
				t.Fatal(err)
			}
			return r, clearedTask(t, r, task.ID)
		},
		"a missing card": func(t *testing.T) (*alertRig, factoryd.Task) {
			r, task := clearedFaced(t)
			if _, err := r.pg.DB().ExecContext(ctx, `DELETE FROM tasks WHERE id = $1`, task.ID); err != nil {
				t.Fatal(err)
			}
			return r, task
		},
		"no resolved_at": func(t *testing.T) (*alertRig, factoryd.Task) {
			r := clearedHeld(t)
			return r, clearedTask(t, r, clearedRow(t, r, "fp1").TaskID)
		},
		"fired again": func(t *testing.T) (*alertRig, factoryd.Task) {
			r, task := clearedFaced(t)
			clearedPost(t, r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", clearedNever))
			return r, clearedTask(t, r, task.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, task := setup(t)
			before := len(clearedEvents(t, r, task.ID, factoryd.EventTaskEnded)) + len(clearedEvents(t, r, task.ID, factoryd.EventQuestionWithdrawn))
			from := len(r.fj.Requests())
			if err := r.alerts.CloseCleared(ctx); err != nil {
				t.Fatalf("CloseCleared = %v, want nil", err)
			}
			row := clearedRow(t, r, "fp1")
			after := len(clearedEvents(t, r, task.ID, factoryd.EventTaskEnded)) + len(clearedEvents(t, r, task.ID, factoryd.EventQuestionWithdrawn))
			if row.Verdict != "" || clearedIssueCalls(r, from) != 0 || after != before {
				t.Fatalf("row %+v, %d calls to the issues, %d new end rows: nothing should change", row, clearedIssueCalls(r, from), after-before)
			}
			if got, ok, err := r.pg.Task(ctx, task.ID); err != nil || ok && got.Status != task.Status {
				t.Fatalf("task %s (%v, %v), want %s", got.Status, ok, err, task.Status)
			}
		})
	}
}

// The held card of a cleared alert holds a live ask. The clear closes it and
// first withdraws the ask with the time it cleared, as a clock time on the day
// of the pass and with the date otherwise.
func TestAClearedAlertWithdrawsItsAsk(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour).Add(7*time.Hour + 30*time.Minute)
	old := time.Date(2026, 9, 28, 20, 40, 29, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		at     time.Time
		reason string
		layout string
	}{
		{"today", today, "the alert cleared at 07:30 UTC", factoryd.LayoutClock},
		{"another day", old, "the alert cleared at 28 Sep 20:40 UTC", factoryd.LayoutDay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := clearedHeld(t)
			clearedPost(t, r, sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, tc.at.Format(time.RFC3339)))
			id := clearedRow(t, r, "fp1").TaskID
			if c, _ := r.pg.NewestAskCase(context.Background(), id); c.ID == 0 {
				t.Fatalf("card %s holds no live ask before the clear", id)
			}
			if err := r.alerts.CloseCleared(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := clearedTask(t, r, id).Status; got != "closed" {
				t.Fatalf("card is %s, want closed", got)
			}
			clearedWithdrawn(t, r, id, tc.reason, factoryd.Moments{{At: tc.at, Layout: tc.layout}})
		})
	}
}
