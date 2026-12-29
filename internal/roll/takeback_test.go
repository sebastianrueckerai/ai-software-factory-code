package roll_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const tbWorks = "package a\n\nfunc A() int { return 1 }\n"

// tbRig is a grRig whose plan p is open, with card a (key api) merged into main,
// which it broke, and the repair card fix of that red main at work.
type tbRig struct{ *grRig }

func newTbRig(t *testing.T) *tbRig {
	t.Helper()
	g := &tbRig{newGrRig(t)}
	ctx := t.Context()
	if _, err := g.c.EnsureLabels(ctx, "sf", "repo", factoryd.BootLabels); err != nil {
		t.Fatal(err)
	}
	if err := g.c.EnsureFork(ctx, kernel.Repo{Owner: "sf", Name: "repo"}); err != nil {
		t.Fatal(err)
	}
	g.card("a", "a.go", tbWorks)
	g.exec(`UPDATE tasks SET status = 'merged', plan_key = 'api', objective = E'The API\n\nIt answers one.' WHERE id = 'a'`)
	g.file(kernel.Task{ID: "fix", Source: kernel.SourceMainFix, Status: "running"})
	return g
}

func (g *tbRig) exec(query string, args ...any) {
	g.t.Helper()
	if _, err := g.s.DB().ExecContext(g.t.Context(), query, args...); err != nil {
		g.t.Fatal(err)
	}
}

// file stores agent card c of sf/repo with an issue of its own, which depends on
// the cards on.
func (g *tbRig) file(c kernel.Task, on ...string) kernel.Task {
	g.t.Helper()
	c.Kind, c.Track, c.Repository, c.RiskClass, c.BudgetEUR, c.Objective = "agent", policy.TrackDirect, grRepo, "standard", 1, "o"
	c.IssueNumber = g.f.AddIssue(grRepo, g.f.BotUser, "card "+c.ID, "o").Number
	if err := g.s.CreateTask(g.t.Context(), c); err != nil {
		g.t.Fatal(err)
	}
	if err := g.s.AddTaskDeps(g.t.Context(), c.ID, on); err != nil {
		g.t.Fatal(err)
	}
	return c
}

// revertByTool takes card number off main as revert_card does: tried first, then
// landed on the branch of fix.
func (g *tbRig) revertByTool(number int64) {
	g.t.Helper()
	merge, err := g.r.AdmitCardRevert(g.t.Context(), "fix", number)
	if err != nil {
		g.t.Fatal(err)
	}
	head, err := g.r.LandCardRevert(g.t.Context(), g.task("fix"), merge)
	if err != nil || head != g.forkBranch("factory/fix") {
		g.t.Fatalf("landed %q, %v; want the head of the card's branch %q", head, err, g.forkBranch("factory/fix"))
	}
	g.mergeFix(g.f.BotUser+"/repo", "factory/fix")
}

// mergeFix merges branch of from as the pull request of fix and ends fix.
func (g *tbRig) mergeFix(from, branch string) {
	g.t.Helper()
	ctx := g.t.Context()
	pr := g.f.AddPull(grRepo, from, branch, "main", g.f.BotUser, "Repair main")
	if err := g.c.MergePullRequestAsBot(ctx, "sf", "repo", pr.Number, g.f.Branch(from, branch), forge.Attribution{}, "Repair main"); err != nil {
		g.t.Fatal(err)
	}
	if err := g.s.SetTaskPR(ctx, "fix", pr.Number); err != nil {
		g.t.Fatal(err)
	}
	if err := g.r.Finish(ctx, "fix", "done", "pull request merged"); err != nil {
		g.t.Fatal(err)
	}
	if got := g.task("fix"); got.Status != "merged" {
		g.t.Fatalf("the repair card ends %s, want merged", got.Status)
	}
}

func (g *tbRig) dependencies(id string) []string {
	g.t.Helper()
	deps, err := g.s.Dependencies(g.t.Context(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	var out []string
	for _, d := range deps {
		out = append(out, d.TaskID)
	}
	return out
}

// The repair card takes card a off main: a ends closed as reverted, not done,
// and its work is filed again in its place in the open plan. A card that has not
// started waits for the new card. One that works or is in review is held: its
// next session and its turn wait until the new card merged.
func TestARevertedCardIsFiledAgainAndTheCardsOnItWait(t *testing.T) {
	g := newTbRig(t)
	ctx := t.Context()
	g.file(kernel.Task{ID: "new", Source: kernel.SourcePlan, Parent: "p", PlanKey: "new", Status: "waiting-deps"}, "a")
	g.file(kernel.Task{ID: "works", Source: kernel.SourcePlan, Parent: "p", PlanKey: "works", Status: "running"}, "a")
	g.file(kernel.Task{ID: "review", Source: kernel.SourcePlan, Parent: "p", PlanKey: "review", Status: "in-review"}, "a")
	g.file(kernel.Task{ID: "other", Source: kernel.SourcePlan, Parent: "p", PlanKey: "other", Status: "running"})
	g.exec(`INSERT INTO sessions (id, task_id, created_at) VALUES ('s-works', 'works', now() - interval '1 hour')`)
	a := g.task("a")

	g.revertByTool(a.IssueNumber)

	if _, ok := g.f.File(grRepo, "main", "a.go"); ok {
		t.Fatal("main still holds a.go, want the work of a off it")
	}
	fix, again := g.task("fix"), g.task(plans.RefileID("a"))
	if a = g.task("a"); a.Status != "closed" || a.RevertedAt == nil || a.PlanKey != "" || !strings.HasPrefix(a.ClosingReason, "reverted by #"+itoa(fix.IssueNumber)) {
		t.Fatalf("a = %s, reverted %v, key %q, reason %q; want it closed, reverted by the repair card, its key given on", a.Status, a.RevertedAt, a.PlanKey, a.ClosingReason)
	}
	if again.Status != "queued" || again.Source != kernel.SourcePlan || again.Parent != "p" || again.PlanKey != "api" || again.IssueNumber == 0 || g.forkBranch("factory/"+again.ID) != "" {
		t.Fatalf("again = %+v, branch %q; want a queued card in a's place with no branch of a's", again, g.forkBranch("factory/"+again.ID))
	}
	for _, want := range []string{
		"The API\n\nCard #" + itoa(fix.IssueNumber) + " took the merged work of #" + itoa(a.IssueNumber) + " (pull request #" + itoa(a.PRNumber) + ") off main, because it broke main.",
		"`git diff " + a.MergeCommit + "^1 " + a.MergeCommit + "` shows the work as it was.",
		"It restores work of plan #" + itoa(g.planIssue) + " and has the place of #" + itoa(a.IssueNumber) + " there: the plan waits for it.",
		"\n\nIt answers one.",
	} {
		if !strings.Contains(again.Objective, want) {
			t.Errorf("objective %q lacks %q", again.Objective, want)
		}
	}
	for id, held := range map[string]bool{"new": false, "works": true, "review": true} {
		c := g.task(id)
		if got := g.dependencies(id); !slices.Equal(got, []string{again.ID}) || c.Held() != held || held && c.Hold.Release != again.ID {
			t.Errorf("%s waits on %v, hold %+v; want it on %s, held %v until that merged", id, got, c.Hold, again.ID, held)
		}
	}
	_, told := factoryd.BuiltOnReverted(a, again)
	if tl, _ := g.objs.Object("sessions/works/timeline.jsonl"); strings.Count(string(tl), told) != 1 || !strings.Contains(string(tl), `"from":"factoryd"`) {
		t.Errorf("the timeline of works %s, want one message for its next session: %q", tl, told)
	}
	if g.task("other").Held() {
		t.Error("a card that did not build on a is held")
	}

	if slot, err := g.r.AdmitResume(ctx, "works", time.Now()); err != nil || slot.Granted || g.task("works").Status != "queued" {
		t.Fatalf("the next session of works: %+v, %v, card %s; want it to wait", slot, err, g.task("works").Status)
	}
	if ahead, err := g.r.EnterQueue(ctx, "review"); err != nil || ahead != 1 || g.task("review").Gate != gateresults.GateMergeQueue {
		t.Fatalf("the turn of review: %d ahead, %v, gate %q; want it to wait", ahead, err, g.task("review").Gate)
	}
	g.exec(`UPDATE tasks SET status = 'merged', finished_at = now() WHERE id = $1`, again.ID)
	if ahead, err := g.r.EnterQueue(ctx, "review"); err != nil || ahead != 0 || g.task("review").Held() {
		t.Fatalf("after the work is back: %d ahead, %v, hold %+v; want its turn", ahead, err, g.task("review").Hold)
	}
	g.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id IN ('other', 'review')`) // their work slots go free
	if slot, err := g.r.AdmitResume(ctx, "works", time.Now()); err != nil || !slot.Granted {
		t.Fatalf("after the work is back: %+v, %v; want the next session of works", slot, err)
	}
}

// A card whose plan ended is filed again as a card of its own, whose text names
// the plan. The reverted card ended done before and stays so, marked reverted.
func TestTheRevertedCardOfAnEndedPlanIsFiledOutsideIt(t *testing.T) {
	g := newTbRig(t)
	g.exec(`UPDATE tasks SET status = 'done' WHERE id = 'a'`)
	if _, err := g.s.Record(t.Context(), kernel.Event{Repository: grRepo, TaskID: "p", IssueNumber: g.planIssue, Kind: kernel.EventPlanClosed,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	g.revertByTool(g.task("a").IssueNumber)
	a, again := g.task("a"), g.task(plans.RefileID("a"))
	if a.Status != "done" || a.RevertedAt == nil || a.PlanKey != "api" {
		t.Fatalf("a = %s, reverted %v, key %q; want it done, marked, its key kept", a.Status, a.RevertedAt, a.PlanKey)
	}
	if again.Source != kernel.SourceRework || again.Parent != "" || again.PlanKey != "" || again.Status != "queued" ||
		!strings.Contains(again.Objective, "It restores work of plan #"+itoa(g.planIssue)+", which ended before, so this card stands outside the plan.") {
		t.Fatalf("again = %+v; want a card of its own that names the plan", again)
	}
}

// A revert that conflicts with a later change is refused with the commit to
// revert, and nothing lands. The agent's own revert, which git's line in its
// message names, ends the card as the tool's does.
func TestARevertThatConflictsIsTheAgentsAndCountsTheSame(t *testing.T) {
	g := newTbRig(t)
	g.card("later", "a.go", "package a\n\nfunc A() int { return 2 }\n")
	a := g.task("a")
	_, err := g.r.AdmitCardRevert(t.Context(), "fix", a.IssueNumber)
	var no factoryd.ErrCardRevert
	if !errors.As(err, &no) || !strings.Contains(err.Error(), "stops at a conflict in commit "+a.MergeCommit) || !strings.Contains(err.Error(), "`git revert -m 1 "+a.MergeCommit+"`") {
		t.Fatalf("the ask = %v, want a refusal that names the commit to revert", err)
	}
	if got := g.forkBranch("factory/fix"); got != "" {
		t.Fatalf("the card's branch is at %s, want none pushed", got)
	}
	g.f.Commit(grRepo, "by-hand", "Revert the API\n\nThis reverts commit "+a.MergeCommit+", reversing\nchanges made to "+g.base+".", map[string]string{"a.go": "package a\n"})
	g.mergeFix(grRepo, "by-hand")
	if a, later := g.task("a"), g.task("later"); a.Status != "closed" || a.RevertedAt == nil || later.RevertedAt != nil {
		t.Fatalf("a = %s, reverted %v, later reverted %v; want a alone reverted", a.Status, a.RevertedAt, later.RevertedAt)
	}
	if again := g.task(plans.RefileID("a")); again.PlanKey != "api" {
		t.Fatalf("again = %+v, want it in a's place", again)
	}
}

// A revert that the branch took back again took nothing off main, and a fix
// forward ends no card.
func TestARepairThatRevertsNothingLeavesTheCard(t *testing.T) {
	for name, undo := range map[string]bool{"a fix forward": false, "a revert taken back": true} {
		t.Run(name, func(t *testing.T) {
			g := newTbRig(t)
			a := g.task("a")
			if undo {
				revert := g.f.Commit(grRepo, "by-hand", "Revert the API\n\nThis reverts commit "+a.MergeCommit+".", map[string]string{"a.go": "package a\n"})
				g.f.Commit(grRepo, "by-hand", "Take the API back\n\nThis reverts commit "+revert+".", map[string]string{"a.go": tbWorks})
			}
			g.f.Commit(grRepo, "by-hand", "Repair the API", map[string]string{"a_test.go": "package a\n"})
			g.mergeFix(grRepo, "by-hand")
			if a = g.task("a"); a.Status != "merged" || a.RevertedAt != nil {
				t.Fatalf("a = %s, reverted %v; want it merged", a.Status, a.RevertedAt)
			}
			if _, ok, err := g.s.Task(context.Background(), plans.RefileID("a")); err != nil || ok {
				t.Fatalf("a is filed again (%v), want nothing filed", err)
			}
		})
	}
}

// A number that names no merged card, and a card that is off main already, are
// refused with what fits.
func TestARevertNeedsACardThatIsOnMain(t *testing.T) {
	g := newTbRig(t)
	for name, tc := range map[string]struct {
		number int64
		change string
		want   string
	}{
		"no merged card": {g.task("fix").IssueNumber, `SELECT 1`, "no card of this project merged as #" + itoa(g.task("fix").IssueNumber) + ". Name the card or the pull request whose merge broke main"},
		"off main":       {g.task("a").PRNumber, `UPDATE tasks SET reverted_at = now() WHERE id = 'a'`, "is off main already, so something else keeps main red"},
	} {
		t.Run(name, func(t *testing.T) {
			g.exec(tc.change)
			_, err := g.r.AdmitCardRevert(t.Context(), "fix", tc.number)
			if !errors.As(err, new(factoryd.ErrCardRevert)) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the ask = %v, want %q", err, tc.want)
			}
		})
	}
}
