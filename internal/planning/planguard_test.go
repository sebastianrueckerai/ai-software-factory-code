package planning_test

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	humanConfirmButton = "made with Confirm the plan on the plan's card."
	belowFullAutoWord  = "below full auto is the human's"
	offMainWord        = "takes merged work off main"
)

// planWorld is the world with project linkshort at autonomy (a project at
// full auto is autonomous with the merge rule auto), plan t1 holding one
// revision that takes off the cards of takeOff off main, and the plan's
// confirmation case at the human, which the check-in handed up (its one
// step).
func planWorld(t *testing.T, autonomy string, takeOff []string, kind factoryd.CaseKind) (*world, factoryd.Case) {
	t.Helper()
	ctx := context.Background()
	w := newWorld(t)
	if _, err := w.pg.DB().ExecContext(ctx, `DELETE FROM plan_proofs`); err != nil {
		t.Fatal(err)
	}
	name, p, ok := w.version.Tree.ProjectOf(repo)
	if !ok {
		t.Fatalf("no project for %s", repo)
	}
	p.Autonomy, p.MergeRule = autonomy, policy.MergeHuman
	if autonomy == policy.AutonomyFullAuto {
		p.Autonomy, p.MergeRule = policy.AutonomyAutonomous, policy.MergeAuto
	}
	tree := w.version.Tree
	tree.Projects = maps.Clone(tree.Projects)
	tree.Projects[name] = p
	v := policy.Version{ID: w.version.ID, Tree: tree}
	w.cfg.Policy = func() policy.Version { return v }
	w.build()
	w.depsLabels()
	is := w.f.AddIssue(repo, "alice", "Link shortener", "Build it.")
	w.create(kernel.Task{ID: "t1", Kind: "agent", Status: "waiting-human", Track: policy.TrackPlan, Process: "spec", Repository: repo,
		IssueNumber: is.Number, Author: "alice", Objective: "Link shortener\n\nBuild it.", BudgetEUR: 2})
	raw, _ := json.Marshal(factoryd.Plan{TakeOffMain: takeOff})
	if _, err := w.pg.AddPlanRevision(ctx, "t1", raw, "r1"); err != nil {
		t.Fatal(err)
	}
	c, _, err := w.pg.OpenCase(ctx, factoryd.Case{TaskID: "t1", Repository: repo, Kind: kind, StateKey: "plan-1",
		Facts: map[string]any{"revision": float64(1), "index": float64(1)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 1, Actor: kernel.CheckinDecider, Found: "the plan waits", Outcome: factoryd.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.ToHuman(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	return w, c
}

// Act asks the guard for a plan's ask: refused for rung 1 at every level and
// for rung 2 below full auto or on a revision that takes work off main, each
// naming the human's press. At full auto on a revision that takes nothing
// off main rung 2 passes. A question follows the same rule.
func TestActAsksThePlanAnswerGuard(t *testing.T) {
	for _, c := range []struct {
		name, autonomy string
		kind           factoryd.CaseKind
		rung           int
		takeOff        []string
		want           string
	}{
		{"confirmation at full auto", policy.AutonomyFullAuto, factoryd.CasePlanConfirmation, 2, nil, ""},
		{"confirmation taking work off main", policy.AutonomyFullAuto, factoryd.CasePlanConfirmation, 2, []string{"api"}, offMainWord},
		{"confirmation at autonomous", policy.AutonomyAutonomous, factoryd.CasePlanConfirmation, 2, nil, humanConfirmButton},
		{"confirmation at assisted", policy.AutonomyAssisted, factoryd.CasePlanConfirmation, 2, nil, humanConfirmButton},
		{"question at full auto", policy.AutonomyFullAuto, factoryd.CasePlanQuestion, 2, nil, ""},
		{"question at autonomous", policy.AutonomyAutonomous, factoryd.CasePlanQuestion, 2, nil, belowFullAutoWord},
		{"rung 1's confirmation at full auto", policy.AutonomyFullAuto, factoryd.CasePlanConfirmation, 1, nil, "The check-in decides no plan answer"},
		{"rung 1's question at full auto", policy.AutonomyFullAuto, factoryd.CasePlanQuestion, 1, nil, "The check-in decides no plan answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, k := planWorld(t, c.autonomy, c.takeOff, c.kind)
			by := kernel.ChatUser
			if c.rung != 2 {
				by = kernel.CheckinDecider
				if _, err := w.pg.AppendCaseStep(context.Background(), factoryd.CaseStep{CaseID: k.ID, Rung: 1, Actor: by}); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := w.pg.CaseSteps(context.Background(), k.ID)
			_, err := w.runner.Act(context.Background(), factoryd.ActInput{TaskID: "t1", CaseID: k.ID, By: by, Rung: c.rung,
				Res: factoryd.Resolution{Action: factoryd.ActNote, Note: "x"}})
			steps, _ := w.pg.CaseSteps(context.Background(), k.ID)
			still := w.case_(k.ID).Status
			if c.want == "" {
				if err != nil || len(steps) != len(before)+1 || steps[len(before)].Rung != 2 || still != factoryd.CaseAtHuman {
					t.Errorf("Act = %v, steps %+v, case %s; want the note recorded after the check-in's step, the case left at the human", err, steps, still)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) || len(steps) != len(before) {
				t.Errorf("Act = %v, steps %+v; want the refusal with %q and nothing recorded", err, steps, c.want)
			}
		})
	}
}

// A confirmation whose revision cannot be read is refused as one that takes
// work off main.
func TestActRefusesAConfirmationWhoseRevisionIsGone(t *testing.T) {
	w, k := planWorld(t, policy.AutonomyFullAuto, nil, factoryd.CasePlanConfirmation)
	if _, err := w.pg.DB().ExecContext(context.Background(), `DELETE FROM plan_revisions WHERE task_id = 't1'`); err != nil {
		t.Fatal(err)
	}
	_, err := w.runner.Act(context.Background(), factoryd.ActInput{TaskID: "t1", CaseID: k.ID, By: kernel.ChatUser, Rung: 2,
		Res: factoryd.Resolution{Action: factoryd.ActNote, Note: "x"}})
	if err == nil || !strings.Contains(err.Error(), offMainWord) {
		t.Fatalf("Act = %v, want the refusal naming %q", err, offMainWord)
	}
}

// A replan that takes merged work off main is the human's through Act too:
// refused for rung 2 at every level.
func TestActRefusesAnAgentsReplanOffMain(t *testing.T) {
	const why = "A replan that takes merged work off main is the human's, made with the off-main box of the card's Send back to the planner."
	args := map[string]any{"off_main": true}
	for _, autonomy := range []string{policy.AutonomyManual, policy.AutonomyAssisted, policy.AutonomyAutonomous, policy.AutonomyFullAuto} {
		w, k := planWorld(t, autonomy, nil, factoryd.CaseSessionCap)
		_, err := w.runner.Act(context.Background(), factoryd.ActInput{TaskID: "t1", CaseID: k.ID, By: kernel.ChatUser, Rung: 2,
			Res: factoryd.Resolution{Action: factoryd.ActReplan, Note: "the plan is wrong", Args: args}})
		steps, _ := w.pg.CaseSteps(context.Background(), k.ID)
		if err == nil || !strings.HasPrefix(err.Error(), why) || !strings.Contains(err.Error(), "attach_analysis") || len(steps) != 1 {
			t.Errorf("rung 2 at %s: Act = %v, steps %v; want the refusal naming attach_analysis, nothing recorded", autonomy, err, steps)
		}
	}
}

// case_ is case id as the store holds it.
func (w *world) case_(id int64) factoryd.Case {
	w.t.Helper()
	c, err := w.pg.CaseByID(context.Background(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}
