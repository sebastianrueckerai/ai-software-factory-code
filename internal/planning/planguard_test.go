package planning_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// planWorld is the world with project linkshort at autonomy (a project at
// full auto is autonomous with the merge rule auto), plan t1 holding one
// revision that takes off the cards of takeOff off main, and the plan's
// confirmation case at the human, which the check-in handed up (its one
// step).
func planWorld(t *testing.T, autonomy string, takeOff []string, kind casekinds.CaseKind) (*world, cases.Case) {
	t.Helper()
	ctx := context.Background()
	w := newWorld(t)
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
	raw, _ := json.Marshal(plans.Plan{TakeOffMain: takeOff})
	if _, err := w.pg.AddPlanRevision(ctx, "t1", raw, "r1"); err != nil {
		t.Fatal(err)
	}
	c, _, err := w.pg.OpenCase(ctx, cases.Case{TaskID: "t1", Repository: repo, Kind: kind, StateKey: "plan-1",
		Facts: map[string]any{"revision": float64(1), "index": float64(1)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 1, Actor: kernel.CheckinDecider, Found: "the plan waits", Outcome: cases.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.ToHuman(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	return w, c
}

// The rule for who answers a plan's questions: rung 1 never; rung 2 only at
// full auto, and a confirmation not on a revision that takes work off main;
// a change of the spec's outcome past what was asked the human alone.
func TestPlanAnswerRefusal(t *testing.T) {
	for _, c := range []struct {
		name       string
		rung       int
		autonomy   string
		confirming bool
		off        bool
		outcome    bool
		refused    bool
	}{
		{"confirmation at full auto", 2, policy.AutonomyFullAuto, true, false, false, false},
		{"confirmation taking work off main", 2, policy.AutonomyFullAuto, true, true, false, true},
		{"confirmation at autonomous", 2, policy.AutonomyAutonomous, true, false, false, true},
		{"confirmation at assisted", 2, policy.AutonomyAssisted, true, false, false, true},
		{"question at full auto", 2, policy.AutonomyFullAuto, false, false, false, false},
		{"question at autonomous", 2, policy.AutonomyAutonomous, false, false, false, true},
		{"rung 1's confirmation at full auto", 1, policy.AutonomyFullAuto, true, false, false, true},
		{"rung 1's question at full auto", 1, policy.AutonomyFullAuto, false, false, false, true},
		{"outcome change at full auto", 2, policy.AutonomyFullAuto, false, false, true, true},
		{"rung 1's outcome change at full auto", 1, policy.AutonomyFullAuto, false, false, true, true},
		{"the human's outcome change at manual", 3, policy.AutonomyManual, false, false, true, false},
	} {
		if got := plans.PlanAnswerRefusal(c.rung, c.autonomy, c.confirming, c.off, c.outcome, true) != ""; got != c.refused {
			t.Errorf("%s: refused = %v, want %v", c.name, got, c.refused)
		}
	}
}

// An intent question is the agent's at full auto unless its change lines
// say the outcome changed; below full auto every plan answer is the
// human's, and the refusal names the outcome only for an outcome change.
func TestAnIntentQuestionIsTheHumansOnlyWhenTheOutcomeChanged(t *testing.T) {
	const outcomeWhy = "Whether the plan keeps a change of the spec's outcome past what was asked is the human's decision, made on the plan's card. " +
		"Hand the case up with your analysis and the option you recommend (`hand_up`)."
	const belowWhy = "A plan's answer below full auto is the human's, made on the plan's card with its choices or its Ask for changes. " +
		"Hand the case up with your analysis and the option you recommend (`hand_up`)."
	criteria := plans.PlanQuestion{Kind: plans.QuestionIntent, Change: []string{"criterion skipped_counted added", "stage two added"}}
	outcome := plans.PlanQuestion{Kind: plans.QuestionIntent, Change: []string{plans.OutcomeChanged, "criterion skipped_counted added"}}
	confirmation := plans.PlanQuestion{Kind: plans.QuestionConfirmation, Change: []string{plans.OutcomeChanged}}
	for _, c := range []struct {
		name     string
		q        plans.PlanQuestion
		autonomy string
		want     string
	}{
		{"a criteria change at full auto", criteria, policy.AutonomyFullAuto, ""},
		{"an outcome change at full auto", outcome, policy.AutonomyFullAuto, outcomeWhy},
		{"a confirmation that changes the outcome at full auto", confirmation, policy.AutonomyFullAuto, outcomeWhy},
		{"a criteria change at autonomous", criteria, policy.AutonomyAutonomous, belowWhy},
		{"an outcome change at autonomous", outcome, policy.AutonomyAutonomous, outcomeWhy},
	} {
		if got := plans.PlanAnswerRefusal(2, c.autonomy, false, false, c.q.ChangesOutcome(), true); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The wiring: Act reads the revision's take-off from the store and refuses a
// rung-2 confirmation of a revision that takes work off main, even at full
// auto, recording nothing and leaving the case at the human.
func TestActRefusesAPlanConfirmationThatTakesWorkOffMain(t *testing.T) {
	ctx := context.Background()
	w, k := planWorld(t, policy.AutonomyFullAuto, []string{"api"}, casekinds.CasePlanConfirmation)
	before, _ := w.pg.CaseSteps(ctx, k.ID)
	_, err := w.runner.Act(ctx, factoryd.ActInput{TaskID: "t1", CaseID: k.ID, By: kernel.ChatUser, Rung: 2,
		Res: cases.Resolution{Action: cases.ActNote, Note: "x"}})
	steps, _ := w.pg.CaseSteps(ctx, k.ID)
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || len(steps) != len(before) || w.case_(k.ID).Status != cases.CaseAtHuman {
		t.Errorf("Act = %v, %d steps after %d, case %s; want a refusal, nothing recorded, the case at the human", err, len(steps), len(before), w.case_(k.ID).Status)
	}
}

// case_ is case id as the store holds it.
func (w *world) case_(id int64) cases.Case {
	w.t.Helper()
	c, err := w.pg.CaseByID(context.Background(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

// The step a refusal ends with is the tool that works in the turn it is
// shown in: hand_up in a case's wake, attach_analysis in any other turn.
func TestAPlanRefusalNamesTheDoorOfItsTurn(t *testing.T) {
	for _, c := range []struct {
		caseWake  bool
		has, lack string
	}{{true, "`hand_up`", "attach_analysis"}, {false, "`attach_analysis`", "hand_up"}} {
		for name, got := range map[string]string{
			"plan answer": plans.PlanAnswerRefusal(2, policy.AutonomyAssisted, false, false, false, c.caseWake),
			"holdout":     plans.HoldoutRefusal(2, policy.AutonomyAssisted, c.caseWake),
			"off main":    factoryd.OffMainReplanRefusal(2, c.caseWake),
		} {
			if !strings.HasSuffix(got, "("+c.has+").") || strings.Contains(got, c.lack) {
				t.Errorf("wake %v, %s: %q, want it to end with %s and not name %s", c.caseWake, name, got, c.has, c.lack)
			}
		}
	}
}
