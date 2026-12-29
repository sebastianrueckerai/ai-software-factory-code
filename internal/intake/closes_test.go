package intake_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// eventsIssue files an issue on the code repository and answers its
// number.
func eventsIssue(r *rig) int64 {
	return r.fj.AddIssue(codeRepo, writer, "A card", "its work").Number
}

// eventsClose closes issue n as closer on the fake and delivers the
// webhook of that close.
func eventsClose(t *testing.T, r *rig, n int64, closer string) {
	t.Helper()
	r.fj.Close(codeRepo, n, closer)
	eventsDeliver(t, r, "issues", eventsIssueClosed(n, closer))
}

// eventsFactoryClosed records factoryd's own close of card id's issue n,
// with body.
func eventsFactoryClosed(t *testing.T, r *rig, id string, n int64, body string) {
	t.Helper()
	if _, err := r.pg.InsertIntakeEvent(context.Background(), kernel.IntakeEvent{TaskID: id, Kind: cases.IntakeFactoryClosed,
		Author: kernel.FactoryDecider, CommentID: n, Body: body}); err != nil {
		t.Fatal(err)
	}
}

// eventsSignalsOf are the rig's signals to card id.
func eventsSignalsOf(r *rig, id string) []string {
	return slices.DeleteFunc(eventsSignals(r), func(s string) bool { return !strings.HasPrefix(s, id+" ") })
}

// eventsDeletes are the rig's DELETE requests so far.
func eventsDeletes(r *rig) []string {
	var out []string
	for _, q := range r.fj.Requests() {
		if q.Method == "DELETE" {
			out = append(out, q.Path)
		}
	}
	return out
}

// Closing the issue ends or signals the card only from someone who
// writes, or from factoryd's bot where factoryd recorded the close; a
// trusted close of a failed card ends it closed and keeps its branch for
// the sweep, a live card's signals its workflow, a human card ends closed
// for its case's answer. The stored reason is the close answer, else the
// close record.
func TestClosingAnIssueEndsOrSignalsItsCard(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	for _, tc := range []struct {
		id, kind, status, closer, after string
		recorded, answered              bool
		reason                          string
		signals                         []string
	}{
		{id: "failed-writer", status: "failed", closer: writer, after: "closed", reason: "closed in Forgejo by sebastian"},
		{id: "failed-bot-recorded", status: "failed", closer: r.fj.BotUser, recorded: true, after: "closed", reason: "This card ended failed, so its issue closes."},
		{id: "failed-bot", status: "failed", closer: r.fj.BotUser, after: "failed"},
		{id: "failed-mallory", status: "failed", closer: "mallory", after: "failed"},
		{id: "done-writer", status: "done", closer: writer, after: "done", signals: []string{"done-writer issue_closed sebastian #0: "}},
		{id: "running-writer", status: "running", closer: writer, after: "running", signals: []string{"running-writer issue_closed sebastian #0: "}},
		{id: "review-writer", status: "in-review", closer: writer, after: "in-review", signals: []string{"review-writer issue_closed sebastian #0: "}},
		{id: "waiting-mallory", status: "waiting-human", closer: "mallory", after: "waiting-human"},
		{id: "waiting-reader", status: "waiting-human", closer: reader, after: "waiting-human"},
		{id: "waiting-bot-recorded", status: "waiting-human", closer: r.fj.BotUser, recorded: true, after: "waiting-human",
			signals: []string{"waiting-bot-recorded issue_closed factory-agent #0: "}},
		{id: "human-writer", kind: "human", status: "waiting-human", closer: writer, after: "closed", reason: "closed in Forgejo by sebastian"},
		{id: "human-answered", kind: "human", status: "waiting-human", closer: writer, answered: true, after: "closed", reason: "closed by sebastian: Done by hand."},
	} {
		n := eventsIssue(r)
		eventsCard(t, r, kernel.Task{ID: tc.id, Kind: tc.kind, Status: tc.status, IssueNumber: n})
		if tc.kind == "human" {
			if _, _, err := r.pg.OpenCase(ctx, cases.Case{TaskID: tc.id, Repository: codeRepo, Kind: casekinds.CaseHumanCard, StateKey: "ask",
				Status: cases.CaseOpen, Problem: "Do it by hand", Facts: map[string]any{"ends": "closed"}}); err != nil {
				t.Fatal(err)
			}
		}
		if tc.answered {
			if _, err := r.in.RecordCloseAnswer(ctx, tc.id, writer, "Done by hand. Twice."); err != nil {
				t.Fatal(err)
			}
		}
		if tc.recorded {
			eventsFactoryClosed(t, r, tc.id, n, "This card ended failed, so its issue closes.")
		}
		eventsClose(t, r, n, tc.closer)
		if got := eventsTask(t, r, tc.id); got.Status != tc.after || got.ClosingReason != tc.reason || !slices.Equal(eventsSignalsOf(r, tc.id), tc.signals) {
			t.Errorf("%s closed by %s: status %q for %q, signals %q; want %q for %q, %q",
				tc.id, tc.closer, got.Status, got.ClosingReason, eventsSignalsOf(r, tc.id), tc.after, tc.reason, tc.signals)
		}
	}
	if d := eventsDeletes(r); len(d) != 0 {
		t.Errorf("deletes %q, want the failed cards' branches kept for the sweep", d)
	}
}

// The factory's own close of a done plan leaves it done, except while the plan's stage has not landed: the
// close drops that work, so the plan ends closed and its stage's branch goes.
func TestTheFactorysCloseOfAPlanWhoseStageNeverLandedEndsIt(t *testing.T) {
	for want, stage := range map[string]bool{"done": false, "closed": true} {
		r := newRig(t)
		n := r.fj.AddIssue(codeRepo, writer, "the plan", "").Number
		if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "the-plan", Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: codeRepo, Source: kernel.SourceWebhook, IssueNumber: n}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pg.AddPlanRevision(t.Context(), "the-plan", []byte(`{"cards":[]}`), "sha-1"); err != nil {
			t.Fatal(err)
		}
		if stage {
			if _, err := r.pg.OpenStageBranch(t.Context(), codeRepo, "the-plan", "stage-the-plan-r1"); err != nil {
				t.Fatal(err)
			}
		}
		eventsFactoryClosed(t, r, "the-plan", n, "closed")
		eventsClose(t, r, n, r.fj.BotUser)
		if got := eventsTask(t, r, "the-plan"); got.Status != want {
			t.Errorf("a plan with an open stage %t ends %s, want %s", stage, got.Status, want)
		}
	}
}
