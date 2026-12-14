package gates_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func g2Auto(tree *policy.Tree) {
	p := tree.Projects["repo"]
	p.MergeRule = policy.MergeAuto
	tree.Projects["repo"] = p
}

// g2Green makes the checks of the card's head green.
func g2Green(r *rig) { r.fj.AddStatus(repoFull, r.head, "ci", "success") }

// g2Merge runs the Merge activity on the card's head.
func g2Merge(t *testing.T, r *rig, approver string, met ...string) (factoryd.MergeResult, error) {
	t.Helper()
	return run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, r.head, approver, "", met)
}

func g2Reviews(r *rig) []forgetest.Review { return r.fj.Issue(repoFull, r.pr).Pull.Reviews }

func g2Tokens(t *testing.T, r *rig, merge, gate string) {
	t.Helper()
	exec(t, r.pg, `UPDATE projects SET merge_token = $1, gate_token = $2 WHERE name = 'repo'`, merge, gate)
}

// g2Calls are the review and merge requests the forge got, by their token.
func g2Calls(r *rig) []string {
	var out []string
	for _, c := range r.fj.Calls("POST") {
		if strings.Contains(c, "/reviews ") || strings.Contains(c, "/merge ") {
			out = append(out, c)
		}
	}
	return out
}

func g2Merged(r *rig) bool { return r.fj.Issue(repoFull, r.pr).Pull.Merged }

func TestAWakesApprovalIsRefusedWithoutTheGate(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(*testing.T, *rig)
		refusal string
	}{
		"merge rule human": {func(t *testing.T, r *rig) {
			r.tree.Projects["repo"] = policy.ProjectConfig{Repository: repoFull, Objects: policy.ObjectsFactory}
			r.record()
		}, "the project's merge rule is human now: a human approves"},
		"no gate token": {func(t *testing.T, r *rig) { g2Tokens(t, r, "merge-tok", "") },
			"the factory holds no gate token for sf/repo: its project file names none, or its registration has not run"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, g2Auto)
			g2Green(r)
			tc.change(t, r)
			res, err := g2Merge(t, r, factoryd.ChatUser)
			if err != nil {
				t.Fatal(err)
			}
			if res.Merged || g2Merged(r) || len(g2Reviews(r)) != 0 || res.Refusal != tc.refusal {
				t.Fatalf("result %+v, merged %v, reviews %d; want refused with %q before any review or merge", res, g2Merged(r), len(g2Reviews(r)), tc.refusal)
			}
			want := "The merge of " + r.head + " after factory-chat's approval signal was refused: " + tc.refusal + "\n\n" +
				"The task keeps waiting: its approval request is decided, so the console has none to approve. " +
				"A human on main's merge whitelist merges this head here in Forgejo, or closes the card."
			if got := r.comments(); !slices.Equal(got, []string{want}) {
				t.Fatalf("comments %q, want %q", got, want)
			}
			r.timelineStep("merge_refused")
		})
	}
}

// g2OpenApproval opens the card's merge approval request.
func g2OpenApproval(t *testing.T, r *rig) {
	t.Helper()
	if _, err := r.pg.OpenApproval(t.Context(), factoryd.ApprovalRequest{Kind: "merge", TaskID: r.task, PRNumber: r.pr}); err != nil {
		t.Fatal(err)
	}
}

func g2Approval(t *testing.T, r *rig) factoryd.ApprovalRequest {
	t.Helper()
	a, ok, err := r.pg.NewestApproval(t.Context(), r.task, "merge")
	if err != nil || !ok {
		t.Fatalf("approval = %+v, %v, %v", a, ok, err)
	}
	return a
}

func g2MergeURL(r *rig) string {
	return r.fj.URL + "/api/v1/repos/" + repoFull + "/pulls/" + fmt.Sprint(r.pr) + "/merge"
}

// g2HumanMerge merges the pull request over the API as factory-merge, as a human with the right would.
func g2HumanMerge(t *testing.T, r *rig) {
	t.Helper()
	body := `{"Do":"merge","head_commit_id":"` + r.head + `"}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, g2MergeURL(r), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token merge-tok")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("merge status %d", resp.StatusCode)
	}
}

func TestAMergeForgejoRefusesLeavesTheApprovalPendingAndTheCardWaitingForAnother(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	g2OpenApproval(t, r)
	r.fj.FailTimes("POST /api/v1/repos/sf/repo/pulls/{n}/merge", 1, http.StatusMethodNotAllowed, `{"message":"not today"}`)
	from := time.Now()
	res, err := g2Merge(t, r, "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || res.Conflict || !strings.Contains(res.Refusal, "status 405") || !strings.Contains(res.Refusal, "not today") {
		t.Fatalf("result = %+v", res)
	}
	wantComment := "The merge of " + r.head + " after sebastian's approval signal was refused: " + res.Refusal + "\n\n" +
		"The task keeps waiting: its approval request is decided, so the console has none to approve. " +
		"A human on main's merge whitelist merges this head here in Forgejo, or closes the card."
	if got := r.comments(); !slices.Equal(got, []string{wantComment}) {
		t.Fatalf("comments %q, want %q", got, wantComment)
	}
	a := g2Approval(t, r)
	if a.Status != "pending" || a.DecisionNote != "waiting: Forgejo refused the merge after sebastian's approval: "+res.Refusal {
		t.Fatalf("approval = %+v", a)
	}
	step := r.timelineStep("merge_refused")
	if step["refusal"] != res.Refusal || step["approver"] != "sebastian" || step["commit"] != r.head {
		t.Fatalf("merge_refused step = %v", step)
	}
	got, _, err := r.pg.Task(t.Context(), r.task)
	if err != nil || got.Gate != factoryd.GateApproval || got.GateSince.Before(from) {
		t.Fatalf("the card is in %q since %v (%v), want the approval gate since the refusal", got.Gate, got.GateSince, err)
	}
}

func TestAMergeOfAPullRequestMergedMeanwhileAnswersMergedWithoutAnotherRefusal(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	r.fj.FailTimes("POST /api/v1/repos/sf/repo/pulls/{n}/merge", 1, http.StatusMethodNotAllowed, `{"message":"not today"}`)
	if res, err := g2Merge(t, r, "sebastian"); err != nil || res.Merged {
		t.Fatalf("first result = %+v, %v", res, err)
	}
	g2HumanMerge(t, r)
	res, err := g2Merge(t, r, "sebastian")
	if err != nil || !res.Merged {
		t.Fatalf("result on a merged pull request = %+v, %v", res, err)
	}
	var refusals int
	for _, c := range r.comments() {
		if strings.Contains(c, "was refused") {
			refusals++
		}
	}
	if refusals != 1 {
		t.Fatalf("comments %q, want the first refusal alone", r.comments())
	}
}

func TestAMergeRefusedForAConflictGoesBackToTheAgent(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	g2OpenApproval(t, r)
	r.fj.Commit(repoFull, "main", "main rewrites x", map[string]string{"x.go": "package other\n"})
	r.fj.Fail("POST /api/v1/repos/sf/repo/pulls/{n}/merge", http.StatusMethodNotAllowed, `{"message":"conflict"}`)
	res, err := g2Merge(t, r, "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || !res.Conflict || res.MovedHead || !strings.Contains(res.Refusal, "status 405") {
		t.Fatalf("result = %+v", res)
	}
	got := r.comments()
	if len(got) != 1 || !strings.Contains(got[0], "no longer merges into main") || !strings.Contains(got[0], "goes back to the agent") {
		t.Fatalf("comments %q", got)
	}
	r.timelineStep("merge_conflict")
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
	if a.Status != "denied" || a.DecidedBy != factoryd.FactoryDecider || !strings.Contains(a.DecisionNote, "moved to "+moved) {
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
			if res != (factoryd.MergeResult{Refusal: line, RedHead: true}) || g2Merged(r) {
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
			if err != nil || got.Gate != factoryd.GateApproval || got.GateSince.Before(from) {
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
		{"fix merging", kernel.Task{Status: "in-review", Gate: factoryd.GateMerge}, false, "fix-forward card #40 (fix1)"},
		{"fix closed", kernel.Task{Status: "closed"}, false, ""},
		{"the pause ended", kernel.Task{Status: "closed"}, true, "no pause of the merge queue names this revert"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, nil)
			g2Green(r)
			r.card(func(c *kernel.Task) { c.Source = factoryd.SourceRevert })
			fix := tc.fix
			fix.ID, fix.Source, fix.Kind, fix.Track, fix.Repository, fix.IssueNumber, fix.Objective, fix.BudgetEUR = "fix1", factoryd.SourceMainFix, "agent", "direct", repoFull, 40, "fix main", 5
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

// g2Green2 makes commit green.
func g2Green2(t *testing.T, r *rig, commit string) {
	t.Helper()
	r.fj.AddStatus(repoFull, commit, "ci", "success")
}

// g2MergeAs merges the pull request over the API as user with token.
func g2MergeAs(t *testing.T, r *rig, user, token, head string) {
	t.Helper()
	body := `{"Do":"merge","head_commit_id":"` + head + `"}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, g2MergeURL(r), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("merge as %s: status %d", user, resp.StatusCode)
	}
}

// g2Do runs an activity that answers only an error.
func g2Do(t *testing.T, r *rig, name string, args ...any) error {
	t.Helper()
	_, err := r.activity(t.Context(), name, args...)
	return err
}

func TestReportMergeFailureTellsThePullRequestAndKeepsTheApproval(t *testing.T) {
	r := newRig(t, nil)
	g2OpenApproval(t, r)
	since := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	if err := r.pg.SetGate(t.Context(), r.task, factoryd.GateMerge, since); err != nil {
		t.Fatal(err)
	}
	a := g2Approval(t, r)
	if err := r.pg.DecideApproval(t.Context(), a.ID, "merge", "approved", "sebastian", factoryd.ConsoleApproved); err != nil {
		t.Fatal(err)
	}
	if err := g2Do(t, r, factoryd.ActivityReportMergeFailure, r.task, r.pr, r.head, "sebastian", "forgejo: not found"); err != nil {
		t.Fatal(err)
	}
	a = g2Approval(t, r)
	if a.Status != "pending" || a.DecidedBy != "" ||
		a.DecisionNote != "waiting: the merge after sebastian's approval failed and is retried: forgejo: not found" {
		t.Fatalf("approval = %+v", a)
	}
	got := r.comments()
	if len(got) != 1 || !strings.Contains(got[0], "failed: forgejo: not found") || !strings.Contains(got[0], "The approval stands") {
		t.Fatalf("comments = %q", got)
	}
	if started, _ := r.timelineStep("merge_failed")["started"].(string); started != "2026-09-28T10:00:00Z" {
		t.Fatalf("merge_failed started = %q, want the merge gate's start", started)
	}
}
