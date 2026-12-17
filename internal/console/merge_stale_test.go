package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// A card the newest revision drops cannot merge (piece 10): its merge
// request answers 409 naming the revision and the card. A started card a
// revision keeps verbatim approves as before (Review Focus 3).
func TestStaleCardMergeApprovalRefuses(t *testing.T) {
	r := newRig(t)
	both, _ := json.Marshal(plans.Plan{Summary: "The shortener", Cards: []plans.PlanCard{
		{Key: "foundation", Role: "foundation", Title: "Foundation"},
		{Key: "links-api", Role: "feature", Title: "Links API"},
	}})
	foundation, _ := json.Marshal(plans.Plan{Summary: "The shortener, foundation only", Cards: []plans.PlanCard{
		{Key: "foundation", Role: "foundation", Title: "Foundation"},
	}})
	kept, _ := json.Marshal(plans.Plan{Summary: "The shortener, again", Cards: []plans.PlanCard{
		{Key: "foundation", Role: "foundation", Title: "Foundation"},
		{Key: "links-api", Role: "feature", Title: "Links API"},
	}})
	r.replaceCards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Process: "spec", Objective: "Shortener",
			Repository: "sf/code", IssueNumber: 3}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-card", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 9,
			Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "links-api", PlanRevision: 1, PRNumber: 9}})
	r.plan(t, "t-plan", both, "sha-1")
	r.plan(t, "t-plan", foundation, "sha-2")
	r.request(t, kernel.ApprovalRequest{ID: 31, Kind: kernel.ApprovalMerge, TaskID: "t-card",
		Project: "sf/code", PRNumber: 9, Status: "pending", Spec: json.RawMessage(`{"head_sha":"b7e04c19d2a3"}`)})
	var merged []string
	r.c.cfg.ApproveMerge = func(_ context.Context, id string, pr int64, by string) error {
		merged = append(merged, fmt.Sprintf("%s pr %d by %s", id, pr, by))
		return nil
	}
	ck, s := r.loggedIn(t)
	rec := r.do(post("/tasks/t-card/resolve", r.askForm(t, s.csrf, 31, cases.ActApproveMerge)), ck)
	want := "The plan's revision 2 drops the card links-api, so it cannot merge, and “Send it back” is its answer."
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("a dropped card's approve = %d %q", rec.Code, rec.Body.String())
	}
	if len(merged) != 0 {
		t.Fatalf("the merge was signalled: %q", merged)
	}

	// revision 2 keeps the card verbatim: the approve goes through
	r.rewritePlan(t, "t-plan", 2, kept)
	rec = r.do(post("/tasks/t-card/resolve", r.askForm(t, s.csrf, 31, cases.ActApproveMerge)), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("a kept card's approve = %d %q", rec.Code, rec.Body.String())
	}
	if fmt.Sprint(merged) != "[t-card pr 9 by sebastian]" {
		t.Fatalf("merges = %q", merged)
	}

	// a revision that cannot be read refuses, and names what to do
	r.rewritePlan(t, "t-plan", 1, json.RawMessage(`{"cards":"none"}`))
	rec = r.do(post("/tasks/t-card/resolve", r.askForm(t, s.csrf, 31, cases.ActApproveMerge)), ck)
	if want := "The plan's revisions could not be read. Press the answer again, and if it fails again, send the plan back to the planner."; rec.Code != http.StatusInternalServerError ||
		!strings.Contains(rec.Body.String(), want) {
		t.Fatalf("an unreadable revision's approve = %d %q", rec.Code, rec.Body.String())
	}
	if len(merged) != 1 {
		t.Fatalf("merges = %q, want the one before", merged)
	}
}
