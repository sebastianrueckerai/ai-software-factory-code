package gates_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A plan card, a plan's child and the successor that carries its key are
// in a plan; a direct card, its successor, a delegated one and a person's
// card are not.

// The open groups on main are the plans with a merged child, ordered by the group's earliest merge
// event, one per repository. Each key counts once, as its newest card. Closed plans, direct cards
// and children taken off main do not open a group.
func TestTheOpenGroupsAreThePlansWithACardMergedToMain(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, q := range []string{
		`INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, parent_task, track, plan_key, issue_number, merge_commit, finished_at) VALUES
			('p1', 1, 0, 'done', 'sf/r', 'agent', 'webhook', NULL, 'plan', NULL, 1, '', '2026-09-30T00:00:00Z'),
			('c1', 1, 0, 'done', 'sf/r', 'agent', 'plan', 'p1', 'direct', 'one', 11, 'abc', '2026-10-01T10:05:00Z'),
			('c2', 1, 0, 'queued', 'sf/r', 'agent', 'plan', 'p1', 'direct', 'two', 12, '', NULL),
			('c3', 1, 0, 'merged', 'sf/r', 'agent', 'plan', 'p1', 'direct', 'three', 13, 'def', '2026-10-01T09:05:00Z'),
			('p2', 1, 0, 'done', 'sf/r', 'agent', 'webhook', NULL, 'plan', NULL, 2, '', '2026-09-30T00:00:00Z'),
			('c4', 1, 0, 'queued', 'sf/r', 'agent', 'plan', 'p2', 'direct', 'one', 21, '', NULL),
			('p3', 1, 0, 'done', 'sf/r', 'agent', 'webhook', NULL, 'plan', NULL, 3, '', '2026-09-30T00:00:00Z'),
			('c5', 1, 0, 'done', 'sf/r', 'agent', 'plan', 'p3', 'direct', 'one', 31, 'jkl', '2026-10-01T07:00:00Z'),
			('p4', 1, 0, 'done', 'sf/q', 'agent', 'webhook', NULL, 'plan', NULL, 4, '', '2026-09-30T00:00:00Z'),
			('c6', 1, 0, 'merged', 'sf/q', 'agent', 'plan', 'p4', 'direct', 'one', 41, '', '2026-10-03T12:05:00Z'),
			('d1', 1, 0, 'done', 'sf/r', 'agent', 'webhook', NULL, 'direct', NULL, 9, 'mno', '2026-10-01T06:00:00Z'),
			('p5', 1, 0, 'done', 'sf/r', 'agent', 'webhook', NULL, 'plan', NULL, 5, '', '2026-09-30T00:00:00Z'),
			('c7', 1, 0, 'done', 'sf/r', 'agent', 'plan', 'p5', 'direct', 'one', 51, 'ghi', '2026-10-02T00:00:00Z'),
			('p6', 1, 0, 'done', 'sf/r', 'agent', 'webhook', NULL, 'plan', NULL, 6, '', '2026-09-29T00:00:00Z'),
			('c8', 1, 0, 'merged', 'sf/r', 'agent', 'plan', 'p6', 'direct', 'one', 61, 'pqr', '2026-09-30T18:05:00Z'),
			('p7', 1, 0, 'done', 'sf/r', 'agent', 'webhook', NULL, 'plan', NULL, 7, '', '2026-09-30T00:00:00Z'),
			('c9', 1, 0, 'done', 'sf/r', 'agent', 'plan', 'p7', 'direct', 'one', 71, 'stu', '2026-10-01T05:00:00Z'),
			('p8', 1, 0, 'done', 'sf/r', 'agent', 'webhook', NULL, 'plan', NULL, 8, '', '2026-09-30T00:00:00Z'),
			('c10', 1, 0, 'failed', 'sf/r', 'agent', 'plan', 'p8', 'direct', 'one', 81, '', '2026-10-01T08:00:00Z'),
			('b10', 1, 0, 'merged', 'sf/r', 'agent', 'successor', 'p8', 'direct', 'one', 82, 'vwx', '2026-10-01T11:05:00Z'),
			('c11', 1, 0, 'queued', 'sf/r', 'agent', 'plan', 'p8', 'direct', 'two', 83, '', NULL)`,
		`UPDATE tasks SET reverted_at = '2026-10-04T09:00:00Z' WHERE id = 'c9'`,
		`UPDATE tasks SET plan_name = 'members page', objective = E'Build the members page.\n\nIts text.' WHERE id = 'p1'`,
		`UPDATE tasks SET objective = E'Build the feed page.\n\nIts text.' WHERE id = 'p4'`,
		`UPDATE tasks SET created_at = '2026-10-01T00:00:00Z' WHERE id = 'c10'`,
		`UPDATE tasks SET created_at = '2026-10-01T08:00:00Z' WHERE id = 'b10'`,
		`INSERT INTO events (at, repository, task_id, issue_number, kind, actor, via) VALUES
			('2026-10-01T10:00:00Z', 'sf/r', 'c1', 11, 'pull_request_merged', 'factory-merge', 'factoryd'),
			('2026-10-01T09:00:00Z', 'sf/r', 'c3', 13, 'pull_request_merged', 'factory-merge', 'factoryd'),
			('2026-10-01T07:00:00Z', 'sf/r', 'c5', 31, 'pull_request_merged', 'factory-merge', 'factoryd'),
			('2026-10-02T08:00:00Z', 'sf/r', 'p3', 3, 'plan_closed', 'factoryd', 'factoryd'),
			('2026-10-03T12:00:00Z', 'sf/q', 'c6', 41, 'pull_request_merged', 'sebastian', 'webhook'),
			('2026-10-01T06:00:00Z', 'sf/r', 'd1', 9, 'pull_request_merged', 'factory-merge', 'factoryd'),
			('2026-09-30T18:00:00Z', 'sf/r', 'c8', 61, 'pull_request_merged', 'factory-merge', 'factoryd'),
			('2026-10-01T04:55:00Z', 'sf/r', 'c9', 71, 'pull_request_merged', 'factory-merge', 'factoryd'),
			('2026-10-01T11:00:00Z', 'sf/r', 'b10', 82, 'pull_request_merged', 'factory-merge', 'factoryd')`,
	} {
		if _, err := s.DB().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got, err := s.OpenGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, groups := range got {
		for i := range groups {
			groups[i].FirstMerge = groups[i].FirstMerge.UTC()
		}
	}
	want := map[string][]factoryd.Group{
		"sf/r": {
			{Plan: "p6", Issue: 6, Repository: "sf/r", FirstMerge: time.Date(2026, 9, 30, 18, 0, 0, 0, time.UTC),
				Children: map[string]int{"merged": 1}},
			{Plan: "p1", Issue: 1, Name: "members page", Repository: "sf/r", FirstMerge: time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC),
				Children: map[string]int{"done": 1, "queued": 1, "merged": 1}},
			{Plan: "p8", Issue: 8, Repository: "sf/r", FirstMerge: time.Date(2026, 10, 1, 11, 0, 0, 0, time.UTC),
				Children: map[string]int{"merged": 1, "queued": 1}},
			{Plan: "p5", Issue: 5, Repository: "sf/r", FirstMerge: time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC),
				Children: map[string]int{"done": 1}},
		},
		"sf/q": {
			{Plan: "p4", Issue: 4, Name: "Build the feed page", Repository: "sf/q", FirstMerge: time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC),
				Children: map[string]int{"merged": 1}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("OpenGroups =\n%+v\nwant\n%+v", got, want)
	}
	for plan, want := range map[string]time.Time{"p3": time.Date(2026, 10, 2, 8, 0, 0, 0, time.UTC), "p1": {}} {
		if at, closed, err := s.PlanClosed(ctx, plan); err != nil || closed != !want.IsZero() || !at.Equal(want) {
			t.Errorf("PlanClosed(%s) = %v, %v, %v; want %v, %v", plan, at, closed, err, want, !want.IsZero())
		}
	}
	for plan, want := range map[string]bool{"p8": true, "p2": false, "p7": false} {
		if merged, err := s.PlanMerged(ctx, plan); err != nil || merged != want {
			t.Errorf("PlanMerged(%s) = %v, %v; want %v", plan, merged, err, want)
		}
	}
}

// The plans between rounds are the done or closed plan cards without a plan_closed row whose newest
// revision holds an outline. A plan whose newest revision dropped its outline, a running plan and a
// plan closed by its row are not between rounds.

// The plans awaiting their criteria are the done or failed plan cards without a plan_closed row
// whose newest revision names criteria and has no later round. The revision's integration card must
// be filed and every card final or merged. A cut integration card counts through its successor.

// A gate run's rows land on the integration card unless the card whose pull request it judged ended
// undelivered. A card's end that waits on a write's lock is seen by the write, so no row lands
// after the end.
func TestAGateRunsRowsAreRefusedOnceItsCardEndedUndelivered(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	const fin = "'2026-10-01T09:00:00Z'"
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, track, issue_number, finished_at, merge_commit) VALUES
		('g-int', 1, 0, 'closed', 'sf/r', 'agent', 'plan', 'direct', 1, `+fin+`, ''), ('g-open', 1, 0, 'in-review', 'sf/r', 'agent', 'plan', 'direct', 2, NULL, ''),
		('g-closed', 1, 0, 'closed', 'sf/r', 'agent', 'plan', 'direct', 3, `+fin+`, ''), ('g-failed', 1, 0, 'failed', 'sf/r', 'agent', 'plan', 'direct', 4, `+fin+`, ''),
		('g-done', 1, 0, 'done', 'sf/r', 'agent', 'plan', 'direct', 5, `+fin+`, ''), ('g-landed', 1, 0, 'done', 'sf/r', 'agent', 'plan', 'direct', 6, `+fin+`, 'm6'),
		('g-merged', 1, 0, 'merged', 'sf/r', 'agent', 'plan', 'direct', 7, `+fin+`, 'm7'), ('g-ending', 1, 0, 'in-review', 'sf/r', 'agent', 'plan', 'direct', 8, NULL, '')`); err != nil {
		t.Fatal(err)
	}
	for writer, want := range map[string]error{"g-open": nil, "g-closed": factoryd.ErrCardEnded, "g-failed": factoryd.ErrCardEnded, "g-done": factoryd.ErrCardEnded,
		"g-landed": nil, "g-merged": nil, "": nil} {
		row := []factoryd.CriterionVerdict{{Criterion: "c-" + writer, Verdict: "met", Kind: factoryd.CriterionTest}}
		if err := s.PutGateVerdicts(ctx, writer, "g-int", factoryd.CriteriaSourceGate, row, nil); !errors.Is(err, want) || (err == nil) != (want == nil) {
			t.Errorf("writer %q: err %v, want %v", writer, err, want)
		}
	}
	rows, err := s.CriteriaVerdicts(ctx, "g-int")
	var got []string
	for _, v := range rows {
		got = append(got, v.Criterion)
	}
	if err != nil || !slices.Equal(got, []string{"c-", "c-g-landed", "c-g-merged", "c-g-open"}) {
		t.Fatalf("rows %v, %v; want the open, landed and merged writers' and the one with no pull request", got, err)
	}
	if err := s.PutCriteriaVerdicts(ctx, "g-int", factoryd.CriteriaSourceApprover, "sebastian", []factoryd.CriterionVerdict{{Criterion: "c-g-open", Verdict: "met", Kind: factoryd.CriterionTest}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutGateVerdicts(ctx, "g-open", "g-int", factoryd.CriteriaSourceJudgement, []factoryd.CriterionVerdict{{Criterion: "j1", Verdict: "met", Kind: factoryd.CriterionJudgement}},
		[]string{"c-g-open", "c-g-landed"}); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.CriteriaVerdicts(ctx, "g-int")
	got = nil
	for _, v := range rows {
		got = append(got, v.Criterion+"/"+v.Source)
	}
	if want := []string{"c-/gate", "c-g-merged/gate", "c-g-open/approver", "j1/judgement"}; !slices.Equal(got, want) {
		t.Fatalf("rows after the drop %v, want %v", got, want)
	}

	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = 'closed', finished_at = now() WHERE id = 'g-ending'`); err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() {
		wrote <- s.PutGateVerdicts(ctx, "g-ending", "g-int", factoryd.CriteriaSourceGate, []factoryd.CriterionVerdict{{Criterion: "late", Verdict: "met", Kind: factoryd.CriterionTest}}, nil)
	}()
	select {
	case err := <-wrote:
		t.Fatalf("the write went past the card's open end: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-wrote; !errors.Is(err, factoryd.ErrCardEnded) {
		t.Fatalf("the write after the end: %v, want factoryd.ErrCardEnded", err)
	}
}

const g7PlanClosedBackfill = "factoryd/20261104100000_plan_closed_backfill.sql"

// The backfill closes, quietly, each plan without criteria whose cards are all done or closed, and
// a plan that kept its own close stays. Plans with a queued, failed or unfinished card, a newest
// revision holding criteria, or no card yet stay open. A second run adds nothing.

// The queued plans of a repository are those with a card in its merge queue or waiting in gate
// merge-queue, or waiting for approval out of the queue. A cut card counts through its successor. A
// card in review, in another queue, failed in the gate or direct does not count.
