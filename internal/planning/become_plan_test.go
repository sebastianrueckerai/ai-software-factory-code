package planning_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// toplanSwitch is the check-in's switch ask.
var toplanSwitch = factoryd.PlanSwitch{Reason: "too big", Work: "split by the check-in"}

// toplanCard files card t: kind agent on the direct track, running, on
// repoFull's project (or repository when set), its issue labelled agent.
func (w *world) toplanCard(t kernel.Task) kernel.Task {
	w.t.Helper()
	if t.Repository == "" {
		t.Repository = repo
	}
	if t.Repository != repo && w.f.Issue(t.Repository, 1) == nil {
		w.f.AddRepo(t.Repository, map[string]string{"README.md": "hi\n"})
		w.f.Grant(t.Repository, w.f.BotUser, "write")
		w.f.Grant(t.Repository, "factory-projects", "write")
	}
	is := w.f.AddIssue(t.Repository, t.Author, "Too big", "Do it all.")
	w.f.Label(t.Repository, is.Number, "factory-projects", factoryd.LabelAgent, true)
	if t.Kind == "" {
		t.Kind = "agent"
	}
	t.IssueNumber, t.AuthorWriter, t.Priority = is.Number, true, 2
	if t.Objective == "" {
		t.Objective = "Too big\n\nDo it all."
	}
	return w.create(t)
}

// toplanBecome runs the BecomePlan activity for task id.
func (w *world) toplanBecome(id string, sw factoryd.PlanSwitch) factoryd.PlanSwitchResult {
	w.t.Helper()
	var res factoryd.PlanSwitchResult
	if err := w.activity(factoryd.ActivityBecomePlan, &res, id, sw); err != nil {
		w.t.Fatalf("BecomePlan: %v", err)
	}
	return res
}

// toplanUntouched fails unless task id is as it was: no to_plan step, its
// issue still labelled agent and not plan.
func (w *world) toplanUntouched(id string) {
	w.t.Helper()
	t := w.task(id)
	if t.Track == policy.TrackPlan {
		w.t.Errorf("card %s went plan-track", id)
	}
	if steps := w.planbSteps(id, "to_plan"); len(steps) != 0 {
		w.t.Errorf("to_plan steps %v, want none", steps)
	}
	if labels := w.f.Issue(t.Repository, t.IssueNumber).Labels; slicesContains(labels, factoryd.LabelPlan) || !slicesContains(labels, factoryd.LabelAgent) {
		w.t.Errorf("issue labels %v, want agent and no plan", labels)
	}
}

func slicesContains(xs []string, x string) bool {
	for _, s := range xs {
		if s == x {
			return true
		}
	}
	return false
}

// A card that may not turn plan-track is refused naming its state and the
// fitting action, and nothing moves: no track, no step, no label. The
// store refuses any agent track but direct and plan, so a track refusal
// names no card the store can hold.
func TestBecomePlanRefusesEveryCardThatCannotPlan(t *testing.T) {
	cases := []struct {
		name   string
		change func(*kernel.Task)
		set    func(*world, string)
		repo   string
		parent bool
		want   string
	}{
		{"a person's card", func(c *kernel.Task) { c.Kind = "human" }, nil, "", false,
			"Card #%d is a person's card, so its work cannot go back to the planner: file the work as an issue labelled plan."},
		{"a plan's child", func(c *kernel.Task) { c.Source, c.Parent, c.PlanKey = factoryd.SourcePlan, "t-plan", "api" }, nil, "", true,
			"Card #%d belongs to a plan, so its work cannot go back to the planner: revise the plan instead."},
		{"a plan card's successor", func(c *kernel.Task) { c.Source, c.Parent, c.PlanKey = factoryd.SourceSuccessor, "t-plan", "api" }, nil, "", true,
			"Card #%d carries plan #1's card api: its work goes back to plan #1's planner: replan plan #1."},
		{"an unbound card", func(c *kernel.Task) { c.Source = factoryd.SourceRoll }, nil, "", false,
			"Card #%d is a roll card, so its work cannot go back to the planner: let it finish or close it."},
		{"a merged card", nil, func(w *world, id string) {
			if _, err := w.pg.DB().Exec(`UPDATE tasks SET merge_commit = 'abc123' WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
		}, "", false,
			"Card #%d merged, so its work is on main: file a new card for what is still missing."},
		{"a card waiting on a human", func(c *kernel.Task) { c.Status = "waiting-human" }, nil, "", false,
			"Card #%d is waiting-human, so its work cannot go back to the planner: switch it while it is queued, waiting on its dependencies or running."},
		{"a project with no plan track", nil, nil, "demo-app/demo-app", false,
			"Card #%d's project follows no process with a plan track, so its work cannot go back to the planner: split the work into smaller cards."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			if tc.parent {
				w.planbCard(kernel.Task{ID: "t-plan", Status: "running", Track: policy.TrackPlan, Process: "spec", Author: "ana"})
			}
			card := kernel.Task{ID: "t1", Status: "running", Track: policy.TrackDirect, Source: "webhook", Author: "ana"}
			if tc.change != nil {
				tc.change(&card)
			}
			if tc.repo != "" {
				card.Repository = tc.repo
			}
			card = w.toplanCard(card)
			if tc.set != nil {
				tc.set(w, "t1")
			}
			got := w.toplanBecome("t1", toplanSwitch)
			if got.Switched || got.Refused == "" {
				t.Fatalf("BecomePlan = %+v, want refused", got)
			}
			want := fmt.Sprintf(tc.want, card.IssueNumber)
			if got.Refused != want {
				t.Fatalf("refusal %q, want %q", got.Refused, want)
			}
			w.toplanUntouched("t1")
		})
	}
}

// toplanMovesFirst is the store of a world whose card's row moves in
// another attempt's write just before the switch lands, as a write racing
// the switch would.
type toplanMovesFirst struct {
	*factoryd.PGStore
	// toClosed moves the row to closed instead of plan-track, as a close
	// racing the switch would.
	toClosed bool
}

func (s toplanMovesFirst) SwitchToPlan(ctx context.Context, id string, capabilities []string) (bool, error) {
	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET status = CASE WHEN $2 THEN 'closed' ELSE 'queued' END,
		finished_at = CASE WHEN $2 THEN now() ELSE finished_at END,
		track = CASE WHEN $2 THEN track ELSE 'plan' END WHERE id = $1`, id, s.toClosed); err != nil {
		return false, err
	}
	return s.PGStore.SwitchToPlan(ctx, id, capabilities)
}

// A row that moved on before the switch is judged by what it moved to: a
// card closed meanwhile is refused by its status, one an earlier attempt
// made plan-track is completed by this one.
func TestBecomePlanJudgesTheRowItFindsAfterARace(t *testing.T) {
	t.Run("closed meanwhile", func(t *testing.T) {
		w := newWorld(t)
		w.toplanCard(kernel.Task{ID: "t1", Status: "running", Track: policy.TrackDirect, Source: "webhook", Author: "ana"})
		r, err := factoryd.NewRunner(w.cfg, toplanMovesFirst{PGStore: w.pg, toClosed: true}, w.kubeC, w.fj, nil, w.objects, &factoryd.SupervisorModel{})
		if err != nil {
			t.Fatal(err)
		}
		w.runner = r
		got := w.toplanBecome("t1", toplanSwitch)
		want := "Card #1 is closed, so its work cannot go back to the planner: switch it while it is queued, waiting on its dependencies or running."
		if got.Switched || got.Refused != want {
			t.Fatalf("BecomePlan = %+v, want refused %q", got, want)
		}
	})
	t.Run("plan meanwhile", func(t *testing.T) {
		w := newWorld(t)
		card := w.toplanCard(kernel.Task{ID: "t1", Status: "running", Track: policy.TrackDirect, Source: "webhook", Author: "ana"})
		r, err := factoryd.NewRunner(w.cfg, toplanMovesFirst{PGStore: w.pg}, w.kubeC, w.fj, nil, w.objects, &factoryd.SupervisorModel{})
		if err != nil {
			t.Fatal(err)
		}
		w.runner = r
		if got := w.toplanBecome("t1", toplanSwitch); !got.Switched {
			t.Fatalf("BecomePlan = %+v, want switched", got)
		}
		if got := w.task(card.ID); got.Track != policy.TrackPlan {
			t.Fatalf("card on %s, want plan", got.Track)
		}
		if steps := w.planbSteps(card.ID, "to_plan"); len(steps) != 1 || steps[0]["reason"] != "too big" {
			t.Fatalf("to_plan steps %v, want one with the reason", steps)
		}
	})
}

// A running card with a commit past its base names the branch's head in
// the planner's block; a card sitting on its base says there is none.
func TestBecomePlanNamesTheBranchsHeadInThePlannersBlock(t *testing.T) {
	t.Run("a commit past the base", func(t *testing.T) {
		w := newWorld(t)
		card := w.toplanCard(kernel.Task{ID: "t1", Status: "running", Track: policy.TrackDirect, Source: "webhook", Author: "ana", SHA: "b0"})
		const fork = "factory-agent/linkshort"
		w.f.AddRepo(fork, map[string]string{"README.md": "hi\n"})
		w.f.Grant(fork, w.f.BotUser, "write")
		head := w.f.Commit(fork, "factory/t1", "the card's work", map[string]string{"x.go": "package x\n"})
		if got := w.toplanBecome(card.ID, toplanSwitch); !got.Switched {
			t.Fatalf("BecomePlan = %+v, want switched", got)
		}
		steps := w.planbSteps(card.ID, "to_plan")
		want := "Branch head: " + head + "\nsplit by the check-in\nReason for the switch: too big"
		if len(steps) != 1 || steps[0]["work_so_far"] != want {
			t.Fatalf("to_plan steps %v, want work so far %q", steps, want)
		}
	})
	t.Run("no commit past the base", func(t *testing.T) {
		w := newWorld(t)
		card := w.toplanCard(kernel.Task{ID: "t2", Status: "running", Track: policy.TrackDirect, Source: "webhook", Author: "ana", SHA: "b0"})
		if got := w.toplanBecome(card.ID, toplanSwitch); !got.Switched {
			t.Fatalf("BecomePlan = %+v, want switched", got)
		}
		steps := w.planbSteps(card.ID, "to_plan")
		if len(steps) != 1 || steps[0]["work_so_far"] != "No commit past the base.\nsplit by the check-in\nReason for the switch: too big" {
			t.Fatalf("to_plan steps %v", steps)
		}
	})
}

// A card with an open pull request turns plan-track: the pull request
// closes with the note, its merge approval is denied, it leaves the merge
// queue, the planner is funded, and the step names the pull request.
func TestBecomePlanClosesThePullRequestAndDeniesItsApproval(t *testing.T) {
	w := newWorld(t)
	w.f.Commit(repo, "factory/t1", "the card's work", map[string]string{"x.go": "package x\n"})
	pr := w.f.AddPull(repo, "", "factory/t1", "main", w.f.BotUser, "Too big")
	card := w.toplanCard(kernel.Task{ID: "t1", Status: "running", Track: policy.TrackDirect, Source: "webhook", Author: "ana", SHA: "b0", BudgetEUR: 1, PRNumber: pr.Number})
	if _, err := w.pg.DB().Exec(`INSERT INTO approval_requests (kind, task_id, project, pr_number, reason)
		VALUES ('merge', 't1', 'linkshort', $1, 'the card asked to merge')`, pr.Number); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.DB().Exec(`INSERT INTO merge_queue (project, task_id) VALUES ('linkshort', 't1')`); err != nil {
		t.Fatal(err)
	}
	if got := w.toplanBecome(card.ID, toplanSwitch); !got.Switched {
		t.Fatalf("BecomePlan = %+v, want switched", got)
	}
	if got := w.task(card.ID); got.Track != policy.TrackPlan || got.PRNumber != 0 {
		t.Fatalf("card %s with pull request %d, want plan and none", got.Track, got.PRNumber)
	}
	is := w.f.Issue(repo, pr.Number)
	if is.Pull == nil || is.State != "closed" {
		t.Fatalf("pull request %+v, want closed", is.Pull)
	}
	var status, by, note string
	if err := w.pg.DB().QueryRow(`SELECT status, decided_by, decision_note FROM approval_requests WHERE task_id = 't1'`).
		Scan(&status, &by, &note); err != nil {
		t.Fatal(err)
	}
	wantNote := "Card #" + itoa(card.IssueNumber) + " went back to the planner. Its branch stays."
	if status != "denied" || by != factoryd.FactoryDecider || note != wantNote {
		t.Fatalf("approval %q by %q with %q, want denied by %s with %q", status, by, note, factoryd.FactoryDecider, wantNote)
	}
	var n int
	if err := w.pg.DB().QueryRow(`SELECT count(*) FROM merge_queue WHERE task_id = 't1'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("merge queue rows %d (%v), want none", n, err)
	}
	steps := w.planbSteps(card.ID, "to_plan")
	if len(steps) != 1 || steps[0]["pr"] == nil {
		t.Fatalf("to_plan steps %v, want one naming the pull request", steps)
	}
	var funded int
	if err := w.pg.DB().QueryRow(`SELECT count(*) FROM events WHERE task_id = 't1' AND kind = 'card_funded'`).Scan(&funded); err != nil {
		t.Fatal(err)
	}
	if funded != 1 {
		t.Fatalf("card_funded events %d, want one for the planner's session", funded)
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// A card parked on an image leaves the park when it turns plan-track: no
// task dependency on the tool card, none on its issue.
func TestBecomePlanLeavesTheImageParkAndItsDependencies(t *testing.T) {
	w := newWorld(t)
	card := w.toplanCard(kernel.Task{ID: "t1", Status: "running", Track: policy.TrackDirect, Source: "webhook", Author: "ana"})
	w.toplanCard(kernel.Task{ID: "t-tool", Status: "running", Track: policy.TrackDirect, Source: "webhook", Author: "ana"})
	if _, err := w.pg.DB().Exec(`INSERT INTO image_parks (task, project, target, tool, tool_task)
		VALUES ('t1', 'linkshort', 'ffmpeg', 'ffmpeg', 't-tool')`); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.AddTaskDeps(context.Background(), "t1", []string{"t-tool"}); err != nil {
		t.Fatal(err)
	}
	w.f.Issue(repo, card.IssueNumber)
	if err := w.fj.SetIssueDependency(context.Background(), kernel.Repo{Owner: "linkshort", Name: "linkshort"}, card.IssueNumber, mustIssue(t, w, "t-tool"), false); err != nil {
		t.Fatal(err)
	}
	if got := w.toplanBecome(card.ID, toplanSwitch); !got.Switched {
		t.Fatalf("BecomePlan = %+v, want switched", got)
	}
	deps, err := w.pg.OpenDependencies(context.Background(), "t1")
	if err != nil || len(deps) != 0 {
		t.Fatalf("task dependencies %v (%v), want none", deps, err)
	}
	depsOn, err := w.fj.IssueDependencies(context.Background(), "linkshort", "linkshort", card.IssueNumber)
	if err != nil || len(depsOn) != 0 {
		t.Fatalf("issue dependencies %v (%v), want none", depsOn, err)
	}
}

// SupersedeApproval denies the card's pending merge approval with the
// reason, and only that.
func TestASupersededApprovalDeniesOnlyTheMergeApproval(t *testing.T) {
	w := newWorld(t)
	w.toplanCard(kernel.Task{ID: "t1", Status: "in-review", Track: policy.TrackDirect, Source: "webhook", Author: "ana"})
	for _, kind := range []string{"merge", "resource"} {
		if _, err := w.pg.DB().Exec(`INSERT INTO approval_requests (kind, task_id, project, pr_number, reason)
			VALUES ($1, 't1', 'linkshort', 0, 'asked')`, kind); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.runner.SupersedeApproval(context.Background(), "t1", "superseded: ana asked to send the card back to the planner"); err != nil {
		t.Fatal(err)
	}
	rows, err := w.pg.DB().Query(`SELECT kind, status, decided_by, decision_note FROM approval_requests WHERE task_id = 't1' ORDER BY kind`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, status, by, note string
		if err := rows.Scan(&kind, &status, &by, &note); err != nil {
			t.Fatal(err)
		}
		if kind == "merge" {
			if status != "denied" || by != factoryd.FactoryDecider || note != "superseded: ana asked to send the card back to the planner" {
				t.Fatalf("merge approval %q by %q with %q, want denied with the reason", status, by, note)
			}
		} else if status != "pending" {
			t.Fatalf("%s approval %q, want pending", kind, status)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// mustIssue is the issue number of task id in the world's repository.
func mustIssue(t *testing.T, w *world, id string) int64 {
	t.Helper()
	return w.task(id).IssueNumber
}
