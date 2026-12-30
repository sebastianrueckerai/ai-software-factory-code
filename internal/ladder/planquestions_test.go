package ladder_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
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

// At full auto the wake of a plan's question names each extra promise open
// of its revision with its claim, inputs and expected values, and how the
// agent keeps or drops one; a kept one and another revision's stay out.
func TestAPlanQuestionsWakeHoldsEachOpenExtraPromisesFacts(t *testing.T) {
	w := newWorld(t)
	atLevel(w, policy.AutonomyFullAuto)
	w.card("t-plan", "waiting-human", func(k *kernel.Task) { k.Track = policy.TrackPlan })
	w.planRevisions("t-plan", 1)
	if _, err := w.pg.PutPlanProofs(w.t.Context(), "t-plan", 1, []gateresults.PlanProof{
		{Idx: 1, Round: 1, ID: "one_write", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed,
			Claim: "Two writes with one revision keep the first", Inputs: "two PUTs of revision 3 at once", Expected: "one 200 and one 409"},
		{Idx: 2, Round: 1, ID: "quoted", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed,
			Claim: "A label keeps its quotes", Inputs: "a label with a quote", Expected: "the same label"},
		{Idx: 3, Round: 1, ID: "edges", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed,
			Claim: "An edge a to b and b to a both draw", Inputs: "edges a-b and b-a", Expected: "two arrows"},
	}); err != nil {
		t.Fatal(err)
	}
	w.planAsk("t-plan", "Which database?", 1, 1, "")
	open := w.openCases("t-plan")
	if len(open) != 1 {
		t.Fatalf("open cases %+v, want the question's", open)
	}
	got, err := w.r.RungTwoStatement(w.t.Context(), open[0].ID, w.pg)
	if err != nil {
		t.Fatal(err)
	}
	const want = "This revision's extra promises wait to be kept or dropped before its confirmation. " +
		"Keep or drop each with the answer tool (revision 1, holdout its number, decision keep or drop, your reason as text). A kept one: The prover writes its hidden test, which no card's brief carries, and the gate on the stage's last card runs it. A red one opens to that card's builder.\n" +
		"- holdout 1: Two writes with one revision keep the first\n  inputs: two PUTs of revision 3 at once\n  expected: one 200 and one 409\n" +
		"- holdout 3: An edge a to b and b to a both draw\n  inputs: edges a-b and b-a\n  expected: two arrows\n" +
		"What each answer does:\n- your own words: The plan goes back to the planner with your words.\n" +
		"You may answer this question with the answer tool (revision 1, question 1).\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("the statement ends\n%s\nwant it to end\n%s", got[max(0, len(got)-len(want)-200):], want)
	}
}

// At full auto the confirmation of a revision that takes nothing off main
// and keeps no change of the spec's outcome past what was asked is the
// factory agent's: rung 2's statement says so from those facts first, before the revision's open
// extra promises and how to confirm once each is decided; the case's why
// names no human, and its climb lists no actions, as no action of the
// action table decides it.
func TestAFullAutoConfirmationSaysWhoseItIs(t *testing.T) {
	w := newWorld(t)
	atLevel(w, policy.AutonomyFullAuto)
	w.card("t-plan", "waiting-human", func(k *kernel.Task) { k.Track = policy.TrackPlan })
	w.planRevisions("t-plan", 1)
	if _, err := w.pg.PutPlanProofs(w.t.Context(), "t-plan", 1, []gateresults.PlanProof{
		{Idx: 1, Round: 1, ID: "one_write", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed,
			Claim: "Two writes with one revision keep the first", Inputs: "two PUTs of revision 3 at once", Expected: "one 200 and one 409"},
	}); err != nil {
		t.Fatal(err)
	}
	w.ask("t-plan", factoryd.ConfirmationRow(plans.PlanQuestion{Text: "Confirmation of revision 1", Kind: plans.QuestionConfirmation, Intent: policy.IntentInside}, 1, 1))
	open := w.openCases("t-plan")
	if len(open) != 1 {
		t.Fatalf("open cases %+v, want the confirmation's", open)
	}
	if why := "The plan's cards and promises are fixed only once the plan is confirmed."; open[0].Facts["why"] != why {
		t.Fatalf("the case's why %q, want %q", open[0].Facts["why"], why)
	}
	card, _, err := w.pg.Task(w.t.Context(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := w.r.Climb(w.t.Context(), card, open[0], cases.CaseFacts{}, 0, ""); err != nil || out.Rung != 2 {
		t.Fatalf("the climb = %+v, %v; want the case at rung 2", out, err)
	}
	var climbs []map[string]any
	for _, d := range w.eventRows(kernel.EventCaseClimbed) {
		if d["case_id"] == float64(open[0].ID) {
			climbs = append(climbs, d)
		}
	}
	if len(climbs) != 1 || climbs[0]["offers"] != nil {
		t.Fatalf("the climbs %v, want one with no offers, as the answer tool decides a plan's case and no action does", climbs)
	}
	got, err := w.r.RungTwoStatement(w.t.Context(), open[0].ID, w.pg)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Revision 1's confirmation is yours: the project runs at full auto, and the revision takes nothing off main and keeps no change of the spec's outcome past what was asked.\n" +
		"To read a card's brief, call `plan` with its `key`. This works for a draft too.\n" +
		"This revision's extra promises wait to be kept or dropped before its confirmation. " +
		"Keep or drop each with the answer tool (revision 1, holdout its number, decision keep or drop, your reason as text). A kept one: The prover writes its hidden test, which no card's brief carries, and the gate on the stage's last card runs it. A red one opens to that card's builder.\n" +
		"- holdout 1: Two writes with one revision keep the first\n  inputs: two PUTs of revision 3 at once\n  expected: one 200 and one 409\n" +
		"Once each is kept or dropped, you may confirm this plan with the answer tool (revision 1, question 1, decision confirm), or request changes (decision revise, with your words). " +
		"Requesting changes sends the plan back to the planner with your words.\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("the statement ends\n%s\nwant it to end\n%s", got[max(0, len(got)-len(want)-200):], want)
	}
}

// A plan question's statement says from code what each answer does: the
// recommended choice keeps the plan as filed, any other choice and the
// agent's own words send it back to the planner, and once after them what
// the planner run that wrote the revision cost by the plan's ledger: the sessions started
// before the revision, each up to its last row, and the money in that span.
func TestAPlanQuestionsStatementSaysWhatEachAnswerCosts(t *testing.T) {
	w := newWorld(t)
	atLevel(w, policy.AutonomyFullAuto)
	w.card("t-plan", "waiting-human", func(k *kernel.Task) { k.Track = policy.TrackPlan })
	w.planRevisions("t-plan", 1)
	w.exec(`UPDATE plan_revisions SET created_at = '2026-12-22 18:06:08Z' WHERE task_id = 't-plan'`)
	w.exec(`INSERT INTO sessions (id, task_id, created_at) VALUES ('s-a', 't-plan', '2026-12-22 16:00:00Z'), ('s-b', 't-plan', '2026-12-22 17:00:00Z'), ('s-c', 't-plan', '2026-12-22 18:09:00Z')`)
	w.exec(`INSERT INTO ledger (task_id, kind, eur, created_at, session) VALUES
		('t-plan', 'model', 0.30, '2026-12-22 16:10:00Z', 's-a'), ('t-plan', 'model', 0.50, '2026-12-22 16:40:00Z', 's-a'),
		('t-plan', 'model', 0.70, '2026-12-22 17:20:00Z', 's-b'), ('t-plan', 'model', 0.04, '2026-12-22 17:30:00Z', ''),
		('t-plan', 'model', 0.25, '2026-12-22 18:10:00Z', 's-c')`)
	q := plans.PlanQuestion{Text: "Which store?", Choices: []string{"Postgres", "SQLite"}, Recommended: "Postgres", Grounds: "the factory runs one",
		Changes: []string{"The store is Postgres.", "The store is SQLite"}}
	w.ask("t-plan", factoryd.PlanQuestionRow(q, 1, 1))
	open := w.openCases("t-plan")
	if len(open) != 1 {
		t.Fatalf("open cases %+v, want the question's", open)
	}
	got, err := w.r.RungTwoStatement(w.t.Context(), open[0].ID, w.pg)
	if err != nil {
		t.Fatal(err)
	}
	const want = "What each answer does. Give an offered one by its number: put `choice` in the question's entry of `answers`.\n" +
		"- 1. Postgres: The store is Postgres. The plan stays as filed.\n" +
		"- 2. SQLite: The store is SQLite. The plan goes back to the planner.\n" +
		"- your own words: The plan goes back to the planner with your words.\n" +
		"The planner run that wrote revision 1 took 2 sessions, 1 hour and 1.54 EUR.\n" +
		"You may answer this question with the answer tool (revision 1, question 1).\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("the statement ends\n%s\nwant it to end\n%s", got[max(0, len(got)-len(want)-200):], want)
	}
}

// Below full auto a plan's open extra promises are the human's, and its
// confirmation takes no answer before each is kept or dropped: rung 2's
// statement counts the two that wait, with their facts, and the face the
// case reaches the human with says how many wait, that each needs its
// decision first, and offers no confirmation. A kept one waits for nothing.
func TestAPlanConfirmationSaysItsExtraPromisesWait(t *testing.T) {
	w := newWorld(t)
	atLevel(w, policy.AutonomyAssisted)
	issue := w.issueFor("t-plan")
	w.card("t-plan", "waiting-human", func(k *kernel.Task) { k.Track, k.IssueNumber = policy.TrackPlan, issue })
	w.planRevisions("t-plan", 1)
	if _, err := w.pg.PutPlanProofs(w.t.Context(), "t-plan", 1, []gateresults.PlanProof{
		{Idx: 1, Round: 1, ID: "one_write", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed,
			Claim: "Two writes with one revision keep the first", Inputs: "two PUTs of revision 3 at once", Expected: "one 200 and one 409"},
		{Idx: 2, Round: 1, ID: "quoted", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed,
			Claim: "A label keeps its quotes", Inputs: "a label with a quote", Expected: "the same label"},
		{Idx: 3, Round: 1, ID: "edges", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed,
			Claim: "An edge a to b and b to a both draw", Inputs: "edges a-b and b-a", Expected: "two arrows"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.pg.AppendPlanQuestion(w.t.Context(), "t-plan", 1, plans.PlanQuestion{Text: "Confirmation of revision 1", Kind: plans.QuestionConfirmation}); err != nil {
		t.Fatal(err)
	}
	w.planAsk("t-plan", "Confirmation of revision 1", 1, 1, plans.QuestionConfirmation)
	open := w.openCases("t-plan")
	if len(open) != 1 {
		t.Fatalf("open cases %+v, want the confirmation's", open)
	}
	got, err := w.r.RungTwoStatement(w.t.Context(), open[0].ID, w.pg)
	if err != nil {
		t.Fatal(err)
	}
	const wait = "2 extra promises of revision 1 wait for the human's Keep it or Drop it on their pages, and nobody can confirm the plan before each is decided:\n" +
		"- holdout 1: Two writes with one revision keep the first\n  inputs: two PUTs of revision 3 at once\n  expected: one 200 and one 409\n" +
		"- holdout 3: An edge a to b and b to a both draw\n  inputs: edges a-b and b-a\n  expected: two arrows\n"
	if !strings.Contains(got, wait) {
		t.Fatalf("the statement\n%s\nwant it to hold\n%s", got, wait)
	}
	if _, err := w.pg.AppendCaseStep(w.t.Context(), cases.CaseStep{CaseID: open[0].ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.r.HandUpRung2(w.t.Context(), "t-plan", open[0].ID, "", factoryd.RungTwoRecommendation{}, nil); err != nil {
		t.Fatalf("rung 2's hand-up: %v", err)
	}
	var face map[string]any
	for _, e := range w.eventRows(kernel.EventQuestionAsked) {
		if id, _ := e["case_id"].(float64); int64(id) == open[0].ID && e["ask"] != nil {
			face = e
		}
	}
	if why := "The plan's cards start only once its 2 extra promises are kept or dropped."; face["why"] != why {
		t.Fatalf("the face's why %q, want %q", face["why"], why)
	}
	if ask, _ := face["ask"].(string); !strings.HasSuffix(ask, " need changes before its 2 extra promises are settled?") {
		t.Fatalf("the face's ask %q, want it to ask for changes before the 2 extra promises are settled", ask)
	}
	offers, _ := face["offers"].([]any)
	for _, o := range offers {
		if m, _ := o.(map[string]any); m["value"] == cases.AnswerConfirmPlan {
			t.Fatalf("the face offers %+v, want no confirmation while extra promises wait", offers)
		}
	}
	if len(offers) == 0 {
		t.Fatalf("the face %+v offers nothing, want a request for changes", face)
	}
}

// A plan revision's questions are one judgment: rung 2's statement on its
// first question lists the revision's other open questions in their order,
// each with what its answers do, and says that one answer call takes them;
// the intent question, the human's, climbs to its own wake for the agent's
// analysis, and another revision's question stays out.
func TestAPlanQuestionsWakeListsEveryOpenQuestionOfItsRevision(t *testing.T) {
	w := newWorld(t)
	atLevel(w, policy.AutonomyFullAuto)
	w.card("t-plan", "waiting-human", func(k *kernel.Task) { k.Track = policy.TrackPlan })
	w.planRevisions("t-plan", 2)
	w.ask("t-plan", factoryd.PlanQuestionRow(plans.PlanQuestion{Text: "Where does a write send its revision?", Choices: []string{"JSON body", "If-Match header"}, Recommended: "JSON body"}, 2, 1))
	w.ask("t-plan", factoryd.PlanQuestionRow(plans.PlanQuestion{Text: "Does the smoke test write a board?", Choices: []string{"Yes", "No"}, Recommended: "Yes"}, 2, 2))
	w.ask("t-plan", factoryd.PlanQuestionRow(plans.PlanQuestion{Kind: plans.QuestionIntent, Text: "The change narrows what was asked. Keep the change?",
		Choices: []string{plans.IntentKeep, plans.IntentUndo}, Recommended: plans.IntentKeep, Change: []string{"the outcome changed"}}, 2, 3))
	w.planAsk("t-plan", "Confirmation of revision 2", 2, 4, plans.QuestionConfirmation)
	w.ask("t-plan", factoryd.PlanQuestionRow(plans.PlanQuestion{Text: "Which store?", Choices: []string{"Postgres"}}, 1, 1))
	open := w.openCases("t-plan")
	if len(open) != 5 {
		t.Fatalf("open cases %+v, want the five questions'", open)
	}
	got, err := w.r.RungTwoStatement(w.t.Context(), open[0].ID, w.pg)
	if err != nil {
		t.Fatal(err)
	}
	const want = "You may answer this question with the answer tool (revision 2, question 1).\n" +
		"Revision 2 asks 3 more questions, one judgment with this one: answer every question you decide in one answer call, each in answers.\n" +
		"Question 2: Does the smoke test write a board?\n" +
		"What each answer does. Give an offered one by its number: put `choice` in the question's entry of `answers`.\n- 1. Yes: The plan stays as filed.\n- 2. No: The plan goes back to the planner.\n- your own words: The plan goes back to the planner with your words.\n" +
		"You may answer this question with the answer tool (revision 2, question 2).\n" +
		"Question 3: The change narrows what was asked. Keep the change?\n" +
		"What each answer does:\n- Keep the change: The plan stays as filed.\n- Undo the change: The plan goes back to the planner.\n- your own words: The plan goes back to the planner with your words.\n" +
		"Whether the plan keeps a change of the spec's outcome past what was asked is the human's decision, made on the plan's card. " +
		"It climbs to its own wake once this turn ends, where `hand_up` hands it up.\n" +
		"Question 4: Confirmation of revision 2\n" +
		"Revision 2's confirmation is yours: the project runs at full auto, and the revision takes nothing off main and keeps no change of the spec's outcome past what was asked.\n" +
		"To read a card's brief, call `plan` with its `key`. This works for a draft too.\n" +
		"You may confirm this plan with the answer tool (revision 2, question 4, decision confirm), or request changes (decision revise, with your words). " +
		"Requesting changes sends the plan back to the planner with your words.\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("the statement ends\n%s\nwant it to end\n%s", got[max(0, len(got)-len(want)-200):], want)
	}
}

// A revision that answers a replan says from code whose request it
// answers, when, and the words, ahead of what the agent may do with its
// confirmation: a human's by their login, the project agent's and the
// check-in's by the names the statements give them. A first revision
// answers no request.
func TestAConfirmationNamesTheRequestItsRevisionAnswers(t *testing.T) {
	const said = "deploy/smoke.sh must not demand ADMIN_TOKEN:\nremove the check. No human will store a token for this project."
	const words = "\u201cdeploy/smoke.sh must not demand ADMIN_TOKEN: remove the check. No human will store a token for this project.\u201d\n"
	for _, tc := range []struct {
		name, by, want string
		revision       int
	}{
		{"a human", "controller", "Revision 2 answers controller's request of 2026-12-24 19:28 UTC: " + words, 2},
		{"the project agent", kernel.ChatUser, "Revision 2 answers the factory agent's request of 2026-12-24 19:28 UTC: " + words, 2},
		{"the check-in", kernel.CheckinDecider, "Revision 2 answers the check-in's request of 2026-12-24 19:28 UTC: " + words, 2},
		{"a first revision", "", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			atLevel(w, policy.AutonomyFullAuto)
			w.card("t-plan", "waiting-human", func(k *kernel.Task) { k.Track = policy.TrackPlan })
			w.planRevisions("t-plan", tc.revision)
			if tc.revision > 1 {
				line, _ := json.Marshal(map[string]any{"step": plans.StepReplan, "origin": kernel.ReplanPerson, "by": tc.by, "comment": said, "revision": 1, "time": "2026-12-24T19:28:05Z"})
				if err := w.obj.Put(t.Context(), "sessions/t-plan/timeline.jsonl", append(line, '\n')); err != nil {
					t.Fatal(err)
				}
			}
			w.ask("t-plan", factoryd.ConfirmationRow(plans.PlanQuestion{Text: "Confirmation of the revision", Kind: plans.QuestionConfirmation, Intent: policy.IntentInside}, tc.revision, 1))
			open := w.openCases("t-plan")
			if len(open) != 1 {
				t.Fatalf("open cases %+v, want the confirmation's", open)
			}
			got, err := w.r.RungTwoStatement(t.Context(), open[0].ID, w.pg)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want + fmt.Sprintf("Revision %d's confirmation is yours: the project runs at full auto, and the revision takes nothing off main and keeps no change of the spec's outcome past what was asked.\n"+
				"To read a card's brief, call `plan` with its `key`. This works for a draft too.\n", tc.revision) +
				fmt.Sprintf("You may confirm this plan with the answer tool (revision %d, question 1, decision confirm), or request changes (decision revise, with your words). ", tc.revision) +
				"Requesting changes sends the plan back to the planner with your words.\n"
			if !strings.HasSuffix(got, want) {
				t.Fatalf("the statement ends\n%s\nwant it to end\n%s", got[max(0, len(got)-len(want)-200):], want)
			}
			if tc.want == "" && strings.Contains(got, "request of") {
				t.Fatalf("the statement %q names a request, want none for a first revision", got)
			}
		})
	}
}

// storeQuestion asks t-plan's question at revision 1 with labels on its two
// offers, at full auto, and answers its case.
func (w *world) storeQuestion(labels ...string) cases.Case {
	w.t.Helper()
	atLevel(w, policy.AutonomyFullAuto)
	issue := w.issueFor("t-plan")
	w.card("t-plan", "waiting-human", func(k *kernel.Task) { k.Track, k.IssueNumber = policy.TrackPlan, issue })
	w.planRevisions("t-plan", 1)
	q := plans.PlanQuestion{Text: "Which store?", Choices: []string{"Postgres", "SQLite"}, Recommended: "Postgres",
		Grounds: "The factory runs one.", Changes: []string{"The store is Postgres.", "The store is SQLite."}, OfferLabels: labels}
	if _, err := w.pg.PutPlanQuestions(w.t.Context(), "t-plan", 1, []plans.PlanQuestion{q}); err != nil {
		w.t.Fatal(err)
	}
	w.ask("t-plan", factoryd.PlanQuestionRow(q, 1, 1))
	open := w.openCases("t-plan")
	if len(open) != 1 {
		w.t.Fatalf("open cases %+v, want the question's", open)
	}
	return open[0]
}

// A plan question with no offer inside what was asked passes rung 2 and
// reaches a human at once, with why; one offer inside keeps it at rung 2.
func TestAPlanQuestionWithNoOfferInsideGoesToAHumanAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels []string
		rung   int
	}{
		{"none inside", []string{policy.IntentWidens, ""}, 3},
		{"one inside", []string{policy.IntentWidens, policy.IntentInside}, 2},
		{"not checked", nil, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			c := w.storeQuestion(tc.labels...)
			card, _, err := w.pg.Task(t.Context(), "t-plan")
			if err != nil {
				t.Fatal(err)
			}
			out, err := w.r.Climb(t.Context(), card, c, cases.CaseFacts{}, 0, "")
			if err != nil || out.Rung != tc.rung {
				t.Fatalf("the climb = %+v, %v; want rung %d", out, err, tc.rung)
			}
			if tc.rung == 2 {
				return
			}
			if got := w.caseByID(c.ID); got.Status != cases.CaseAtHuman {
				t.Fatalf("the case is %s, want it at the human", got.Status)
			}
			for _, s := range w.steps(c.ID) {
				if s.Rung == 2 {
					t.Fatalf("step %+v, want none of rung 2", s)
				}
			}
			var why any
			for _, e := range w.eventRows(kernel.EventQuestionAsked) {
				if e["ask"] != nil {
					why = e["why"]
				}
			}
			if want := "No offered answer stays inside what was asked, so a human chooses."; why != want {
				t.Fatalf("the face's why %v, want %q", why, want)
			}
		})
	}
}

// Rung 2's statement says of each offer how it stands to what was asked and
// which answers are the agent's. Its hand-up may recommend an offer that is
// the human's alone, and not one it may give itself.
func TestRungTwoGivesOnlyAnOfferInsideWhatWasAsked(t *testing.T) {
	w := newWorld(t)
	c := w.storeQuestion(policy.IntentWidens, policy.IntentInside)
	got, err := w.r.RungTwoStatement(t.Context(), c.ID, w.pg)
	if err != nil {
		t.Fatal(err)
	}
	const want = "What each answer does. Give an offered one by its number: put `choice` in the question's entry of `answers`.\n" +
		"- 1. Postgres: The store is Postgres. This goes beyond what was asked. The plan stays as filed.\n" +
		"- 2. SQLite: The store is SQLite. This stays inside what was asked. The plan goes back to the planner.\n" +
		"- your own words: The plan goes back to the planner with your words.\n" +
		"You may answer this question with the answer tool (revision 1, question 1), with an answer that stays inside what was asked. Any other answer is the human's.\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("the statement ends\n%s\nwant it to end\n%s", got[max(0, len(got)-len(want)-200):], want)
	}
	if _, err := w.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	const yours = "`SQLite` is yours to take at full auto: end the case with `answer` and that action"
	if _, err := w.r.HandUpRung2(t.Context(), "t-plan", c.ID, "Either works.", factoryd.RungTwoRecommendation{Action: "SQLite"}, nil); err == nil || err.Error() != yours {
		t.Fatalf("the hand-up of an offer inside = %v, want %q", err, yours)
	}
	if _, err := w.r.HandUpRung2(t.Context(), "t-plan", c.ID, "Postgres fits better.", factoryd.RungTwoRecommendation{Action: "Postgres"}, nil); err != nil {
		t.Fatalf("the hand-up of an offer beyond what was asked: %v", err)
	}
	if got := w.caseByID(c.ID); got.Status != cases.CaseAtHuman {
		t.Fatalf("the case is %s, want it at the human", got.Status)
	}
}

// While a question of the planner waits, the confirmation of its revision is
// not rung 2's: the statement says when it is, rung 2's hand-up of a confirm
// passes, and an answer on another case of the plan that would close it is
// refused with the question.
func TestRungTwoDecidesNothingElseOnAPlanWhoseQuestionWaits(t *testing.T) {
	w := newWorld(t)
	asked := w.storeQuestion(policy.IntentWidens, policy.IntentWidens)
	confirm := plans.PlanQuestion{Text: "Confirmation of revision 1", Kind: plans.QuestionConfirmation, Intent: policy.IntentInside}
	if _, _, err := w.pg.AppendPlanQuestion(t.Context(), "t-plan", 1, confirm); err != nil {
		t.Fatal(err)
	}
	w.ask("t-plan", factoryd.ConfirmationRow(confirm, 1, 2))
	flag, _, err := w.pg.OpenCase(t.Context(), cases.Case{TaskID: "t-plan", Repository: demoRepo, Kind: casekinds.CaseMonitorFlag, StateKey: "wait_over_bound|1",
		Problem: "The plan waits long.", Facts: map[string]any{"flag": "wait_over_bound"}})
	if err != nil {
		t.Fatal(err)
	}
	var confirmation cases.Case
	for _, c := range w.openCases("t-plan") {
		if c.Kind == casekinds.CasePlanConfirmation {
			confirmation = c
		}
	}
	got, err := w.r.RungTwoStatement(t.Context(), confirmation.ID, w.pg)
	if err != nil {
		t.Fatal(err)
	}
	const want = "You may decide this only once question 1 of the revision has its answer. One `answer` call may hold all of it. If that question waits for a human, this decision does too. " +
		"Hand the case up with your analysis and the option you recommend (`hand_up`).\n"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("the statement ends\n%s\nwant it to end\n%s", got[max(0, len(got)-len(want)-200):], want)
	}
	const open = "Question 1 of the plan's revision 1 is open. Until it has its answer, you may only answer it: call `answer` with `revision` 1 and an answer that stays inside what was asked. " +
		"If you have none, leave the plan to a human, or hand up the case you hold with `hand_up`."
	if _, err := w.r.Act(t.Context(), factoryd.ActInput{TaskID: "t-plan", CaseID: flag.ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2,
		Res: cases.Resolution{Action: cases.ActClose, Note: "Build the login page instead."}}); err == nil || err.Error() != open {
		t.Fatalf("rung 2's close of the plan = %v, want %q", err, open)
	}
	if _, err := w.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: confirmation.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.r.HandUpRung2(t.Context(), "t-plan", confirmation.ID, "The plan fits.", factoryd.RungTwoRecommendation{Action: plans.DecisionConfirm}, nil); err != nil {
		t.Fatalf("the hand-up of the confirmation: %v", err)
	}
	if got := w.caseByID(asked.ID); got.Status != cases.CaseOpen {
		t.Fatalf("the question's case is %s, want it open", got.Status)
	}
}
