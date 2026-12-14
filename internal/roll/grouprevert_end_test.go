package roll_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// endRig is plan p done, its replan waiting with off_main, and its plain
// revert of c1 and c2 filed as card rv (in review, its pull request open), with
// card w1 waiting for its turn in the project's merge queue.
type endRig struct {
	*grRig
	rv string
}

func newEndRig(t *testing.T) *endRig {
	t.Helper()
	return newEndRigOn(t, func(s *factoryd.PGStore) factoryd.Store { return s })
}

func newEndRigOn(t *testing.T, wrap func(*factoryd.PGStore) factoryd.Store) *endRig {
	t.Helper()
	g := newGrRigOn(t, wrap)
	g.card("c1", "a.go", "package a\n")
	g.card("c2", "b.go", "package b\n")
	if _, err := g.revert(); err != nil {
		t.Fatal(err)
	}
	pause, _ := g.pause()
	rv := pause.RevertTask
	ctx := context.Background()
	if _, err := g.s.DB().Exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 'p'`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.DB().Exec(`UPDATE tasks SET status = 'in-review' WHERE id = $1`, rv); err != nil {
		t.Fatal(err)
	}
	g.step("replan", map[string]any{"origin": factoryd.ReplanPerson, "by": "sebastian", "comment": "the api is wrong", "revision": 1, "off_main": true})
	w1 := kernel.Task{ID: "w1", Kind: "agent", Track: policy.TrackDirect, Source: "webhook", Repository: grRepo, IssueNumber: 30, PRNumber: 75, Status: "queued", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}
	if err := g.s.CreateTask(ctx, w1); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.DB().Exec(`UPDATE tasks SET status = 'in-review', gate = $1 WHERE id = 'w1'`, factoryd.GateMergeQueue); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.EnterQueue(ctx, grRepo, "w1"); err != nil {
		t.Fatal(err)
	}
	g.wf.signals, g.wf.reopens = nil, nil
	return &endRig{grRig: g, rv: rv}
}

// land merges the revert card's pull request and records its merge commit.
func (e *endRig) land() {
	e.t.Helper()
	card := e.task(e.rv)
	pr, err := e.c.PullRequestState(e.t.Context(), "sf", "repo", card.PRNumber)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.c.MergePullRequestAsBot(e.t.Context(), "sf", "repo", card.PRNumber, pr.HeadSHA, forge.Attribution{}, "revert"); err != nil {
		e.t.Fatal(err)
	}
	merged, err := e.c.PullRequestState(e.t.Context(), "sf", "repo", card.PRNumber)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.s.DB().Exec(`UPDATE tasks SET merge_commit = $2 WHERE id = $1`, e.rv, merged.MergeCommit); err != nil {
		e.t.Fatal(err)
	}
}

func (e *endRig) finish(final, reason string) {
	e.t.Helper()
	if err := e.r.Finish(e.t.Context(), e.rv, final, reason); err != nil {
		e.t.Fatal(err)
	}
}

func (e *endRig) planComments() []string {
	var out []string
	for _, c := range e.f.Issue(grRepo, e.planIssue).Comments {
		out = append(out, c.Body)
	}
	return out
}

func (e *endRig) woken() bool {
	for _, s := range e.wf.signals {
		if s == "w1 "+factoryd.SignalQueueTurn {
			return true
		}
	}
	return false
}

// A merged revert card takes the plan's cards off main. Each is marked
// reverted, the pause goes, the queue's waiting heads wake, and the replan that
// waited sends the plan to its planner.
func TestAMergedRevertMarksTheCardsAndGoesOn(t *testing.T) {
	e := newEndRig(t)
	e.land()
	before := time.Now().Add(-time.Second)

	e.finish("done", "pull request merged by factory-merge on the merge rule auto")

	for _, id := range []string{"c1", "c2"} {
		if at := e.task(id).RevertedAt; at == nil || at.Before(before) || time.Since(*at) > time.Minute {
			t.Errorf("%s reverted at %v, want now", id, at)
		}
	}
	if p, ok := e.pause(); ok {
		t.Errorf("pause = %+v, want it gone", p)
	}
	if !e.woken() {
		t.Errorf("signals = %q, want the waiting head woken", e.wf.signals)
	}
	if p := e.task("p"); p.Status != "queued" || !reflect.DeepEqual(e.wf.reopens, []string{"p "}) {
		t.Errorf("plan %s, reopens %q; want it queued and its run reopened", p.Status, e.wf.reopens)
	}
	want := []map[string]any{{"step": "group_reverted", "card": e.rv, "cards": []any{"c1", "c2"}}}
	if got := e.steps("group_reverted"); !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
	if c := e.planComments(); len(c) != 0 {
		t.Errorf("plan comments %q, want none", c)
	}
}

// A revert that landed counts each card it newly marks reverted in
// factory.task.reverted{project}, as the daily pass does: c1, marked before,
// counts no more, and the end run again counts nothing new.
func TestAMergedRevertCountsTheCardsItMarks(t *testing.T) {
	e := newEndRig(t)
	e.land()
	if _, err := e.s.DB().Exec(`UPDATE tasks SET reverted_at = now() - interval '1 hour' WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}

	e.finish("done", "pull request merged by factory-merge on the merge rule auto")
	e.finish("done", "pull request merged by factory-merge on the merge rule auto")

	if got, want := e.reader("factory.task.reverted"), map[string]float64{"project=demo": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("factory.task.reverted = %v, want %v", got, want)
	}
}

// A revert card that ends without its merge leaves the cards on main. None is
// marked, the pause goes, and the replan that waited still goes to its planner.
// Running the hook again says nothing more.
func TestAClosedRevertLeavesTheCardsOnMain(t *testing.T) {
	e := newEndRig(t)
	pause, _ := e.pause()

	e.finish("closed", "closed by sebastian")

	for _, id := range []string{"c1", "c2"} {
		if at := e.task(id).RevertedAt; at != nil {
			t.Errorf("%s reverted at %v, want it on main", id, at)
		}
	}
	if p, ok := e.pause(); ok {
		t.Errorf("pause = %+v, want it gone", p)
	}
	if !e.woken() {
		t.Errorf("signals = %q, want the waiting head woken", e.wf.signals)
	}
	if p := e.task("p"); p.Status != "queued" || !reflect.DeepEqual(e.wf.reopens, []string{"p "}) {
		t.Errorf("plan %s, reopens %q; want it queued and its run reopened", p.Status, e.wf.reopens)
	}
	card := e.task(e.rv)
	want := []string{fmt.Sprintf("The revert of plan #%d did not land (card #%d ended closed): its cards stay on main.", e.planIssue, card.IssueNumber)}
	if c := e.planComments(); !reflect.DeepEqual(c, want) {
		t.Errorf("plan comments %q, want %q", c, want)
	}
	steps := []map[string]any{{"step": "group_revert_ended", "card": e.rv, "state": "closed", "cards": []any{"c1", "c2"}}}
	if got := e.steps("group_revert_ended"); !reflect.DeepEqual(got, steps) {
		t.Errorf("steps = %v, want %v", got, steps)
	}

	if ok, err := e.s.PauseQueueForRevert(e.t.Context(), pause); err != nil || !ok {
		t.Fatalf("pause again = %t, %v", ok, err)
	}
	e.agedBy(2 * time.Minute)
	e.r.RevertPausePass(e.t.Context())
	if c := e.planComments(); !reflect.DeepEqual(c, want) {
		t.Errorf("plan comments after the hook again %q, want %q", c, want)
	}
	if p, ok := e.pause(); ok {
		t.Errorf("pause = %+v, want it gone again", p)
	}
}

// endedAs ends the revert card in status as it ended d ago.
func (e *endRig) endedAs(status string, d time.Duration) {
	e.t.Helper()
	if _, err := e.s.DB().Exec(`UPDATE tasks SET status = $2, finished_at = now() - $3 * interval '1 second' WHERE id = $1`, e.rv, status, d.Seconds()); err != nil {
		e.t.Fatal(err)
	}
}

// agedBy ends the revert card as it ended d ago.
func (e *endRig) agedBy(d time.Duration) {
	e.t.Helper()
	if _, err := e.s.DB().Exec(`UPDATE tasks SET finished_at = now() - $2 * interval '1 second' WHERE id = $1`, e.rv, d.Seconds()); err != nil {
		e.t.Fatal(err)
	}
}

// The revert's end wakes a card held out of the queue for the plan, which is no
// longer open on main.
func TestARevertsEndWakesTheHeldCards(t *testing.T) {
	e := newEndRig(t)
	e.land()
	if err := e.s.CreateTask(t.Context(), kernel.Task{ID: "held", Kind: "agent", Track: policy.TrackDirect, Repository: grRepo, Status: "queued", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DB().Exec(`UPDATE tasks SET status = 'in-review', gate = $1 WHERE id = 'held'`, factoryd.GateMergeQueue); err != nil {
		t.Fatal(err)
	}

	e.finish("done", "pull request merged by factory-merge on the merge rule auto")

	if !slices.Contains(e.wf.signals, "held "+factoryd.SignalQueueTurn) {
		t.Errorf("signals = %q, want the held card woken", e.wf.signals)
	}
}

// A reopen of the plan that Forgejo refuses (its closed issue stays shut) is
// logged and passed, as the comment's refusal is: no retry changes it, and the
// queue must not stay paused for it.
func TestARevertsEndPassesAReopenForgejoRefuses(t *testing.T) {
	e := newEndRig(t)
	e.land()
	e.f.Close(grRepo, e.planIssue, e.f.BotUser)
	e.f.Fail(fmt.Sprintf("PATCH /api/v1/repos/sf/repo/issues/%d", e.planIssue), http.StatusForbidden, "forbidden")

	e.finish("done", "pull request merged by factory-merge on the merge rule auto")

	if p, ok := e.pause(); ok || e.task("c1").RevertedAt == nil || len(e.steps("group_reverted")) != 1 {
		t.Errorf("pause %+v (%t), c1 reverted at %v, steps %v; want the pause gone, the cards marked and the step", p, ok, e.task("c1").RevertedAt, e.steps("group_reverted"))
	}
	if !e.woken() {
		t.Errorf("signals = %q, want the waiting head woken", e.wf.signals)
	}
}

// The end of a revert clears only its own pause: a pause another revert set in
// the gap after the read (the hook and the minute pass both ending the card, one
// before the other) stays.
func TestARevertsEndKeepsAPauseThatTookItsPlace(t *testing.T) {
	var stale *grStaleRead
	e := newEndRigOn(t, func(s *factoryd.PGStore) factoryd.Store {
		stale = &grStaleRead{PGStore: s}
		return stale
	})
	e.land()
	stale.stale, _ = e.pause()
	if err := e.s.ClearQueuePause(t.Context(), grRepo); err != nil {
		t.Fatal(err)
	}
	newer := factoryd.QueuePause{Project: grRepo, Since: time.Now(), Plan: "q", Reverts: []string{"d1"}, RevertTask: "t-q"}
	if ok, err := e.s.PauseQueueForRevert(t.Context(), newer); err != nil || !ok {
		t.Fatalf("PauseQueueForRevert = %t, %v", ok, err)
	}
	newer, _ = e.pause()

	e.finish("done", "pull request merged by factory-merge on the merge rule auto")

	if p, _ := e.pause(); !reflect.DeepEqual(p, newer) {
		t.Errorf("pause = %+v, want the newer one kept: %+v", p, newer)
	}
}

// The minute pass heals a lost hook for a pause whose revert card merged: it
// marks the cards, goes and wakes the heads, once. A pause of another project
// whose card still runs is left alone.
func TestTheMinutePassHealsALostHookOfAMergedRevert(t *testing.T) {
	e := newEndRig(t)
	e.land()
	e.endedAs("merged", 2*time.Minute)
	running := factoryd.QueuePause{Project: "sf/other", Since: time.Now().Add(-time.Hour), Plan: "q", Reverts: []string{"d1"}, RevertTask: "t-q"}
	if ok, err := e.s.PauseQueueForRevert(t.Context(), running); err != nil || !ok {
		t.Fatalf("PauseQueueForRevert = %t, %v", ok, err)
	}
	if err := e.s.CreateTask(t.Context(), kernel.Task{ID: "t-q", Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourceGroupRevert, Repository: "sf/other", IssueNumber: 5, Status: "queued", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DB().Exec(`UPDATE tasks SET status = 'running' WHERE id = 't-q'`); err != nil {
		t.Fatal(err)
	}

	e.r.RevertPausePass(t.Context())

	for _, id := range []string{"c1", "c2"} {
		if e.task(id).RevertedAt == nil {
			t.Errorf("%s not marked reverted", id)
		}
	}
	if p, ok := e.pause(); ok {
		t.Errorf("pause = %+v, want it gone", p)
	}
	other, _, _ := e.s.QueuePause(t.Context(), "sf/other")
	if other.Plan != "q" || other.RevertTask != "t-q" {
		t.Errorf("sf/other's pause = %+v, want it as it stood", other)
	}
	if !e.woken() || len(e.steps("group_reverted")) != 1 || len(e.wf.reopens) != 1 {
		t.Fatalf("woken %t, steps %v, reopens %q; want the head woken and one step, one reopen", e.woken(), e.steps("group_reverted"), e.wf.reopens)
	}

	signals := len(e.wf.signals)
	e.r.RevertPausePass(t.Context())
	if len(e.steps("group_reverted")) != 1 || len(e.wf.reopens) != 1 || len(e.wf.signals) != signals {
		t.Errorf("after a second pass: steps %v, reopens %q, signals %q; want nothing new", e.steps("group_reverted"), e.wf.reopens, e.wf.signals)
	}
}

// A revert card that failed is the hook's for its last minute; after that the
// pass ends it: the pause goes and the plan hears it did not land, with no card
// marked.
func TestTheMinutePassEndsAFailedRevertAfterItsHooksMinute(t *testing.T) {
	e := newEndRig(t)
	e.endedAs("failed", 30*time.Second)
	pause, _ := e.pause()

	e.r.RevertPausePass(t.Context())

	if p, _ := e.pause(); !reflect.DeepEqual(p, pause) || len(e.planComments()) != 0 || len(e.steps("group_revert_ended")) != 0 {
		t.Errorf("pause %+v, plan comments %q, steps %v; want the card's last minute left to its hook", p, e.planComments(), e.steps("group_revert_ended"))
	}

	e.agedBy(2 * time.Minute)
	e.r.RevertPausePass(t.Context())

	card := e.task(e.rv)
	want := []string{fmt.Sprintf("The revert of plan #%d did not land (card #%d ended failed): its cards stay on main.", e.planIssue, card.IssueNumber)}
	if p, ok := e.pause(); ok || !reflect.DeepEqual(e.planComments(), want) || e.task("c1").RevertedAt != nil {
		t.Errorf("pause %+v (%t), plan comments %q, c1 reverted at %v; want the pause gone, %q, no mark", p, ok, e.planComments(), e.task("c1").RevertedAt, want)
	}
}

// A pause that no longer names the card (main went red and its pause took the
// place) is left as it stands whatever the pass finds of the old card.
func TestTheMinutePassLeavesAMainRedPauseAlone(t *testing.T) {
	e := newEndRig(t)
	e.land()
	mainRed := factoryd.QueuePause{Project: grRepo, RunID: 58, SHA: "c1c1", Since: time.Now().Add(-3 * time.Hour), FixTask: "fix1"}
	if err := e.s.ClearQueuePause(t.Context(), grRepo); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.s.PauseQueue(t.Context(), mainRed); err != nil || !ok {
		t.Fatalf("PauseQueue = %t, %v", ok, err)
	}
	if err := e.s.SetQueuePauseRevert(t.Context(), grRepo, e.rv); err != nil {
		t.Fatal(err)
	}
	stood, _ := e.pause()
	e.finish("done", "pull request merged by factory-merge on the merge rule auto")

	e.r.RevertPausePass(t.Context())

	if p, _ := e.pause(); !reflect.DeepEqual(p, stood) || e.task("c1").RevertedAt != nil || len(e.steps("group_reverted")) != 0 || len(e.wf.reopens) != 0 {
		t.Errorf("pause %+v, c1 reverted at %v, steps %v, reopens %q; want the main-red pause as it stood and nothing else", p, e.task("c1").RevertedAt, e.steps("group_reverted"), e.wf.reopens)
	}
}

// A pause whose revert card has no row 10 minutes after it began lost its
// filing. The pass files the card again under the pause's own id, and before
// that it waits, as RevertGroup may still run.
func TestTheMinutePassFilesALostRevertCardAgain(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	g.pauseFor("t-lost", 9*time.Minute, "c1", "c2")

	g.r.RevertPausePass(t.Context())

	if _, ok, _ := g.s.Task(t.Context(), "t-lost"); ok || len(g.revertBranches()) != 0 {
		t.Fatalf("card filed %t, revert branches %q after 9 minutes; want it left", ok, g.revertBranches())
	}

	if _, err := g.s.DB().Exec(`UPDATE queue_pauses SET since = now() - interval '11 minutes' WHERE project = $1`, grRepo); err != nil {
		t.Fatal(err)
	}
	g.r.RevertPausePass(t.Context())

	card := g.task("t-lost")
	if card.Source != factoryd.SourceRevert || card.PRNumber == 0 || !reflect.DeepEqual(g.wf.started, []string{"t-lost"}) {
		t.Fatalf("card = %+v, started %q; want the plain revert's card t-lost filed and started", card, g.wf.started)
	}
	pr := g.f.Issue(grRepo, card.PRNumber)
	wantBody := fmt.Sprintf(grPlainBody, g.planIssue, g.cards[1].IssueNumber, g.cards[1].MergeCommit, g.cards[0].IssueNumber, g.cards[0].MergeCommit)
	wantBody = strings.Replace(wantBody, "asked by sebastian: the api is wrong", "factoryd files the revert's card again: its first filing did not finish", 1)
	if pr.Title != "Revert plan link API from main" || pr.Body != wantBody || pr.Pull.Head != "factory/t-lost" {
		t.Errorf("pull request = %q / %q from %s, want the body %q", pr.Title, pr.Body, pr.Pull.Head, wantBody)
	}
}

// A group revert's agent card runs outside the work bound and offers no replan.
func TestAGroupRevertsCardIsUnboundAndNotReplanned(t *testing.T) {
	c := kernel.Task{Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourceGroupRevert, Status: "running"}
	if !factoryd.IsUnbound(c) {
		t.Error("the group revert's card is in the work bound")
	}
	if factoryd.MayReplan(c, true) {
		t.Error("the group revert's card offers Replan")
	}
}
