package planning_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// questSignals records the plan_answered signals and fails them when err is set.
type questSignals struct {
	factoryd.Workflows
	got []string
	err error
}

func (s *questSignals) Signal(_ context.Context, id, name string, sig factoryd.TaskSignal) error {
	if s.err != nil {
		return s.err
	}
	s.got = append(s.got, fmt.Sprintf("%s %s %s revision %d index %d", id, name, sig.Author, sig.Revision, sig.Index))
	return nil
}

// questAsking stores plan task t-plan waiting on a pending plan request with
// the planner's two questions on revision 1.
func questAsking(w *world) {
	w.t.Helper()
	questWaiting(w, "t-plan", 20, "one")
	ctx := context.Background()
	if _, err := w.pg.PutPlanQuestions(ctx, "t-plan", 1, questQuestions()); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.pg.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalPlan, TaskID: "t-plan", Project: "sf/r"}); err != nil {
		w.t.Fatal(err)
	}
}

func questApproval(t *testing.T, w *world) factoryd.ApprovalRequest {
	t.Helper()
	for _, status := range []string{"pending", "denied"} {
		all, err := w.pg.ApprovalRequests(context.Background(), status)
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			return all[0]
		}
	}
	t.Fatal("no single approval request")
	return factoryd.ApprovalRequest{}
}

func TestAnswerPlanSignalsEachAnswerAndResolvesTheRequestAtTheLast(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questAsking(w)
	wf := &questSignals{}
	if err := factoryd.AnswerPlan(ctx, w.pg, wf, "t-plan", 1, 1, "", "60 seconds", "alice"); err != nil || questApproval(t, w).Status != "pending" {
		t.Fatalf("the first answer: %v, approval %+v", err, questApproval(t, w))
	}
	for idx, want := range map[int]error{1: factoryd.ErrAnswered, 3: kernel.ErrNotFound} {
		if err := factoryd.AnswerPlan(ctx, w.pg, wf, "t-plan", 1, idx, "", "5 minutes", "bob"); !errors.Is(err, want) {
			t.Fatalf("question %d: %v, want %v", idx, err, want)
		}
	}
	if err := factoryd.AnswerPlan(ctx, w.pg, wf, "t-plan", 1, 2, "", "7 days", "bob"); err != nil {
		t.Fatal(err)
	}
	if a := questApproval(t, w); a.Status != "denied" || a.DecidedBy != factoryd.FactoryDecider || a.DecisionNote != "superseded: the planner revises revision 1 with the answers" {
		t.Fatalf("the approval after the last answer %+v", a)
	}
	qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1)
	if qs[0].Answer != "60 seconds" || qs[0].AnsweredBy != "alice" || !slices.Equal(wf.got, []string{
		"t-plan plan_answered alice revision 1 index 1", "t-plan plan_answered bob revision 1 index 2"}) {
		t.Fatalf("questions %+v, signals %q", qs, wf.got)
	}
}

func TestAnswerPlanRefusesAStaleRevisionAndRecordsAnAnswerWhoseSignalFails(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questAsking(w)
	if _, err := w.pg.AddPlanRevision(ctx, "t-plan", questJSON(t, questPlan()), "sha-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.PutPlanQuestions(ctx, "t-plan", 2, questQuestions()[:1]); err != nil {
		t.Fatal(err)
	}
	wf := &questSignals{}
	err := factoryd.AnswerPlan(ctx, w.pg, wf, "t-plan", 1, 2, "", "30 days", "bob")
	if err == nil || err.Error() != "the plan changed to revision 2; reload" || len(wf.got) != 0 {
		t.Fatalf("a stale revision: %v, signals %q", err, wf.got)
	}
	if qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1); qs[1].Answer != "" {
		t.Fatalf("a stale answer was stored: %+v", qs[1])
	}
	wf.err = errors.New("temporal down")
	err = factoryd.AnswerPlan(ctx, w.pg, wf, "t-plan", 2, 1, "", "60 seconds", "alice")
	qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 2)
	if !errors.Is(err, factoryd.ErrAnswerUnsignalled) || err.Error() != "the answer is recorded, but the plan's workflow was not signalled: temporal down" ||
		qs[0].Answer != "60 seconds" || questApproval(t, w).Status != "pending" {
		t.Fatalf("a failed signal: %v, questions %+v, approval %+v", err, qs, questApproval(t, w))
	}
}

func TestAnswerPlanQuestionsRefusesABatchWithOneBadEntryAndStoresNone(t *testing.T) {
	for name, tc := range map[string]struct {
		answered []factoryd.PlanAnswer
		batch    []factoryd.PlanAnswer
		want     error
	}{
		"an answered question": {[]factoryd.PlanAnswer{{Idx: 1, Text: "60 seconds"}}, []factoryd.PlanAnswer{{Idx: 1, Text: "5 minutes"}, {Idx: 2, Text: "30 days"}}, factoryd.ErrAnswered},
		"an unknown idx":       {nil, []factoryd.PlanAnswer{{Idx: 2, Text: "30 days"}, {Idx: 3, Text: "weekly"}}, kernel.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := newWorld(t)
			questAsking(w)
			if tc.answered != nil {
				if err := factoryd.AnswerPlanQuestions(ctx, w.pg, &questSignals{}, "t-plan", 1, tc.answered, "alice"); err != nil {
					t.Fatal(err)
				}
			}
			wf := &questSignals{}
			signalsBefore := len(wf.got)
			err := factoryd.AnswerPlanQuestions(ctx, w.pg, wf, "t-plan", 1, tc.batch, "bob")
			if !errors.Is(err, tc.want) || len(wf.got) != signalsBefore {
				t.Fatalf("%v, signals %q, want %v and none", err, wf.got, tc.want)
			}
			qs, _ := w.pg.PlanQuestions(ctx, "t-plan", 1)
			open := questOpen(t, w, "t-plan", 1)
			if wantOpen := 2 - len(tc.answered); open != wantOpen || qs[1].Answer != "" || questApproval(t, w).Status != "pending" {
				t.Fatalf("questions %+v, %d open, approval %+v", qs, open, questApproval(t, w))
			}
		})
	}
}
