package factoryd

import (
	"context"
	"testing"
)

const caseTask = "t1410"

// cardCaseStore is caseEventStore on database name.
func cardCaseStore(t *testing.T, name string) *PGStore {
	t.Helper()
	ctx := context.Background()
	s := pgStore(t, name, `TRUNCATE cases, events, intake_events, tasks, approval_requests, plan_revisions, plan_questions CASCADE`)
	if err := s.CreateTask(ctx, Task{ID: caseTask, Kind: "agent", Status: "waiting-human", Objective: "x", Repository: "sf/r",
		IssueNumber: 1410, Track: "direct", BudgetEUR: 5}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return s
}

func caseByID(t *testing.T, s *PGStore, id int64) Case {
	t.Helper()
	c, err := s.CaseByID(context.Background(), id)
	if err != nil {
		t.Fatalf("CaseByID %d: %v", id, err)
	}
	return c
}

func caseStepsOf(t *testing.T, s *PGStore, id int64) []CaseStep {
	t.Helper()
	steps, err := s.CaseSteps(context.Background(), id)
	if err != nil {
		t.Fatalf("CaseSteps %d: %v", id, err)
	}
	return steps
}
