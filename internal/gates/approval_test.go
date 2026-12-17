package gates_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// g2Signals records the signals a decision sends to the task's workflow.
type g2Signals struct {
	factoryd.Workflows
	sent []string
	last activityio.TaskSignal
	err  error
}

func (w *g2Signals) Signal(_ context.Context, taskID, name string, sig activityio.TaskSignal) error {
	w.sent = append(w.sent, fmt.Sprintf("%s %s %s %d", taskID, name, sig.Author, sig.PR))
	w.last = sig
	return w.err
}

func g2Event(t *testing.T, r *rig, kind string, detail map[string]any) {
	t.Helper()
	if _, err := r.pg.Record(t.Context(), kernel.Event{TaskID: r.task, Repository: repoFull, Kind: kind, Detail: detail}); err != nil {
		t.Fatal(err)
	}
}

func g2Pushed(t *testing.T, r *rig) {
	g2Event(t, r, kernel.EventSessionPushed, map[string]any{"session": "s-2"})
}

func g2Review(t *testing.T, r *rig, head string, ran bool) {
	g2Event(t, r, kernel.EventModelReview, map[string]any{"commit": head, "reviewed": ran, "reason": "model review not run: gateway deadline"})
}

func g2Audit(t *testing.T, r *rig, head string, ran bool) {
	g2Event(t, r, kernel.EventGateAudit, map[string]any{"commit": head, "ran": ran, "reason": "gateway deadline"})
}

func g2OpenWithSpec(t *testing.T, r *rig, spec string) {
	t.Helper()
	if _, err := r.pg.OpenApproval(t.Context(), kernel.ApprovalRequest{Kind: "merge", TaskID: r.task, PRNumber: r.pr, Spec: json.RawMessage(spec)}); err != nil {
		t.Fatal(err)
	}
}

// g2AtVersion reads every pin as v.
func g2AtVersion(v policy.Version) factoryd.PolicyAt {
	return factoryd.PolicyAtPin(func() policy.Version { return v },
		func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil })
}

func TestTheConsolesApproveDecidesOnlyThePendingMergeRequestOfThatPullRequest(t *testing.T) {
	r := newRig(t, nil)
	wf := &g2Signals{}
	at := g2AtVersion(r.v)
	if err := factoryd.ApproveMerge(t.Context(), r.pg, at, wf, r.task, r.pr, "sebastian"); err == nil {
		t.Fatal("approved without a pending request")
	}
	g2OpenWithSpec(t, r, `{"head_sha":"c1"}`)
	g2Pushed(t, r)
	g2Review(t, r, "c1", true)
	g2Audit(t, r, "c1", true)
	if err := factoryd.ApproveMerge(t.Context(), r.pg, at, wf, r.task, r.pr+1, "sebastian"); err == nil {
		t.Fatal("approved another pull request")
	}
	if len(wf.sent) != 0 {
		t.Fatalf("signals = %v before any approval", wf.sent)
	}
	if err := factoryd.ApproveMerge(t.Context(), r.pg, at, wf, r.task, r.pr, "sebastian"); err != nil {
		t.Fatal(err)
	}
	if want := []string{fmt.Sprintf("t1 approved sebastian %d", r.pr)}; !slices.Equal(wf.sent, want) {
		t.Fatalf("signals = %v, want %v", wf.sent, want)
	}
	if a := g2Approval(t, r); a.Status != "approved" || a.DecidedBy != "sebastian" || a.DecisionNote != gateresults.ConsoleApproved {
		t.Fatalf("approval = %+v", a)
	}
	if err := factoryd.ApproveMerge(t.Context(), r.pg, at, wf, r.task, r.pr, "sebastian"); err == nil || len(wf.sent) != 1 {
		t.Fatalf("a second approve: %v, signals %v", err, wf.sent)
	}
}

func TestTheProjectAgentsApproveNeedsTheReviewAndTheAuditToHaveRun(t *testing.T) {
	const (
		noAudit  = "The audit did not run, so the project agent cannot approve this merge."
		noReview = "The review did not run, so the project agent cannot approve this merge."
		both     = "The review and the audit did not run, so the project agent cannot approve this merge."
	)
	skipAudit := func(t *testing.T, r *rig) {
		g2Event(t, r, metrics.EventStageSkipped, map[string]any{"stage": "audit", "reason": "the project does not switch the audit on"})
	}
	cases := []struct {
		name     string
		events   func(*testing.T, *rig)
		approver string
		refused  string
		note     string
	}{
		{"no rows, agent", func(t *testing.T, r *rig) { g2Pushed(t, r) }, kernel.ChatUser, both, ""},
		{"review failed, agent", func(t *testing.T, r *rig) { g2Pushed(t, r); g2Review(t, r, "c1", false); g2Audit(t, r, "c1", true) }, kernel.ChatUser, noReview, ""},
		{"a push reset the rows, agent", func(t *testing.T, r *rig) { g2Review(t, r, "c1", true); g2Audit(t, r, "c1", true); g2Pushed(t, r) }, kernel.ChatUser, both, ""},
		{"both ran, agent", func(t *testing.T, r *rig) { g2Pushed(t, r); g2Review(t, r, "c1", true); g2Audit(t, r, "c1", true) }, kernel.ChatUser, "", gateresults.ConsoleApproved},
		{"the audit is skipped, agent", func(t *testing.T, r *rig) { g2Pushed(t, r); skipAudit(t, r); g2Review(t, r, "c1", true) }, kernel.ChatUser, "", gateresults.ConsoleApproved},
		{"a skip before the push is void, agent", func(t *testing.T, r *rig) { skipAudit(t, r); g2Pushed(t, r); g2Review(t, r, "c1", true) }, kernel.ChatUser, noAudit, ""},
		{"no rows, human", func(t *testing.T, r *rig) { g2Pushed(t, r) }, "sebastian", "", gateresults.ConsoleApproved + "; the review and the audit did not run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil)
			g2OpenWithSpec(t, r, `{"head_sha":"c1"}`)
			c.events(t, r)
			wf := &g2Signals{}
			err := factoryd.ApproveMerge(t.Context(), r.pg, g2AtVersion(r.v), wf, r.task, r.pr, c.approver)
			a := g2Approval(t, r)
			if c.refused != "" {
				var u *gateresults.UnreviewedMergeError
				if !errors.As(err, &u) || err.Error() != c.refused {
					t.Fatalf("err = %v, want %q", err, c.refused)
				}
				if a.Status != "pending" || len(wf.sent) != 0 {
					t.Fatalf("approval %+v, signals %v: want pending, none", a, wf.sent)
				}
				return
			}
			if err != nil || a.Status != "approved" || a.DecisionNote != c.note || len(wf.sent) != 1 {
				t.Fatalf("err %v, approval %+v, signals %v, want note %q", err, a, wf.sent, c.note)
			}
		})
	}
}
