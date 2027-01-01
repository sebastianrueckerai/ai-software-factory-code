package workflow_test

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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The end is stored once and the cleanups follow: the issue closes with
// the card, and a second Finish answers clean.
func TestFinishStoresTheEndAndClosesTheIssue(t *testing.T) {
	g := newCardWorld(t, nil)
	g.runAct(stepnames.ActivityFinish, cardID, "done", "pull request merged")
	if status := cardStatus(t, g); status != "done" {
		t.Fatalf("status = %q, want done", status)
	}
	issue := g.fj.Issue("sf/app", 1)
	if issue == nil || issue.State != "closed" {
		t.Fatalf("issue = %v, want it closed with the card", issue)
	}
	// the end is idempotent: the second run answers clean
	g.runAct(stepnames.ActivityFinish, cardID, "done", "pull request merged")
}

// A failed update card has no retry, so its issue closes with it, with the
// reason said once. Another failed card's issue stays open for its retry.
func TestAFailedUpdateCardClosesItsIssue(t *testing.T) {
	for source, state := range map[string]string{kernel.SourceBump: "closed", kernel.SourceWebhook: "open"} {
		t.Run(source, func(t *testing.T) {
			g := newCardWorld(t, func(task *kernel.Task) { task.Source = source })
			g.runAct(stepnames.ActivityFinish, cardID, "failed", "the store lacks go1.26.11")
			is := g.fj.Issue("sf/app", 1)
			if status := cardStatus(t, g); status != "failed" || is.State != state || len(is.Comments) != 1 {
				t.Errorf("card %s, issue %s with %d comments; want failed, %s and the reason once", status, is.State, len(is.Comments), state)
			}
		})
	}
}

// A human closed the roll's pull request, or the roll gave up and closes it
// itself: either end cancels the checks that still run on it.
func TestTheEndOfARollCancelsItsPullRequestsChecks(t *testing.T) {
	for final, state := range map[string]string{"closed": "closed", "failed": "open"} {
		t.Run(final, func(t *testing.T) {
			g := newCardWorld(t, func(task *kernel.Task) { task.Source = kernel.SourceRoll })
			g.fj.AddUser("factory-projects", "pw")
			g.fj.AddToken("projects-tok", "factory-projects")
			g.fj.Grant("sf/app", "factory-projects", "write")
			g.f.ProjectsToken = "projects-tok"
			head := g.fj.Commit("sf/app", "roll", "roll", map[string]string{"a.go": "package a\n"})
			pr := g.fj.AddPull("sf/app", "sf/app", "roll", "main", "factory-agent", "the roll")
			pr.State = state
			if _, err := g.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET pr_number = $2 WHERE id = $1`, cardID, pr.Number); err != nil {
				t.Fatal(err)
			}
			run := g.fj.AddRun("sf/app", forgetest.Run{Event: "pull_request", CommitSHA: head, EventPayload: fmt.Sprintf(`{"number":%d}`, pr.Number), Status: "running"})
			g.runAct(stepnames.ActivityFinish, cardID, final, "the roll ended")
			if pr.State != "closed" || run.Status != "cancelled" || run.Cancels != 1 {
				t.Errorf("pull request %s, run %s after %d cancels; want closed and cancelled by one", pr.State, run.Status, run.Cancels)
			}
		})
	}
}

// Under a project's chain a card whose pull request merged ends merged, not done: it stands
// with its merge commit and no end stored, until a green run covers the merge.
func TestACardMergedUnderAChainEndsMergedAndNotDone(t *testing.T) {
	g := &workflowWorld{world: newWorld(t, func(tr *policy.Tree) {
		p := tr.Projects["app"]
		p.Chain.Mode = policy.ChainModeRun
		tr.Projects["app"] = p
	}), start: time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)}
	g.fj.AddRepo("sf/app", map[string]string{"README.md": "# app\n"}).Collaborators[g.fj.BotUser] = "write"
	g.fj.AddIssue("sf/app", "poster", "the card's title", "the card's body", "agent")
	g.fj.Commit("sf/app", "card", "the work", map[string]string{"a.go": "package a\n"})
	pr := g.fj.AddPull("sf/app", "sf/app", "card", "main", "factory-agent", "the card")
	pr.Pull.Merged, pr.Pull.MergeCommit, pr.Pull.MergedBy = true, "m7", "factory-merge"
	g.task(kernel.Task{ID: cardID, Kind: "agent", Repository: "sf/app", IssueNumber: 1, Source: "webhook", Status: "in-review",
		Track: policy.TrackDirect, BudgetEUR: 5, PRNumber: pr.Number, CreatedAt: g.start})
	g.runAct(stepnames.ActivityFinish, cardID, "done", "pull request merged by factory-merge")
	task, _, err := g.pg.Task(t.Context(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "merged" || task.MergeCommit != "m7" {
		t.Fatalf("status %q, merge commit %q; want merged at m7", task.Status, task.MergeCommit)
	}
	if ends, err := g.pg.TaskEventsOfKind(t.Context(), cardID, kernel.EventTaskEnded, 5); err != nil || len(ends) != 0 {
		t.Fatalf("task_ended = %v, %v; want none until the chain covers the merge", ends, err)
	}
}

func cardStatus(t *testing.T, g *workflowWorld) string {
	t.Helper()
	task, _, err := g.pg.Task(t.Context(), cardID)
	if err != nil {
		t.Fatal(err)
	}
	return task.Status
}

// The faults that a later review round found in code an earlier round had
// read hold no merge: the end of the merged card files one direct card
// that lists each once, and a second Finish files no other. A first
// round's follow-ups file nothing, and neither does a card that did not
// merge. A project with no direct track takes no card, and a card of late
// findings files no second one, nor does a canary card. An issue that a cut filing left is taken on,
// and the merged card ends though Forgejo refuses the issue.
func TestAMergedCardFilesItsLateFindings(t *testing.T) {
	const late1, late2 = "internal/a.go: a bare id is swallowed", "internal/b.go: the error names no line"
	first := `{"step":"model_review","round":1,"follow_ups":["internal/a.go: rename x"]}` + "\n"
	rounds := first + `{"step":"model_review","round":2,"since":"80ccc3e","follow_ups":["` + late1 + `"]}` + "\n" +
		`{"step":"model_review","round":3,"since":"f24a4bf","follow_ups":["` + late1 + `","` + late2 + `"]}` + "\n"
	for _, tc := range []struct {
		name, timeline, final, process string
		merged                         bool
		want                           []string
	}{
		{"later rounds, merged", rounds, "done", "maintenance", true, []string{late1, late2}},
		{"a first round alone", first, "done", "maintenance", true, nil},
		{"not merged", rounds, "closed", "maintenance", false, nil},
		{"a project with no direct track", rounds, "done", "", true, nil},
		{"a card of late findings itself", `{"step":"late_findings","of":"t0"}` + "\n" + rounds, "done", "maintenance", true, nil},
		{"a canary card", rounds, "done", "maintenance", true, nil},
		{"an issue a cut filing left", rounds, "done", "maintenance", true, []string{late1, late2}},
		{"an issue Forgejo refuses", rounds, "done", "maintenance", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &workflowWorld{world: newWorld(t, func(tr *policy.Tree) {
				p := tr.Projects["app"]
				if tc.process != "" {
					p.Agents, p.Process = policy.AgentsCoder, tc.process
				}
				tr.Projects["app"] = p
			}), start: time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)}
			g.fj.AddRepo("sf/app", map[string]string{"README.md": "# app\n"}).Collaborators[g.fj.BotUser] = "write"
			g.fj.AddIssue("sf/app", "poster", "the card's title", "the card's body", "agent", "bug")
			g.fj.Commit("sf/app", "card", "the work", map[string]string{"a.go": "package a\n"})
			pr := g.fj.AddPull("sf/app", "sf/app", "card", "main", "factory-agent", "the card")
			if tc.merged {
				pr.Pull.Merged, pr.Pull.MergeCommit, pr.Pull.MergedBy = true, "m7", "factory-merge"
			}
			source := "webhook"
			if tc.name == "a canary card" {
				source = kernel.SourceCanary
			}
			g.task(kernel.Task{ID: cardID, Kind: "agent", Repository: "sf/app", IssueNumber: 1, Source: source, Status: "in-review",
				Track: policy.TrackDirect, BudgetEUR: 5, PRNumber: pr.Number, CreatedAt: g.start})
			if err := g.objects.Put(t.Context(), "sessions/"+cardID+"/timeline.jsonl", []byte(tc.timeline)); err != nil {
				t.Fatal(err)
			}
			// printf 'late findings t1900' | sha256sum
			const lateID = "t-015bc9f29f90"
			left := int64(0)
			switch tc.name {
			case "an issue a cut filing left":
				left = g.fj.AddIssue("sf/app", g.fj.BotUser, "Fix the faults that a later review of #2 found", "## Findings\n\n- "+late1+"\n- "+late2+"\n\n<!-- factoryd card "+lateID+" -->").Number
			case "an issue Forgejo refuses":
				g.fj.Fail("POST /api/v1/repos/sf/app/issues", http.StatusForbidden, `{"message":"no right to file"}`)
			}
			g.runAct(stepnames.ActivityFinish, cardID, tc.final, "the end")
			g.runAct(stepnames.ActivityFinish, cardID, tc.final, "the end")
			end := tc.final
			if tc.merged {
				end = "merged" // it waits for its chain
			}
			if got := cardStatus(t, g); got != end {
				t.Fatalf("the card ends %s, want %s", got, end)
			}
			var filed []kernel.Task
			rows, err := g.pg.DB().QueryContext(t.Context(), `SELECT id FROM tasks WHERE source = $1`, kernel.SourceRework)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				k, _, err := g.pg.Task(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				filed = append(filed, k)
			}
			if tc.want == nil {
				if len(filed) != 0 {
					t.Fatalf("filed %+v, want none", filed)
				}
				return
			}
			if len(filed) != 1 || filed[0].Track != policy.TrackDirect || filed[0].Kind != "agent" || filed[0].Parent != "" {
				t.Fatalf("filed %+v, want one direct agent card of its own", filed)
			}
			// the merge pulls the queue too, and these starts admit no card
			if !slices.Equal(slices.Compact(g.starts.started), []string{filed[0].ID}) {
				t.Errorf("started %v, want the filed card alone", g.starts.started)
			}
			if left != 0 && filed[0].IssueNumber != left {
				t.Errorf("the card is on #%d, want #%d, which the cut filing left", filed[0].IssueNumber, left)
			}
			if tl, err := g.objects.Get(t.Context(), "sessions/"+filed[0].ID+"/timeline.jsonl"); err != nil || !strings.Contains(string(tl), `"step":"late_findings"`) {
				t.Errorf("the filed card's timeline %s, %v; want it named a card of late findings", tl, err)
			}
			issue := g.fj.Issue("sf/app", filed[0].IssueNumber)
			if want := "Fix the faults that a later review of #2 found"; issue.Title != want {
				t.Errorf("title %q, want %q", issue.Title, want)
			}
			if want := "<!-- factoryd card " + lateID + " -->"; filed[0].ID != lateID || !strings.HasSuffix(issue.Body, want) {
				t.Errorf("body\n%s\nlacks the marker %s", issue.Body, want)
			}
			if _, err := g.f.EnsureLabels(t.Context(), "sf", "app", factoryd.ProjectIssueLabels(policy.Tracks{})); err != nil {
				t.Fatal(err)
			}
			next := activityio.SuccessorID(filed[0].ID)
			g.runAct(stepnames.ActivitySuccessor, activityio.SuccessorInput{TaskID: filed[0].ID})
			if tl, err := g.objects.Get(t.Context(), "sessions/"+next+"/timeline.jsonl"); err != nil || !strings.Contains(string(tl), `"step":"late_findings"`) {
				t.Errorf("the successor's timeline %s, %v; want it named a card of late findings", tl, err)
			}
			if want := "## Findings\n\n- " + strings.Join(tc.want, "\n- ") + "\n"; !strings.Contains(issue.Body+"\n", want) {
				t.Errorf("body\n%s\nlacks\n%s", issue.Body, want)
			}
		})
	}
}
