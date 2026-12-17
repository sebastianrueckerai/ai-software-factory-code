package gates_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// g2Green makes the checks of the card's head green.
func g2Green(r *rig) { r.fj.AddStatus(repoFull, r.head, "ci", "success") }

// g2Merge runs the Merge activity on the card's head.
func g2Merge(t *testing.T, r *rig, approver string, met ...string) (gateresults.MergeResult, error) {
	t.Helper()
	return run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, approver, "", met)
}

func g2Merged(r *rig) bool { return r.fj.Issue(repoFull, r.pr).Pull.Merged }

// g2OpenApproval opens the card's merge approval request.
func g2OpenApproval(t *testing.T, r *rig) {
	t.Helper()
	if _, err := r.pg.OpenApproval(t.Context(), kernel.ApprovalRequest{Kind: "merge", TaskID: r.task, PRNumber: r.pr}); err != nil {
		t.Fatal(err)
	}
}

func g2Approval(t *testing.T, r *rig) kernel.ApprovalRequest {
	t.Helper()
	a, ok, err := r.pg.NewestApproval(t.Context(), r.task, "merge")
	if err != nil || !ok {
		t.Fatalf("approval = %+v, %v, %v", a, ok, err)
	}
	return a
}

func TestAMergeRefusedOnAMovedHeadVoidsTheApproval(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	g2OpenApproval(t, r)
	moved := r.fj.Commit(repoFull, "card", "the agent pushes again", map[string]string{"y.go": "package y\n"})
	res, err := g2Merge(t, r, "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || res.Conflict || res.RedHead || !res.MovedHead || !strings.Contains(res.Refusal, moved) {
		t.Fatalf("result = %+v, want a moved-head refusal naming %s", res, moved)
	}
	if got := r.comments(); len(got) != 1 || !strings.Contains(got[0], moved) {
		t.Fatalf("comments %q", got)
	}
	a := g2Approval(t, r)
	if a.Status != "denied" || a.DecidedBy != kernel.FactoryDecider || !strings.Contains(a.DecisionNote, "moved to "+moved) {
		t.Fatalf("approval = %+v, want the granted approval voided by the factory", a)
	}
	r.timelineStep("merge_moved_head")
}

func TestAMergeRefusesAHeadWhoseChecksAreNotGreen(t *testing.T) {
	for status, state := range map[string]string{"failure": "failure", "pending": "pending", "none": ""} {
		t.Run(status, func(t *testing.T) {
			r := newRig(t, nil)
			if status != "none" {
				r.fj.AddStatus(repoFull, r.head, "ci", status)
			}
			g2OpenApproval(t, r)
			from := time.Now()
			res, err := g2Merge(t, r, "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			line := "the checks are red on " + r.head + ": the merge waits for a green head"
			if res != (gateresults.MergeResult{Refusal: line, RedHead: true}) || g2Merged(r) {
				t.Fatalf("result %+v, merged %v; want the red head refused before any merge", res, g2Merged(r))
			}
			if a := g2Approval(t, r); a.Status != "pending" || a.DecisionNote != line {
				t.Fatalf("approval = %+v, want pending with the card line", a)
			}
			if got := r.comments(); !slices.Equal(got, []string{"The checks are red on " + r.head + ": the merge waits for a green head."}) {
				t.Fatalf("comments = %q", got)
			}
			step := r.timelineStep("merge_red_head")
			if step["commit"] != r.head || step["approver"] != "sebastian" || step["state"] != state {
				t.Fatalf("merge_red_head step = %v", step)
			}
			got, _, err := r.pg.Task(t.Context(), r.task)
			if err != nil || got.Gate != gateresults.GateApproval || got.GateSince.Before(from) {
				t.Fatalf("the card is in %q since %v (%v), want the approval gate since the refusal", got.Gate, got.GateSince, err)
			}
		})
	}
}

func TestARevertCardMergesUnlessItsFixForwardCardLanded(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fix     kernel.Task
		noPause bool
		refusal string
	}{
		{"fix merged", kernel.Task{Status: "merged", MergeCommit: "m9"}, false, "fix-forward card #40 (fix1)"},
		{"fix merging", kernel.Task{Status: "in-review", Gate: gateresults.GateMerge}, false, "fix-forward card #40 (fix1)"},
		{"fix closed", kernel.Task{Status: "closed"}, false, ""},
		{"the pause ended", kernel.Task{Status: "closed"}, true, "no pause of the merge queue names this revert"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, nil)
			g2Green(r)
			r.card(func(c *kernel.Task) { c.Source = kernel.SourceRevert })
			fix := tc.fix
			fix.ID, fix.Source, fix.Kind, fix.Track, fix.Repository, fix.IssueNumber, fix.Objective, fix.BudgetEUR = "fix1", kernel.SourceMainFix, "agent", "direct", repoFull, 40, "fix main", 5
			if err := r.pg.CreateTask(t.Context(), fix); err != nil {
				t.Fatal(err)
			}
			exec(t, r.pg, `UPDATE tasks SET status = $2, gate = $3, merge_commit = $4 WHERE id = $1`, fix.ID, fix.Status, fix.Gate, fix.MergeCommit)
			if !tc.noPause {
				p := factoryd.QueuePause{Project: repoFull, RunID: 58, SHA: "bad1bad", Since: time.Now().Add(-3 * time.Hour), FixTask: "fix1"}
				if ok, err := r.pg.PauseQueue(t.Context(), p); err != nil || !ok {
					t.Fatalf("pause = %v, %v", ok, err)
				}
				if err := r.pg.SetQueuePauseRevert(t.Context(), repoFull, r.task); err != nil {
					t.Fatal(err)
				}
			}
			res, err := g2Merge(t, r, "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if tc.refusal == "" {
				if !res.Merged || !g2Merged(r) {
					t.Fatalf("result %+v; want the revert merged", res)
				}
				return
			}
			if res.Merged || g2Merged(r) || !strings.Contains(res.Refusal, tc.refusal) {
				t.Fatalf("result %+v, merged %v; want a refusal naming %q and no merge", res, g2Merged(r), tc.refusal)
			}
		})
	}
}
