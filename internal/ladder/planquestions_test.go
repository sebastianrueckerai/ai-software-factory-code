package ladder_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// atLevel puts the project at the autonomy state: the level is read when
// Act answers.
func atLevel(w *world, level string) {
	w.t.Helper()
	w.reTree(func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		switch level {
		case policy.AutonomyFullAuto:
			p.Autonomy, p.MergeRule = policy.AutonomyAutonomous, policy.MergeAuto
		default:
			p.Autonomy = level
			p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		}
		tree.Projects[demoProject] = p
	})
}

// A rung 2 retry proposes at assisted and manual autonomy, naming the
// replacement and asking the human with it preselected; above, the same
// answer files the replacement and resolves the case.
func TestARetryProposesAtAssistedAndRunsAbove(t *testing.T) {
	for _, level := range []string{policy.AutonomyAssisted, policy.AutonomyAutonomous} {
		t.Run(level, func(t *testing.T) {
			w, failed := depWorld(t)
			atLevel(w, level)
			ctx := w.t.Context()
			w.depStop("t-a", failed.Number)
			again := plans.RetryID("t-a")
			w.exec(`UPDATE tasks SET status = 'failed', finished_at = clock_timestamp() WHERE id = $1`, again)
			card, _, err := w.pg.Task(ctx, again)
			if err != nil {
				t.Fatal(err)
			}
			out := w.rung2Up("t-b", w.depStop(again, card.IssueNumber))
			res, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-b", CaseID: out.CaseID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2,
				Res: cases.Resolution{Action: cases.ActRetry, Args: map[string]any{"task_id": again}, Note: "the dependency failed on a cap"}})
			if err != nil {
				t.Fatal(err)
			}
			if level == policy.AutonomyAssisted {
				if !res.Proposed || res.Case.Status != cases.CaseAtHuman {
					t.Fatalf("the retry at %s = %+v, want it proposed with the case at the human", level, res)
				}
				face := w.faceOf(w.caseByID(out.CaseID))
				if pre, _ := face["preselected"].(map[string]any); pre == nil || pre["action"] != cases.ActRetry {
					t.Fatalf("the face %+v, want the retry preselected", face)
				}
				return
			}
			if res.Proposed || res.Case.Status != cases.CaseResolved {
				t.Fatalf("the retry at %s = %+v, want the replacement filed and the case resolved", level, res)
			}
			if _, ok, err := w.pg.Task(ctx, plans.RetryID(again)); err != nil || !ok {
				t.Fatalf("the replacement of %s stands nowhere: %v", again, err)
			}
		})
	}
}

// Manual proposes as assisted does and full auto runs as autonomous does; a
// rung-only action runs at every level.
func TestProposesByAutonomyState(t *testing.T) {
	for state, want := range map[string]bool{policy.AutonomyManual: true, policy.AutonomyAssisted: true, policy.AutonomyAutonomous: false, policy.AutonomyFullAuto: false} {
		if got := factoryd.Proposes(state, cases.ActRetry); got != want {
			t.Errorf("Proposes(%s, retry) = %v, want %v", state, got, want)
		}
		if factoryd.Proposes(state, cases.ActRouteApproval) {
			t.Errorf("Proposes(%s, route_approval) = true, want a rung-only action to run", state)
		}
	}
}
