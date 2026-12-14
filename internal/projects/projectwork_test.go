package projects_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// EndProjectWork closes the project's running chat, withdraws its live
// cases and writes a plan_closed row for each plan without one, so the
// daemon's passes stop visiting it; a dry run lists the same and changes
// nothing, a second run finds nothing, and another project is untouched.
func TestEndingAProjectsWorkClosesItsChatWithdrawsItsCasesAndClosesItsPlans(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "removal", "TRUNCATE tasks, events, cases, plan_revisions CASCADE")
	now := time.Now()
	for _, tk := range []kernel.Task{
		{ID: "t-plan", Repository: "sf/a", Kind: "agent", Status: "done", Objective: "p", Track: "plan"},
		{ID: "t-plan-closed", Repository: "sf/a", Kind: "agent", Status: "closed", Objective: "p", Track: "plan"},
		{ID: "t-plan-b", Repository: "sf/b", Kind: "agent", Status: "done", Objective: "p", Track: "plan"},
	} {
		if err := s.InsertTask(ctx, tk, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddPlanRevision(ctx, tk.ID, json.RawMessage(`{"summary": "x"}`), "s-"+tk.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ('sf/a', 't-plan-closed', 'plan_closed', 'factoryd', 'factoryd', '{"criteria": 1}')`); err != nil {
		t.Fatal(err)
	}
	chatA, err := s.EnsureChatTask(ctx, "a", "sf/a", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	chatB, err := s.EnsureChatTask(ctx, "b", "sf/b", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	caseA, _, err := s.OpenCase(ctx, factoryd.Case{TaskID: "t-plan", Repository: "sf/a", Kind: factoryd.CasePlanCriteria, StateKey: "k", Problem: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.OpenCase(ctx, factoryd.Case{TaskID: "t-plan-b", Repository: "sf/b", Kind: factoryd.CasePlanCriteria, StateKey: "k", Problem: "p"}); err != nil {
		t.Fatal(err)
	}
	state := func() (chat string, live int, closed bool) {
		got, _, err := s.Task(ctx, chatA.ID)
		if err != nil {
			t.Fatal(err)
		}
		cases, err := s.OpenCasesIn(ctx, "sf/a")
		if err != nil {
			t.Fatal(err)
		}
		_, closed, err = s.PlanClosed(ctx, "t-plan")
		if err != nil {
			t.Fatal(err)
		}
		return got.Status, len(cases), closed
	}

	for _, dry := range []bool{true, false} {
		w, err := s.EndProjectWork(ctx, "sf/a", factoryd.RemovedReason, dry)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.Chats, []string{chatA.ID}) || len(w.Cases) != 1 || w.Cases[0].ID != caseA.ID || !slices.Equal(w.Plans, []string{"t-plan"}) {
			t.Fatalf("dry %v: work %+v; want chat %s, case %d, plan t-plan", dry, w, chatA.ID, caseA.ID)
		}
		chat, live, closed := state()
		if dry && (chat != "running" || live != 1 || closed) {
			t.Fatalf("the dry run changed: chat %s, live cases %d, plan closed %v", chat, live, closed)
		}
		if !dry && (chat != "closed" || live != 0 || !closed) {
			t.Fatalf("after the run: chat %s, live cases %d, plan closed %v; want closed, 0, true", chat, live, closed)
		}
	}
	if w, err := s.EndProjectWork(ctx, "sf/a", factoryd.RemovedReason, false); err != nil || len(w.Chats)+len(w.Cases)+len(w.Plans) != 0 {
		t.Fatalf("second run: %+v, %v; want nothing", w, err)
	}
	b, _, err := s.Task(ctx, chatB.ID)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := s.OpenCasesIn(ctx, "sf/b")
	if err != nil {
		t.Fatal(err)
	}
	if _, closed, err := s.PlanClosed(ctx, "t-plan-b"); err != nil || closed || b.Status != "running" || len(cases) != 1 {
		t.Fatalf("another project changed: chat %s, live cases %d, plan closed %v (%v)", b.Status, len(cases), closed, err)
	}
}

// A removal retires the rows of the project's registration: they keep
// their history under the key <repository>@removed-<time>, which no
// registration holds. Registered again, the project's issue #2 reaches no
// card of the old registration, the heal pass opens no case from the old
// plan's pending ask, and the old rows stay readable by id. Another
// project's rows keep their key.
func TestRetiringAProjectsRowsKeepsThemUnderAKeyNoRegistrationHolds(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "removal", "TRUNCATE tasks, events, cases, plan_revisions, approval_requests, routine_state CASCADE")
	for _, tk := range []kernel.Task{
		{ID: "t-old-plan", Repository: "sf/a", IssueNumber: 2, Kind: "agent", Status: "closed", Objective: "p", Track: "plan"},
		{ID: "t-chat-a-2026-12", Repository: "sf/a", Kind: factoryd.KindChat, Status: "closed", Objective: "chat"},
		{ID: "t-b-plan", Repository: "sf/b", IssueNumber: 2, Kind: "agent", Status: "closed", Objective: "p", Track: "plan"},
	} {
		if err := s.InsertTask(ctx, tk, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddPlanRevision(ctx, "t-old-plan", json.RawMessage(`{"summary": "x"}`), "s-old"); err != nil {
		t.Fatal(err)
	}
	db := s.DB()
	if _, err := db.ExecContext(ctx, `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ('sf/a', 't-old-plan', 'plan_closed', 'factoryd', 'factoryd', '{"criteria": 0}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO routine_state (project, routine) VALUES ('a', 'nightly'), ('b', 'nightly')`); err != nil {
		t.Fatal(err)
	}
	ask, err := s.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalCriteriaRerun, TaskID: "t-old-plan", Project: "sf/a"})
	if err != nil {
		t.Fatal(err)
	}
	// the old plan's ask of 03:21, pending past the removal
	if _, err := db.ExecContext(ctx, `UPDATE approval_requests SET created_at = now() - interval '3 hours' WHERE id = $1`, ask); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.TaskByIssue(ctx, "sf/a", 2); err != nil || !ok || got.ID != "t-old-plan" {
		t.Fatalf("before the removal TaskByIssue(sf/a, 2) = %s, %v, %v; want t-old-plan", got.ID, ok, err)
	}

	at := time.Date(2026, 12, 10, 4, 3, 26, 0, time.UTC)
	n, err := s.RetireProjectRows(ctx, "a", "sf/a", at)
	if err != nil {
		t.Fatal(err)
	}
	// two cards, one event, one approval request, one routine_state row
	if n != 5 {
		t.Fatalf("retired %d rows; want 5", n)
	}
	if n, err := s.RetireProjectRows(ctx, "a", "sf/a", at.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("a second retirement = %d, %v; want 0", n, err)
	}

	if got, ok, err := s.TaskByIssue(ctx, "sf/a", 2); err != nil || ok {
		t.Fatalf("after the removal TaskByIssue(sf/a, 2) = %s, %v, %v; want no card", got.ID, ok, err)
	}
	r, err := s.ReconcileCases(ctx, "sf/a")
	if err != nil {
		t.Fatal(err)
	}
	if r != (factoryd.CaseHealReport{}) {
		t.Fatalf("heal of the new registration: %+v; want nothing", r)
	}
	if cases, err := s.CasesOf(ctx, "t-old-plan"); err != nil || len(cases) != 0 {
		t.Fatalf("cases of the old plan: %v, %v; want none", cases, err)
	}
	if err := s.InsertTask(ctx, kernel.Task{ID: "t-new", Repository: "sf/a", IssueNumber: 2, Kind: "agent", Status: "running", Objective: "n", Track: "direct"}, ""); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.TaskByIssue(ctx, "sf/a", 2); err != nil || !ok || got.ID != "t-new" {
		t.Fatalf("the new issue #2 = %s, %v, %v; want t-new", got.ID, ok, err)
	}

	const key = "sf/a@removed-20261210T040326Z"
	for _, id := range []string{"t-old-plan", "t-chat-a-2026-12"} {
		if got, ok, err := s.Task(ctx, id); err != nil || !ok || got.Repository != key {
			t.Fatalf("card %s: %q, %v, %v; want it kept under %s", id, got.Repository, ok, err, key)
		}
	}
	var project, event, routine string
	if err := db.QueryRowContext(ctx, `SELECT project FROM approval_requests WHERE id = $1`, ask).Scan(&project); err != nil || project != key {
		t.Fatalf("approval request: %q, %v; want %s", project, err, key)
	}
	if err := db.QueryRowContext(ctx, `SELECT repository FROM events WHERE task_id = 't-old-plan'`).Scan(&event); err != nil || event != key {
		t.Fatalf("plan_closed: %q, %v; want %s", event, err, key)
	}
	if err := db.QueryRowContext(ctx, `SELECT string_agg(project, ',' ORDER BY project) FROM routine_state`).Scan(&routine); err != nil || routine != "a@removed-20261210T040326Z,b" {
		t.Fatalf("routine_state: %q, %v; want a@removed-20261210T040326Z,b", routine, err)
	}
	if got, ok, err := s.TaskByIssue(ctx, "sf/b", 2); err != nil || !ok || got.ID != "t-b-plan" {
		t.Fatalf("another project's issue #2 = %s, %v, %v; want t-b-plan", got.ID, ok, err)
	}
}
