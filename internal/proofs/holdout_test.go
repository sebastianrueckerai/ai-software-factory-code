package proofs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

func holdoutCriteriaPlan() plans.Plan {
	return plans.Plan{Summary: "s",
		Spec:     &plans.Spec{Outcome: "The door opens only for a key that fits the lock", Glossary: []string{"the lock"}},
		Criteria: []plans.PlanCriterion{{ID: "green_login", Kind: plans.CriterionTest, Claim: "a login answers 200", Inputs: "POST /login", Expected: "200"}}}
}

// requestPlan asks revision 1 of the plan, which proposes the round's hold-outs.
func (r *rig) requestPlan() error {
	r.t.Helper()
	_, err := r.activity(context.Background(), plans.ActivityRequestPlan, r.plan(), 1, int64(0))
	return err
}

func (r *rig) proofRows() []gateresults.PlanProof {
	r.t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), r.plan())
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func holdoutJSON(id, claim, inputs, expected string) string {
	b, _ := json.Marshal(map[string]string{"id": id, "claim": claim, "inputs": inputs, "expected": expected})
	return string(b)
}

func holdouts(items ...string) string { return `{"holdouts":[` + strings.Join(items, ",") + `]}` }

const doorClaim = "The door stays shut until a key that fits turns the lock"

// The confirmation round runs in one model call: the model proposes claims beside the plan's criteria and
// past failures. A compound claim is an ask and is refused. No code is drafted and nothing runs.
func TestARoundProposesClaimsWithoutCode(t *testing.T) {
	r := newRig(t, false)
	r.seedPlan(holdoutCriteriaPlan(), "running")
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "r1", Kind: "agent", Track: "direct", Status: "done", Repository: r.repo, Source: kernel.SourceRevert, IssueNumber: 5000 + r.n,
		Objective: "the slug broke on BAD000\nsecond line"}); err != nil {
		t.Fatal(err)
	}
	door := holdoutJSON("door_state", doorClaim, "POST /doors/1/open with key 9", "403 and the door row still shut")
	r.gateway.answer(
		holdouts(door, holdoutJSON("slug_403", "The issue names no replacement for the slug. Is the 403 the right answer?", "GET /slugs/gone", "403")),
		holdouts(door))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	want := []gateresults.PlanProof{{Idx: 1, Round: 1, ID: "door_state", Origin: gateresults.ProofOriginHoldout, Claim: doorClaim,
		Inputs: "POST /doors/1/open with key 9", Expected: "403 and the door row still shut", State: gateresults.ProofProposed}}
	if rows := r.proofRows(); !slices.Equal(rows, want) {
		t.Fatalf("rows = %+v\nwant %+v", rows, want)
	}
	if pods := r.cluster.created(); len(pods) != 0 {
		t.Fatalf("pods %q, want none", pods)
	}
	asked := r.gateway.asked()
	if len(asked) != 2 {
		t.Fatalf("%d model calls, want the refused claim's repair to make two", len(asked))
	}
	for _, want := range []string{"green_login", "the slug broke on BAD000", "The door opens only for a key that fits the lock"} {
		if !strings.Contains(asked[0], want) {
			t.Fatalf("the proposal call lacks %q: %s", want, asked[0])
		}
	}
	if strings.Contains(asked[0], "second line") {
		t.Fatalf("the proposal call holds more than the past failure's first line: %s", asked[0])
	}
	step := r.step(r.plan(), "holdouts_proposed")
	if step["round"] != float64(1) || !slices.Equal(anySlice(step["holdouts"]), []string{"holdout-1"}) {
		t.Fatalf("holdouts_proposed = %v, want round 1 and holdout-1", step)
	}
}

func anySlice(v any) []string {
	var out []string
	items, _ := v.([]any)
	for _, i := range items {
		out = append(out, i.(string))
	}
	return out
}

// The confirming answer waits for the round's hold-out clicks, and a normal question's answer does not. Once
// every proposal is decided the answer lands, sweeps older stragglers and signals the planner.
func TestTheConfirmingAnswerWaitsForTheHoldoutDecisions(t *testing.T) {
	p := holdoutCriteriaPlan()
	p.Questions = []plans.PlanQuestion{
		{Text: "How often does the checker probe a site?", Choices: []string{"30 seconds", "60 seconds", "5 minutes"}, Recommended: "60 seconds", Grounds: "a minute catches an outage soon enough",
			Changes: []string{"The checker probes twice a minute.", "The checker probes once a minute.", "The checker probes every five minutes."}},
		{Text: "How long are the results kept?", Choices: []string{"7 days", "30 days"}, Recommended: "30 days", Grounds: "a month covers a billing cycle",
			Changes: []string{"The results go after a week.", "The results stay a month."}},
	}
	r := newRig(t, false)
	r.seedPlan(p, "running")
	ctx := context.Background()
	if _, err := r.pg.PutPlanProofs(ctx, r.plan(), 0,
		[]gateresults.PlanProof{{Idx: 1, Round: 0, ID: "old_gap", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed}}); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(holdouts(holdoutJSON("door_state", doorClaim, "i", "e")))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	wf := &signalLog{}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.plan(), 1, 1, "", "60 seconds", "alice"); err != nil {
		t.Fatalf("a normal answer waits on nothing: %v", err)
	}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.plan(), 1, 3, plans.DecisionConfirm, "", "sebastian"); !errors.Is(err, factoryd.ErrHoldoutsOpen) {
		t.Fatalf("the confirming answer: %v", err)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, r.plan(), 1, 2, "okay", "", true); err != nil {
		t.Fatal(err)
	}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.plan(), 1, 3, plans.DecisionConfirm, "", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wf.got, []string{r.plan() + " plan_answered alice revision 1 index 1", r.plan() + " plan_answered sebastian revision 1 index 3"}) {
		t.Fatalf("signals %q", wf.got)
	}
	rows := r.proofRows()
	if len(rows) != 2 || rows[0].ID != "old_gap" || rows[0].State != gateresults.ProofDropped || rows[1].ID != "door_state" || rows[1].State != gateresults.ProofOkayed {
		t.Fatalf("rows = %+v, want the round's okayed and the old round swept", rows)
	}
	if open, _ := r.pg.UndecidedProofs(ctx, r.plan(), 1); open != 0 {
		t.Fatalf("round 1 holds %d undecided", open)
	}
}

// signalLog is the workflow client that records the signals a task gets.
type signalLog struct {
	factoryd.Workflows
	got []string
}

func (w *signalLog) Signal(_ context.Context, taskID, name string, sig activityio.TaskSignal) error {
	w.got = append(w.got, fmt.Sprintf("%s %s %s revision %d index %d", taskID, name, sig.Author, sig.Revision, sig.Index))
	return nil
}

// A human drops a kept extra promise, with a reason, at any time before a
// gate judged it met: a kept one, one the prover stored and one the gate
// opened move to dropped with the reason, so the prover owes them no test
// and the gate runs none, and a filing of the prover that comes after
// leaves the drop as it is. One a gate found green stays. An agent may
// not drop a kept one, a human's drop names its reason, and a kept one
// takes no okay.
func TestAHumanDropsAKeptExtraPromiseUntilAGateMetIt(t *testing.T) {
	r := newRig(t, false)
	p := holdoutCriteriaPlan()
	stored := func(idx int, id, state string) gateresults.PlanProof {
		return gateresults.PlanProof{Idx: idx, Round: 1, ID: id, Origin: gateresults.ProofOriginHoldout, State: state, Claim: "c " + id,
			Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: "Test" + id, Code: "package " + id}
	}
	r.seedPlan(p, "done",
		gateresults.PlanProof{Idx: 1, Round: 1, ID: "kept", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed, Claim: "c kept"},
		stored(2, "stored", gateresults.ProofStored), stored(3, "opened", gateresults.ProofOpened), stored(4, "met", gateresults.ProofStored))
	r.cardOf("card-int", "integration", "running")
	ctx := context.Background()
	if _, err := r.pg.DB().ExecContext(ctx, `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ($1, 'card-int', 'gate_criteria', 'factoryd', 'factoryd', '{"holdouts": [{"id": "holdout-4", "verdict": "green"}]}')`, r.repo); err != nil {
		t.Fatal(err)
	}
	const why = "The merged parser refuses a double quote in a label."
	for _, c := range []struct {
		idx           int
		verb, reason  string
		human         bool
		want          error
		state, stated string
	}{
		{1, "drop", why, false, factoryd.ErrKeptHoldout, gateresults.ProofOkayed, ""},
		{1, "drop", " ", true, factoryd.ErrDropReason, gateresults.ProofOkayed, ""},
		{1, "okay", "", true, factoryd.ErrHoldoutClick, gateresults.ProofOkayed, ""},
		{1, "drop", why, true, nil, gateresults.ProofDropped, why},
		{1, "drop", why, true, factoryd.ErrHoldoutClick, gateresults.ProofDropped, why},
		{2, "drop", "wrong", true, nil, gateresults.ProofDropped, "wrong"},
		{3, "drop", "wrong too", true, nil, gateresults.ProofDropped, "wrong too"},
		{4, "drop", "late", true, factoryd.ErrHoldoutMet, gateresults.ProofStored, ""},
	} {
		err := factoryd.DecideHoldout(ctx, r.pg, r.plan(), 1, c.idx, c.verb, c.reason, c.human)
		if !errors.Is(err, c.want) && (c.want != nil || err != nil) {
			t.Fatalf("%s of %d (human %v): %v, want %v", c.verb, c.idx, c.human, err, c.want)
		}
		row := r.proofRows()[c.idx-1]
		if row.State != c.state || row.DropReason != c.stated {
			t.Fatalf("after %s of %d: %s %q, want %s %q", c.verb, c.idx, row.State, row.DropReason, c.state, c.stated)
		}
	}
	var met []bool
	for _, row := range r.proofRows() {
		met = append(met, row.Met)
	}
	if want := []bool{false, false, false, true}; !slices.Equal(met, want) {
		t.Fatalf("the rows read met %v, want %v: the one the gate found green alone", met, want)
	}
	if err := r.pg.FilePlanProofs(ctx, r.plan(), []gateresults.PlanProof{stored(1, "kept", gateresults.ProofFiled)}); err != nil {
		t.Fatalf("the prover's late filing: %v", err)
	}
	if row := r.proofRows()[0]; row.State != gateresults.ProofDropped || row.Code != "" {
		t.Fatalf("after the prover's late filing: %+v, want the drop to stand", row)
	}
}

// A revision proposes extra promises only for the criteria no earlier
// round asked for: the criterion it adds, not the card it adds and not the
// criterion it moves to another package under a new id with the same
// claim. The proposer reads the plan's standing extra promises, a
// drop with its reason, and a proposal that repeats one's id or, in other
// case and punctuation, one's claim is refused. A revision that then only
// moves that criterion again and rewords the glossary asks no model.
func TestARevisionProposesExtraPromisesOnlyForWhatItChanges(t *testing.T) {
	r := newRig(t, false)
	ctx := context.Background()
	p1 := holdoutCriteriaPlan()
	p1.Criteria[0].Suite, p1.Criteria[0].Name = "./proofs/green_login", "TestGreenLogin"
	p1.Cards = []plans.PlanCard{{Key: "door", Title: "The door and its lock"}}
	r.seedPlan(p1, "running",
		gateresults.PlanProof{Idx: 1, Round: 1, ID: "door_state", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed, Claim: doorClaim, Inputs: "i", Expected: "e"},
		gateresults.PlanProof{Idx: 2, Round: 1, ID: "slug_gone", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed, Claim: "A gone slug answers 404", Inputs: "i", Expected: "e"})
	if err := factoryd.DecideHoldout(ctx, r.pg, r.plan(), 1, 2, "drop", "the issue names no replacement", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.pg.AppendPlanQuestion(ctx, r.plan(), 1, plans.PlanQuestion{Text: "Confirmation of revision 1", Kind: plans.QuestionConfirmation}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.AnswerPlanQuestions(ctx, r.plan(), 1, []factoryd.PlanAnswer{{Idx: 1, Decision: plans.DecisionConfirm}}, "sebastian"); err != nil {
		t.Fatal(err)
	}
	p2 := p1
	moved := p1.Criteria[0]
	moved.ID, moved.Suite, moved.Replaces = "green_login_routes", "./internal/login", "green_login"
	jam := plans.PlanCriterion{ID: "lock_jam", Kind: plans.CriterionTest, Claim: "a jammed lock answers 423", Inputs: "POST /doors/1/open on a jammed lock", Expected: "423",
		Suite: "./internal/lock", Name: "TestLockJam"}
	p2.Criteria = []plans.PlanCriterion{moved, jam}
	p2.Cards = []plans.PlanCard{p1.Cards[0], {Key: "jam", Title: "The jammed lock", Summary: "A jammed lock refuses to open."}}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p2), "sha2"); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(
		holdouts(holdoutJSON("door_state", "A door opens twice", "i", "e"), holdoutJSON("door_again", "the door STAYS shut, until a key that fits turns the lock!", "i", "e")),
		holdouts(holdoutJSON("jam_alarm", "A jammed lock raises an alarm", "POST /doors/1/open on a jammed lock", "one alarm row")))
	if _, err := r.activity(ctx, plans.ActivityRequestPlan, r.plan(), 2, int64(0)); err != nil {
		t.Fatal(err)
	}
	asked := r.gateway.asked()
	if len(asked) != 2 {
		t.Fatalf("%d model calls, want the refused repeats' repair to make two", len(asked))
	}
	var in struct {
		ProposeFor []string `json:"propose_for"`
		Standing   []struct {
			ID, State, Claim string
			DropReason       string `json:"drop_reason"`
		} `json:"standing_extra_promises"`
	}
	if err := json.Unmarshal([]byte(asked[0]), &in); err != nil {
		t.Fatalf("the proposal call's input %s: %v", asked[0], err)
	}
	if !slices.Equal(in.ProposeFor, []string{"lock_jam"}) {
		t.Fatalf("propose_for %q, want lock_jam alone", in.ProposeFor)
	}
	if len(in.Standing) != 2 || in.Standing[0].ID != "door_state" || in.Standing[0].State != "kept" || in.Standing[0].Claim != doorClaim ||
		in.Standing[1].ID != "slug_gone" || in.Standing[1].State != "dropped" || in.Standing[1].DropReason != "the issue names no replacement" {
		t.Fatalf("standing %+v, want door_state kept and slug_gone dropped with its reason", in.Standing)
	}
	for _, want := range []string{"holdouts[0].id: door_state is taken", "holdouts[1].claim: repeats extra promise door_state, kept"} {
		if !strings.Contains(r.gateway.lasts[len(r.gateway.lasts)-1], want) {
			t.Fatalf("the repair call lacks %q: %s", want, r.gateway.lasts[len(r.gateway.lasts)-1])
		}
	}
	rows := r.proofRows()
	if len(rows) != 3 || rows[2].ID != "jam_alarm" || rows[2].Round != 2 || rows[2].Idx != 3 || rows[2].State != gateresults.ProofProposed {
		t.Fatalf("rows %+v, want jam_alarm proposed in round 2", rows)
	}
	if err := r.pg.AnswerPlanQuestions(ctx, r.plan(), 2, []factoryd.PlanAnswer{{Idx: 1, Decision: plans.DecisionConfirm}}, "sebastian"); err != nil {
		t.Fatal(err)
	}
	p3 := p2
	again := moved
	again.ID, again.Suite, again.Replaces = "green_login_pkg", "./internal/auth", "green_login_routes"
	p3.Criteria = []plans.PlanCriterion{again, jam}
	p3.Spec = &plans.Spec{Outcome: p2.Spec.Outcome, Glossary: []string{"the lock: what a key turns"}}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p3), "sha3"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.activity(ctx, plans.ActivityRequestPlan, r.plan(), 3, int64(0)); err != nil {
		t.Fatal(err)
	}
	if n := len(r.gateway.asked()); n != 2 {
		t.Fatalf("%d model calls after revision 3, want none more", n)
	}
	if rows := r.proofRows(); len(rows) != 3 {
		t.Fatalf("rows %+v, want no proposal of revision 3", rows)
	}
}

// proposedFor is the propose_for of a proposal call's input.
func proposedFor(t *testing.T, input string) []string {
	t.Helper()
	var in struct {
		ProposeFor []string `json:"propose_for"`
	}
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		t.Fatalf("the proposal call's input %s: %v", input, err)
	}
	return in.ProposeFor
}

// answerConfirmation stores the decision on revision's confirmation
// question of the rig's plan, asking the question first.
func (r *rig) answerConfirmation(revision int, decision, text string) {
	r.t.Helper()
	ctx := context.Background()
	idx, ok, err := r.pg.ConfirmationIndex(ctx, r.plan(), revision)
	if err == nil && !ok {
		idx, _, err = r.pg.AppendPlanQuestion(ctx, r.plan(), revision, plans.PlanQuestion{Text: "Confirmation", Kind: plans.QuestionConfirmation})
	}
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.pg.AnswerPlanQuestions(ctx, r.plan(), revision, []factoryd.PlanAnswer{{Idx: idx, Text: text, Decision: decision}}, "agent"); err != nil {
		r.t.Fatal(err)
	}
}

// A plan sent back after its round's extra promises were decided comes
// back as revision 2 with a new card and rewritten briefs and the same
// criteria: it asks no model and proposes no extra promise.
func TestARevisionOfCardsAndBriefsAloneProposesNone(t *testing.T) {
	r := newRig(t, false)
	ctx := context.Background()
	p1 := holdoutCriteriaPlan()
	p1.Cards = []plans.PlanCard{{Key: "door", Title: "The door and its lock", Brief: "Build the door."}}
	r.seedPlan(p1, "running",
		gateresults.PlanProof{Idx: 1, Round: 1, ID: "door_state", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed, Claim: doorClaim, Inputs: "i", Expected: "e"})
	r.answerConfirmation(1, factoryd.DecisionRevise, "the brief names a closed card")
	p2 := p1
	p2.Cards = []plans.PlanCard{{Key: "door", Title: "The door and its lock", Brief: "Build the door on the new lock card."},
		{Key: "lock", Title: "The lock", Brief: "Build the lock."}}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p2), "sha2"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.activity(ctx, plans.ActivityRequestPlan, r.plan(), 2, int64(0)); err != nil {
		t.Fatal(err)
	}
	if asked := r.gateway.asked(); len(asked) != 0 {
		t.Fatalf("%d model calls, want none: revision 2 changes no criterion", len(asked))
	}
	if rows := r.proofRows(); len(rows) != 1 {
		t.Fatalf("rows %+v, want door_state alone", rows)
	}
}

// The measured rounds: revision 1, confirmed, kept its round's promise;
// revision 2 adds criterion round_trip and a card, and its round, for
// round_trip alone, keeps one promise and drops one before the plan goes
// back; revision 3 adds criterion named_file and rewrites the briefs, and
// its round proposes for named_file alone, a repeat of the dropped claim
// refused; once its promise is kept the plan goes back without an answer
// to its confirmation. Revision 4 rewrites briefs alone: it asks no model,
// and its confirmation lands at once.
func TestEachCriterionIsAskedForItsExtraPromisesOnce(t *testing.T) {
	r := newRig(t, false)
	ctx := context.Background()
	wf := &signalLog{}
	p1 := holdoutCriteriaPlan()
	p1.Cards = []plans.PlanCard{{Key: "parser", Title: "The parser", Brief: "Parse the board."}}
	r.seedPlan(p1, "running",
		gateresults.PlanProof{Idx: 1, Round: 1, ID: "door_state", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed, Claim: doorClaim, Inputs: "i", Expected: "e"})
	r.answerConfirmation(1, plans.DecisionConfirm, "")

	roundTrip := plans.PlanCriterion{ID: "round_trip", Kind: plans.CriterionTest, Claim: "a parsed board serialises to the same bytes", Inputs: "text A", Expected: "text A"}
	p2 := p1
	p2.Criteria = []plans.PlanCriterion{p1.Criteria[0], roundTrip}
	p2.Cards = []plans.PlanCard{{Key: "grammar", Title: "The grammar", Brief: "Parse the grammar."}, p1.Cards[0]}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p2), "sha2"); err != nil {
		t.Fatal(err)
	}
	const dropped = "A pos line inside the block is refused with its line"
	r.gateway.answer(holdouts(holdoutJSON("final_lf", "A text without its final LF parses and serialises with it", "text A less its LF", "text A"),
		holdoutJSON("pos_inside", dropped, "a pos line after flowchart TD", "a fault on that line")))
	if _, err := r.activity(ctx, plans.ActivityRequestPlan, r.plan(), 2, int64(0)); err != nil {
		t.Fatal(err)
	}
	asked := r.gateway.asked()
	if len(asked) != 1 || !slices.Equal(proposedFor(t, asked[0]), []string{"round_trip"}) {
		t.Fatalf("%d calls, the first for %q, want one for round_trip alone", len(asked), proposedFor(t, asked[0]))
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, r.plan(), 2, 2, "okay", "kept", false); err != nil {
		t.Fatal(err)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, r.plan(), 2, 3, "drop", "the format allows it", false); err != nil {
		t.Fatal(err)
	}
	ci, _, err := r.pg.ConfirmationIndex(ctx, r.plan(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.plan(), 2, ci, factoryd.DecisionRevise, "the waiting briefs name the closed card", "agent"); err != nil {
		t.Fatal(err)
	}

	namedFile := plans.PlanCriterion{ID: "named_file", Kind: plans.CriterionTest, Claim: "an image file is named after its node", Inputs: "n3 with images/n3.png", Expected: "no fault"}
	p3 := p2
	p3.Criteria = []plans.PlanCriterion{p1.Criteria[0], roundTrip, namedFile}
	p3.Cards = []plans.PlanCard{{Key: "grammar", Title: "The grammar", Brief: "Parse the grammar of the new card."}, {Key: "parser", Title: "The parser", Brief: "Parse the board on the grammar card."}}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p3), "sha3"); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(holdouts(holdoutJSON("pos_again", "a pos line inside the block is refused, with its line!", "i", "e")),
		holdouts(holdoutJSON("label_signs", "A quoted label holding an arrow stays one label", "n1 with an arrow in its label", "one node, one label")))
	if _, err := r.activity(ctx, plans.ActivityRequestPlan, r.plan(), 3, int64(0)); err != nil {
		t.Fatal(err)
	}
	asked = r.gateway.asked()
	if len(asked) != 3 || !slices.Equal(proposedFor(t, asked[1]), []string{"named_file"}) {
		t.Fatalf("%d calls, want the refused repeat's repair to make three, revision 3's for named_file alone", len(asked))
	}
	if last := r.gateway.lasts[len(r.gateway.lasts)-1]; !strings.Contains(last, "holdouts[0].claim: repeats extra promise pos_inside, dropped") {
		t.Fatalf("the repair call lacks the dropped promise's repeat: %s", last)
	}
	rows := r.proofRows()
	if len(rows) != 4 || rows[3].ID != "label_signs" || rows[3].Round != 3 || rows[3].State != gateresults.ProofProposed {
		t.Fatalf("rows %+v, want label_signs proposed in round 3 after the three before", rows)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, r.plan(), 3, 4, "okay", "kept", false); err != nil {
		t.Fatal(err)
	}

	p4 := p3
	p4.Cards = []plans.PlanCard{p3.Cards[0], {Key: "parser", Title: "The parser", Brief: "Parse the board on the grammar card, the label rule too."}}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), mustMarshal(p4), "sha4"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.activity(ctx, plans.ActivityRequestPlan, r.plan(), 4, int64(0)); err != nil {
		t.Fatal(err)
	}
	if n := len(r.gateway.asked()); n != 3 {
		t.Fatalf("%d model calls after revision 4, want none more", n)
	}
	ci, ok, err := r.pg.ConfirmationIndex(ctx, r.plan(), 4)
	if err != nil || !ok {
		t.Fatalf("revision 4's confirmation: %d %v %v", ci, ok, err)
	}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.plan(), 4, ci, plans.DecisionConfirm, "", "agent"); err != nil {
		t.Fatalf("revision 4's confirmation: %v", err)
	}
	if rows := r.proofRows(); len(rows) != 4 {
		t.Fatalf("rows %+v, want the four of rounds 1 to 3", rows)
	}
}
