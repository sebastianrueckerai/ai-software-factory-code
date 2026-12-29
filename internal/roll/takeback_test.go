package roll_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
// the plan, and the cards that built on it wait for that card. The reverted card
// ended done before and stays so, marked reverted.
func TestTheRevertedCardOfAnEndedPlanIsFiledOutsideIt(t *testing.T) {
	g := newTbRig(t)
	g.exec(`UPDATE tasks SET status = 'done' WHERE id = 'a'`)
	g.file(kernel.Task{ID: "works", Source: kernel.SourceWebhook, Status: "running"}, "a")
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
	if c := g.task("works"); !slices.Equal(g.dependencies("works"), []string{again.ID}) || !c.Held() || c.Hold.Release != again.ID {
		t.Fatalf("works waits on %v, hold %+v; want it on %s and held until that merged", g.dependencies("works"), c.Hold, again.ID)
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
		"a merge main does not hold": {g.task("a").IssueNumber, `UPDATE tasks SET merge_commit = '` + strings.Repeat("ab", 20) + `' WHERE id = 'a'`,
			"is not on main's own line (`git log --first-parent`), so the factory cannot take it off alone. Name the card whose merge brought it to main, or revert its commits with `git revert` on your branch"},
		"off main": {g.task("a").PRNumber, `UPDATE tasks SET reverted_at = now() WHERE id = 'a'`, "is off main already, so something else keeps main red"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newTbRig(t)
			g.exec(tc.change)
			_, err := g.r.AdmitCardRevert(t.Context(), "fix", tc.number)
			if !errors.As(err, new(factoryd.ErrCardRevert)) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the ask = %v, want %q", err, tc.want)
			}
		})
	}
}

// The factory files the work of an alert's fix not again, so a card that built on
// it is held with no release card: a human decides, and the hold says what a
// release does. A release by hand ends it.
func TestACardOnRevertedWorkThatNoCardDoesAgainIsHeldForAHuman(t *testing.T) {
	g := newTbRig(t)
	g.exec(`UPDATE tasks SET source = 'alert', parent_task = NULL, plan_key = NULL WHERE id = 'a'`)
	g.file(kernel.Task{ID: "works", Source: kernel.SourceWebhook, Status: "in-review"}, "a")
	a := g.task("a")
	g.revertByTool(a.IssueNumber)
	if _, ok, err := g.s.Task(t.Context(), plans.RefileID("a")); err != nil || ok || g.task("a").Status != "closed" {
		t.Fatalf("filed again %v (%v), a %s; want a closed and nothing filed", ok, err, g.task("a").Status)
	}
	c := g.task("works")
	if !c.Held() || c.Hold.Release != "" || c.Hold.By != kernel.FactoryDecider ||
		!strings.HasPrefix(c.Hold.Reason, "the work of #"+itoa(a.IssueNumber)+" that it builds on came off main, and no card does it again. A release merges main into its branch without that work") {
		t.Fatalf("hold %+v, want the factory's with no release card", c.Hold)
	}
	if ended, err := g.r.ReleaseCardHold(t.Context(), "works"); err != nil || !ended || g.task("works").Held() {
		t.Fatalf("release: %v, %v, hold %+v; want it ended", ended, err, g.task("works").Hold)
	}
}

// A human's hold on a card that built on the reverted work stays the human's. When
// it ends, by the human or by its release card, the factory's hold takes its place
// until the work is back, so main never comes into the branch without it.
func TestAHumansHoldGivesWayToTheFactorysWhileTheWorkIsOffMain(t *testing.T) {
	for _, by := range []string{"the human", "its release card"} {
		t.Run(by, func(t *testing.T) {
			g := newTbRig(t)
			ctx := t.Context()
			g.file(kernel.Task{ID: "first", Source: kernel.SourceWebhook, Status: "running"})
			g.file(kernel.Task{ID: "works", Source: kernel.SourcePlan, Parent: "p", PlanKey: "works", Status: "in-review"}, "a")
			g.exec(`UPDATE tasks SET hold_at = now(), hold_by = 'sebastian', hold_reason = 'after the split', hold_release = 'first' WHERE id = 'works'`)
			g.revertByTool(g.task("a").IssueNumber)
			again := g.task(plans.RefileID("a"))
			if c := g.task("works"); c.Hold.By != "sebastian" || c.Hold.Release != "first" {
				t.Fatalf("hold %+v, want the human's kept", c.Hold)
			}
			if by == "the human" {
				if ended, err := g.r.ReleaseCardHold(ctx, "works"); err != nil || !ended {
					t.Fatalf("release: %v, %v", ended, err)
				}
			} else {
				g.exec(`UPDATE tasks SET status = 'merged', finished_at = now() WHERE id = 'first'`)
			}
			if ahead, err := g.r.EnterQueue(ctx, "works"); err != nil || ahead != 1 {
				t.Fatalf("the turn of works: %d ahead, %v; want it to wait", ahead, err)
			}
			want := "the work it builds on came off main, and #" + itoa(again.IssueNumber) + " does it again. " +
				"A release by hand merges main into its branch without that work, and git then takes the work out of the branch too"
			if c := g.task("works"); !c.Held() || c.Hold.By != kernel.FactoryDecider || c.Hold.Release != again.ID || c.Hold.Reason != want {
				t.Fatalf("hold %+v, want the factory's until %s merged", c.Hold, again.ID)
			}
			g.exec(`UPDATE tasks SET status = 'merged', finished_at = now() WHERE id = $1`, again.ID)
			if ahead, err := g.r.EnterQueue(ctx, "works"); err != nil || ahead != 0 || g.task("works").Held() {
				t.Fatalf("after the work is back: %d ahead, %v, hold %+v; want its turn", ahead, err, g.task("works").Hold)
			}
		})
	}
}

// A card held in review holds no work slot, so the card that does the work again
// gets one: the count and the rule for one card agree. The plan at work holds the
// other slot.
func TestACardHeldInReviewHoldsNoWorkSlot(t *testing.T) {
	g := newTbRig(t)
	g.file(kernel.Task{ID: "review", Source: kernel.SourcePlan, Parent: "p", PlanKey: "review", Status: "in-review"}, "a")
	slots := func(want int) {
		t.Helper()
		if n, err := g.s.CountAdmitted(t.Context(), grRepo); err != nil || n != want || factoryd.HoldsSlot(g.task("review")) != (want == 2) {
			t.Fatalf("%d slots held (%v), review holds one: %v; want %d", n, err, factoryd.HoldsSlot(g.task("review")), want)
		}
	}
	slots(2)
	g.exec(`UPDATE tasks SET hold_at = now(), hold_by = 'factoryd', hold_reason = 'r' WHERE id = 'review'`)
	slots(1)
	if _, err := g.s.EndCardHold(t.Context(), "review", ""); err != nil {
		t.Fatal(err)
	}
	slots(2)
}

// The tool puts a new branch in place of the card's, so once that branch takes a
// card off main, a second card is refused with the command that adds its revert.
func TestASecondRevertGoesOnTheBranchByHand(t *testing.T) {
	g := newTbRig(t)
	g.card("b", "b.go", "package b\n")
	a, b := g.task("a"), g.task("b")
	g.exec(`UPDATE tasks SET sha = $1 WHERE id = 'fix'`, g.f.Branch(grRepo, "main"))
	merge, err := g.r.AdmitCardRevert(t.Context(), "fix", a.IssueNumber)
	if err != nil {
		t.Fatal(err)
	}
	head, err := g.r.LandCardRevert(t.Context(), g.task("fix"), merge)
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.r.AdmitCardRevert(t.Context(), "fix", b.IssueNumber)
	if !errors.As(err, new(factoryd.ErrCardRevert)) || !strings.Contains(err.Error(), "takes the work of card #"+itoa(a.IssueNumber)+" off main already") ||
		!strings.Contains(err.Error(), "Run `git revert -m 1 "+b.MergeCommit+"` on your branch") {
		t.Fatalf("the second ask = %v, want a refusal with the command", err)
	}
	_, err = g.r.AdmitCardRevert(t.Context(), "fix", a.IssueNumber)
	if !errors.As(err, new(factoryd.ErrCardRevert)) || !strings.Contains(err.Error(), "takes the work of card #"+itoa(a.IssueNumber)+" off main already. Your session goes on. Finish the card") ||
		strings.Contains(err.Error(), "git revert") {
		t.Fatalf("the ask for the same card = %v, want no second revert of it", err)
	}
	if got := g.forkBranch("factory/fix"); got != head {
		t.Fatalf("the branch moved from %s to %s", head, got)
	}
}

// The words of the repair's agent reach the card that does the work again.
func TestTheReasonOfTheRevertReachesTheNewCard(t *testing.T) {
	g := newTbRig(t)
	a := g.task("a")
	if _, err := g.s.InsertIntakeEvent(t.Context(), kernel.IntakeEvent{TaskID: "fix", Kind: factoryd.IntakeAgentRevert, Author: "agent",
		Body: "Card #" + itoa(a.IssueNumber) + "\n\nWhy: A answers one, and the build wants two"}); err != nil {
		t.Fatal(err)
	}
	g.revertByTool(a.IssueNumber)
	if again := g.task(plans.RefileID("a")); !strings.Contains(again.Objective, "What it broke, as card #"+itoa(g.task("fix").IssueNumber)+" says: ") ||
		!strings.Contains(again.Objective, "A answers one, and the build wants two") {
		t.Fatalf("objective %q lacks the reason", again.Objective)
	}
}

// A repair card that closes into a successor hands the repair on: the successor is
// a repair card too, and the pause names it, so no second card is filed and the
// pause does not hold it.
func TestTheSuccessorOfARepairCardIsThePausesRepairCard(t *testing.T) {
	g := newTbRig(t)
	ctx := t.Context()
	if _, err := g.s.PauseQueue(ctx, cases.QueuePause{Project: grRepo, RunID: 7, SHA: "bad", Since: time.Now(), FixTask: "fix"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.Successor(ctx, activityio.SuccessorInput{TaskID: "fix"}); err != nil {
		t.Fatal(err)
	}
	next := g.task(activityio.SuccessorID("fix"))
	p, paused, err := g.s.QueuePause(ctx, grRepo)
	if err != nil || !paused || p.FixTask != next.ID || p.RunID != 7 || p.SHA != "bad" || next.Source != kernel.SourceMainFix || p.Holds(next) {
		t.Fatalf("pause %+v (%v, %v), successor %+v; want the pause on the successor, a repair card", p, paused, err, next)
	}
}

// A card that built on two reverted cards is held until both are back: the end of
// the hold on the first gives way to one on the second.
func TestACardOnTwoRevertedCardsWaitsForBoth(t *testing.T) {
	g := newTbRig(t)
	ctx := t.Context()
	g.card("b", "b.go", "package b\n")
	g.exec(`UPDATE tasks SET status = 'merged', plan_key = 'b' WHERE id = 'b'`)
	g.file(kernel.Task{ID: "works", Source: kernel.SourcePlan, Parent: "p", PlanKey: "works", Status: "in-review"}, "a", "b")
	g.f.Commit(grRepo, "by-hand", "Take both off\n\nThis reverts commit "+g.task("a").MergeCommit+".\nThis reverts commit "+g.task("b").MergeCommit+".", map[string]string{"c.go": "package c\n"})
	g.mergeFix(grRepo, "by-hand")
	left := map[string]bool{plans.RefileID("a"): true, plans.RefileID("b"): true}
	for len(left) > 0 {
		c := g.task("works")
		if !c.Held() || !left[c.Hold.Release] || c.Hold.By != kernel.FactoryDecider ||
			!strings.HasPrefix(c.Hold.Reason, "the work it builds on came off main, and #"+itoa(g.task(c.Hold.Release).IssueNumber)+" does it again.") {
			t.Fatalf("hold %+v, want the factory's on one of %v", c.Hold, left)
		}
		if ahead, err := g.r.EnterQueue(ctx, "works"); err != nil || ahead != 1 {
			t.Fatalf("the turn of works: %d ahead, %v; want it to wait", ahead, err)
		}
		delete(left, c.Hold.Release)
		g.exec(`UPDATE tasks SET status = 'merged', finished_at = now() WHERE id = $1`, c.Hold.Release)
		if ahead, err := g.r.EnterQueue(ctx, "works"); err != nil || (ahead == 0) != (len(left) == 0) {
			t.Fatalf("%d of the two are off main: %d ahead, %v", len(left), ahead, err)
		}
	}
	if g.task("works").Held() {
		t.Fatalf("hold %+v, want none", g.task("works").Hold)
	}
}

// The card that does the work again failed, or its retry waits: the work is off
// main still, so a human's hold on a card that built on it gives way to the
// factory's all the same.
func TestAFailedReplacementKeepsTheWorkOffMain(t *testing.T) {
	for _, retried := range []bool{false, true} {
		t.Run(map[bool]string{false: "failed", true: "retried"}[retried], func(t *testing.T) {
			g := newTbRig(t)
			g.file(kernel.Task{ID: "works", Source: kernel.SourcePlan, Parent: "p", PlanKey: "works", Status: "in-review"}, "a")
			g.exec(`UPDATE tasks SET hold_at = now(), hold_by = 'sebastian', hold_reason = 'r' WHERE id = 'works'`)
			g.revertByTool(g.task("a").IssueNumber)
			on := plans.RefileID("a")
			g.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, on)
			if retried {
				if _, err := g.r.RetryCard(t.Context(), on, "sebastian"); err != nil {
					t.Fatal(err)
				}
				on = plans.RetryID(on)
			}
			if ended, err := g.r.ReleaseCardHold(t.Context(), "works"); err != nil || !ended {
				t.Fatalf("release: %v, %v", ended, err)
			}
			if c := g.task("works"); !c.Held() || c.Hold.By != kernel.FactoryDecider || c.Hold.Release != on {
				t.Fatalf("hold %+v, want the factory's on %s", c.Hold, on)
			}
		})
	}
}

// A human's release ends the hold where no revert took work that the card builds
// on off main: an open dependency such as a tool card, and a card that was
// reverted before this one started, say nothing of its branch.
func TestAReleaseEndsTheHoldOfACardThatNoRevertTouched(t *testing.T) {
	g := newTbRig(t)
	g.exec(`UPDATE tasks SET status = 'done', finished_at = now(), reverted_at = now() - interval '1 day' WHERE id = 'a'`)
	g.file(kernel.Task{ID: "tool", Source: policy.SourceToolRequest, Status: "queued"})
	g.file(kernel.Task{ID: "works", Source: kernel.SourceWebhook, Status: "running"}, "a", "tool")
	g.exec(`UPDATE tasks SET hold_at = now(), hold_by = 'sebastian', hold_reason = 'r' WHERE id = 'works'`)
	if ended, err := g.r.ReleaseCardHold(t.Context(), "works"); err != nil || !ended || g.task("works").Held() {
		t.Fatalf("release: %v, %v, hold %+v; want none", ended, err, g.task("works").Hold)
	}
}

// After a conflict the reverts of a repair card are its agent's by hand, and
// perhaps not pushed yet, so the tool refuses every later one, of another card
// too, with the command: it would put a new branch in the place of that work.
func TestAfterAConflictEveryRevertIsByHand(t *testing.T) {
	g := newTbRig(t)
	g.card("later", "a.go", "package a\n\nfunc A() int { return 2 }\n")
	g.card("b", "b.go", "package b\n")
	if _, err := g.r.AdmitCardRevert(t.Context(), "fix", g.task("a").IssueNumber); err == nil {
		t.Fatal("the revert of a applies, want a conflict")
	}
	b := g.task("b")
	_, err := g.r.AdmitCardRevert(t.Context(), "fix", b.IssueNumber)
	if !errors.As(err, new(factoryd.ErrCardRevert)) || !strings.Contains(err.Error(), "a revert on this card stopped at a conflict before") ||
		!strings.Contains(err.Error(), "Run `git revert -m 1 "+b.MergeCommit+"` on your branch, unless your branch holds that revert already") {
		t.Fatalf("the ask for b = %v, want a refusal with the command", err)
	}
}

// Forgejo does not answer the read of the branch: the ask says so and what to do.
func TestARevertThatCannotBeTriedSaysWhatToDo(t *testing.T) {
	g := newTbRig(t)
	g.exec(`UPDATE tasks SET sha = $1 WHERE id = 'fix'`, g.f.Branch(grRepo, "main"))
	g.f.Fail("GET /api/v1/repos/"+g.f.BotUser+"/repo/branches/{branch...}", http.StatusInternalServerError, `{"message": "boom"}`)
	_, err := g.r.AdmitCardRevert(t.Context(), "fix", g.task("a").IssueNumber)
	if err == nil || !strings.Contains(err.Error(), "the factory could not try the revert of card #"+itoa(g.task("a").IssueNumber)+" now: ") ||
		!strings.Contains(err.Error(), "call `revert_card` again in a minute") {
		t.Fatalf("the ask = %v, want the state and the action", err)
	}
}

// A stage came to main in the one merge of its integration card. The revert of any of its cards takes
// that merge off: every card of the stage counts as reverted, and one card, in the integration card's
// place, does the whole work again. What waited on a card of the stage waits for that card.
func TestARevertedStageComesBackAsOneCard(t *testing.T) {
	g := newTbRig(t)
	merge := g.task("a").MergeCommit
	g.exec(`UPDATE tasks SET plan_key = 'integration', integration = true WHERE id = 'a'`)
	g.file(kernel.Task{ID: "one", Source: kernel.SourcePlan, Parent: "p", PlanKey: "one", Status: "queued"})
	g.exec(`UPDATE tasks SET status = 'merged', finished_at = now(), pr_number = 77, merge_commit = $1 WHERE id = 'one'`, merge)
	if err := g.s.AddTaskDeps(t.Context(), "a", []string{"one"}); err != nil {
		t.Fatal(err)
	}
	g.file(kernel.Task{ID: "next", Source: kernel.SourceWebhook, Status: "waiting-deps"}, "one")
	g.file(kernel.Task{ID: "works", Source: kernel.SourceWebhook, Status: "running"}, "one", "a")

	g.revertByTool(g.task("one").IssueNumber)

	a, one, again := g.task("a"), g.task("one"), g.task(plans.RefileID("a"))
	if a.Status != "closed" || a.RevertedAt == nil || one.Status != "done" || one.RevertedAt == nil {
		t.Errorf("a %s, reverted %v; one %s, reverted %v; want both reverted", a.Status, a.RevertedAt, one.Status, one.RevertedAt)
	}
	if again.PlanKey != "integration" || again.OffMain() || !strings.Contains(again.Objective, "The merge of #"+itoa(a.IssueNumber)+" brought the work of its whole stage to main, so this card brings all of it back.") {
		t.Errorf("again = %+v; want a card on main in the integration card's place that brings the whole stage back", again)
	}
	if _, found, err := g.s.Task(t.Context(), plans.RefileID("one")); err != nil || found {
		t.Errorf("card one is filed again %t, %v; want the stage's one card alone", found, err)
	}
	for _, id := range []string{"next", "works"} {
		if got := g.dependencies(id); !slices.Equal(got, []string{again.ID}) || g.task(id).Held() != (id == "works") {
			t.Errorf("%s waits on %v, held %t; want it on %s", id, got, g.task(id).Held(), again.ID)
		}
	}
	if got := g.dependencies(again.ID); !slices.Equal(got, []string{"one"}) {
		t.Errorf("the new card waits on %v, want the stage's done card alone", got)
	}
}
