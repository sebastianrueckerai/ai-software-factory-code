package roll_test

import (
	"context"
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
	g.step("replan", map[string]any{"origin": kernel.ReplanPerson, "by": "sebastian", "comment": "the api is wrong", "revision": 1, "off_main": true})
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

func (e *endRig) woken() bool {
	for _, s := range e.wf.signals {
		if s == "w1 "+factoryd.SignalQueueTurn {
			return true
		}
	}
	return false
}

// endedAs ends the revert card in status as it ended d ago.
func (e *endRig) endedAs(status string, d time.Duration) {
	e.t.Helper()
	if _, err := e.s.DB().Exec(`UPDATE tasks SET status = $2, finished_at = now() - $3 * interval '1 second' WHERE id = $1`, e.rv, status, d.Seconds()); err != nil {
		e.t.Fatal(err)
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
	if err := e.s.CreateTask(t.Context(), kernel.Task{ID: "t-q", Kind: "agent", Track: policy.TrackDirect, Source: kernel.SourceGroupRevert, Repository: "sf/other", IssueNumber: 5, Status: "queued", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}); err != nil {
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
