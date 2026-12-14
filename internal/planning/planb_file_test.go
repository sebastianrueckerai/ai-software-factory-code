package planning_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A revision whose cards form a cycle files none. The refusal is commented once
// and recorded, no request opens, and the next session gets it as a finding.
func TestRequestPlanRefusesACycleAndTheNextSessionGetsItAsAFinding(t *testing.T) {
	cycle := "plan: the dependencies form a cycle: links-api -> redirects -> links-api"
	t.Run("the activity", func(t *testing.T) {
		w := newWorld(t)
		plan := w.planbPlanTask("alice")
		w.planbEarlier(plan.ID)
		p := testPlan()
		p.Cards[1].DependsOn = []string{"redirects"}
		n := w.planbAdd(plan.ID, p, "")
		for range 2 {
			if ref := w.planbRequest(plan.ID, n); !slices.Equal(ref.Refused, []string{cycle}) || len(ref.Filed) != 0 || ref.Revision != n {
				t.Fatalf("ref %+v", ref)
			}
		}
		is := w.f.Issue(repo, plan.IssueNumber)
		want := fmt.Sprintf("Revision %d files no cards. The planner was told:\n\n- %s", n, cycle)
		if len(is.Comments) != 1 || is.Comments[0].Body != want || w.f.Issue(repo, plan.IssueNumber+1) != nil || len(w.wf.startedIDs()) != 0 {
			t.Errorf("comments %v, issue after the plan %v, started %v; want the one comment %q and no card filed", w.planbComments(plan), w.f.Issue(repo, plan.IssueNumber+1), w.wf.startedIDs(), want)
		}
		approvals, _ := w.pg.ApprovalRequests(context.Background(), "pending")
		if got := w.task(plan.ID); len(approvals) != 0 || got.Status != "running" {
			t.Errorf("approvals %+v, plan task %s; want none, running", approvals, got.Status)
		}
		refusal := fmt.Sprintf("plan_refused [%s]", cycle)
		if steps := w.planbPlanSteps(plan.ID); !slices.Equal(steps, []string{refusal, refusal}) {
			t.Errorf("steps %v", steps)
		}
	})
	t.Run("the workflow", func(t *testing.T) {
		w := newWorld(t)
		plan := w.planbPlanTask("alice")
		w.planbEarlier(plan.ID)
		p := testPlan()
		p.Cards[1].DependsOn = []string{"redirects"}
		r := w.planbRunOf(plan.ID)
		r.planner(planbSessionTime, r.planbStores(p), r.planbStores(planbPlanN(2)))
		if final := r.run(); final != "done" {
			t.Fatalf("final %q, want done", final)
		}
		if got := w.planbFinal(plan.ID); got != "done: plan revision 3 filed 4 cards" {
			t.Errorf("final %q", got)
		}
		if want := [][]string{nil, {cycle}}; !planbEqual(r.planbGiven(), want) {
			t.Errorf("planner sessions were given %q, want %q", r.planbGiven(), want)
		}
		if got := w.planbAsks(plan.ID); len(got) != 0 {
			t.Errorf("questions put to a human %q, want none", got)
		}
	})
}

// A re-file identical to a confirmed revision still asks its confirmation, and the
// factory answers it at once, naming the earlier revision. No one is poked and the
// cards file. A changed spec asks, and its case climbs to its face.
func TestRequestPlanAnswersAnIdenticalRefilesConfirmationItself(t *testing.T) {
	drifted := testPlan()
	drifted.Spec.Outcome = "  A link shortener:\n links  with slugs that redirect and count clicks.\n"
	drifted.Criteria[0].Expected = "201 and the row\tin the store "
	changed := testPlan()
	changed.Spec.Outcome = "A link shortener: links with slugs that redirect."
	const answer = "the same plan as revision 5, confirmed there"
	for _, tc := range []struct {
		name string
		six  factoryd.Plan
		same bool
	}{
		{"the same text", testPlan(), true},
		{"the same text, its whitespace drifted", drifted, true},
		{"a changed spec", changed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w := newWorld(t)
			plan := w.planbPlanTask("alice")
			for n := 1; n <= 6; n++ {
				p := testPlan()
				if n == 6 {
					p = tc.six
				}
				if got := w.planbAdd(plan.ID, p, fmt.Sprintf("sha-%d", n)); got != n {
					t.Fatalf("revision %d: %d", n, got)
				}
			}
			w.planbAnswerFirst(plan.ID, 5, factoryd.DecisionConfirm, "")
			ref := w.planbRequest(plan.ID, 6)
			qs, _ := w.pg.PlanQuestions(ctx, plan.ID, 6)
			open, _ := w.pg.OpenPlanQuestions(ctx, plan.ID, 6)
			asked := w.planbEvents(plan.ID, factoryd.EventQuestionAsked)
			answered := w.planbEvents(plan.ID, factoryd.EventPlanQuestionAnswered)
			if len(qs) != 1 || qs[0].Kind != factoryd.QuestionConfirmation || len(asked) != 1 || asked[0].Detail["kind"] != factoryd.QuestionConfirmation || asked[0].Detail["revision"] != float64(6) {
				t.Fatalf("questions %+v, asked rows %+v; want revision 6's confirmation asked", qs, asked)
			}
			_, poked := factoryd.PokeOf(asked[0], w.task(plan.ID), kernel.Task{})
			if !tc.same {
				if qs[0].Decision != "" || open != 1 || poked || asked[0].Detail["settled"] != nil || len(answered) != 0 || len(ref.Filed) != 0 || ref.Comment == 0 {
					t.Fatalf("confirmation %+v, open %d, poked %v, ask %v, answers %+v, ref %+v; want it asked, its case to climb to its face", qs[0], open, poked, asked[0].Detail, answered, ref)
				}
				return
			}
			if asked[0].Detail["settled"] != answer {
				t.Fatalf("ask row %v, want it settled with %q", asked[0].Detail, answer)
			}
			if q := qs[0]; q.Decision != factoryd.DecisionConfirm || q.Answer != answer || q.AnsweredBy != factoryd.FactoryDecider || open != 0 {
				t.Fatalf("confirmation %+v, open %d; want it confirmed by the factory: %q", q, open, answer)
			}
			if poked {
				t.Fatalf("the ask %+v pokes the inbox, want no poke for a confirmation the factory answered", asked[0])
			}
			want := map[string]any{"revision": float64(6), "index": float64(1), "answer": answer, "decision": factoryd.DecisionConfirm}
			if len(answered) != 1 || answered[0].Actor != factoryd.FactoryDecider || answered[0].Via != factoryd.ViaFactoryd || !reflect.DeepEqual(answered[0].Detail, want) ||
				answered[0].TaskID != plan.ID || answered[0].IssueNumber != plan.IssueNumber {
				t.Fatalf("answer rows %+v, want the factory's %v on %s", answered, want, plan.ID)
			}
			approvals, _ := w.pg.ApprovalRequests(ctx, "pending")
			if len(ref.Filed) != 4 || len(approvals) != 0 {
				t.Fatalf("ref %+v, approvals %+v; want the four cards filed and no human asked", ref, approvals)
			}
		})
	}
}

// planbSweepFails is a store whose hold-out sweep fails its first fails
// calls: the step after a confirmation's answer is stored.
type planbSweepFails struct {
	*factoryd.PGStore
	fails int
}

func (s *planbSweepFails) SweepPlanProofs(ctx context.Context, id string) error {
	if s.fails > 0 {
		s.fails--
		return errors.New("the store is down")
	}
	return s.PGStore.SweepPlanProofs(ctx, id)
}

// planbRefileOfConfirmed is a plan task whose revision 1 a human confirmed and
// whose revision 2 holds the same plan.
func (w *world) planbRefileOfConfirmed() kernel.Task {
	plan := w.planbPlanTask("alice")
	w.planbAdd(plan.ID, testPlan(), "sha-1")
	w.planbAdd(plan.ID, testPlan(), "sha-2")
	w.planbAnswerFirst(plan.ID, 1, factoryd.DecisionConfirm, "")
	return plan
}

// The identical re-file's answer row survives a retry: a filing that fails after
// storing the factory's answer writes no row, the retry writes it, and a third
// filing writes no second one.
func TestAskConfirmationWritesTheFactorysAnswerRowOnceAcrossARetry(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	plan := w.planbRefileOfConfirmed()
	w.planbCompletion(&planbSweepFails{PGStore: w.pg, fails: 1})
	if err := w.runner.AskConfirmation(ctx, w.task(plan.ID), 2, testPlan()); err == nil || !strings.Contains(err.Error(), "the store is down") {
		t.Fatalf("the first filing: %v, want the sweep's failure", err)
	}
	if rows := w.planbEvents(plan.ID, factoryd.EventPlanQuestionAnswered); len(rows) != 0 {
		t.Fatalf("answer rows %+v after the failed filing, want none yet", rows)
	}
	for range 2 {
		if err := w.runner.AskConfirmation(ctx, w.task(plan.ID), 2, testPlan()); err != nil {
			t.Fatalf("the retry: %v", err)
		}
	}
	want := map[string]any{"revision": float64(2), "index": float64(1), "answer": "the same plan as revision 1, confirmed there", "decision": factoryd.DecisionConfirm}
	rows := w.planbEvents(plan.ID, factoryd.EventPlanQuestionAnswered)
	if len(rows) != 1 || rows[0].Actor != factoryd.FactoryDecider || !reflect.DeepEqual(rows[0].Detail, want) {
		t.Fatalf("answer rows %+v, want the factory's one %v", rows, want)
	}
	if asks := w.planbEvents(plan.ID, factoryd.EventQuestionAsked); len(asks) != 1 {
		t.Fatalf("ask rows %+v, want the one the first filing wrote", asks)
	}
}

// A human who answered the identical re-file's confirmation between a filing and its
// retry keeps the answer. The row is the console's, not the factory's, so the retry
// writes none.
func TestAskConfirmationLeavesAHumansAnswerStanding(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	plan := w.planbRefileOfConfirmed()
	w.planbAnswerFirst(plan.ID, 2, factoryd.DecisionRevise, "split the web card")
	if err := w.runner.AskConfirmation(ctx, w.task(plan.ID), 2, testPlan()); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	qs, _ := w.pg.PlanQuestions(ctx, plan.ID, 2)
	if len(qs) != 1 || qs[0].Decision != factoryd.DecisionRevise || qs[0].Answer != "split the web card" || qs[0].AnsweredBy != "alice" {
		t.Fatalf("confirmation %+v, want alice's revise standing", qs)
	}
	if rows := w.planbEvents(plan.ID, factoryd.EventPlanQuestionAnswered); len(rows) != 0 {
		t.Fatalf("answer rows %+v, want none from the factory", rows)
	}
}
