package proofs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func holdoutCriteriaPlan() factoryd.Plan {
	return factoryd.Plan{Summary: "s",
		Spec:     &factoryd.Spec{Outcome: "The door opens only for a key that fits the lock", Glossary: []string{"the lock"}},
		Criteria: []factoryd.PlanCriterion{{ID: "green_login", Kind: factoryd.CriterionTest, Claim: "a login answers 200", Inputs: "POST /login", Expected: "200"}}}
}

// planRig is a running plan task on a revision of p whose issue exists.
func planRig(t *testing.T, p factoryd.Plan) *rig {
	t.Helper()
	r := newRig(t, false)
	ctx := context.Background()
	// the store outlives the rig and holds one task per issue number: take the number of the rig
	var issue int64
	for issue < r.n {
		issue = r.fj.AddIssue(r.repo, r.fj.BotUser, "the plan", "body").Number
	}
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: r.holdoutPlan(), Kind: "agent", Track: policy.TrackPlan, Status: "running", Repository: r.repo,
		IssueNumber: issue, Process: "maintenance", RequiredCapabilities: []string{policy.ClassCoder}, BudgetEUR: 2}); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, r.holdoutPlan(), b, "sha1"); err != nil {
		t.Fatal(err)
	}
	return r
}

// requestPlan asks revision 1 of the plan, which proposes the round's hold-outs.
func (r *rig) requestPlan() error {
	r.t.Helper()
	_, err := r.activity(context.Background(), factoryd.ActivityRequestPlan, r.holdoutPlan(), 1, int64(0))
	return err
}

func (r *rig) proofRows() []factoryd.PlanProof {
	r.t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), r.holdoutPlan())
	if err != nil {
		r.t.Fatal(err)
	}
	return rows
}

// timelineLine is the last line of the plan task's timeline of step.
func (r *rig) timelineLine(task, step string) map[string]any {
	r.t.Helper()
	body, err := r.objects.Get(context.Background(), "sessions/"+task+"/timeline.jsonl")
	if err != nil {
		r.t.Fatal(err)
	}
	var last map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(body), []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["step"] == step {
			last = m
		}
	}
	if last == nil {
		r.t.Fatalf("the timeline has no %s step:\n%s", step, body)
	}
	return last
}

// holdoutPlan is the id of the rig's plan task, apart from the other rigs' in the shared store.
func (r *rig) holdoutPlan() string { return "plan-" + r.task }

func holdoutJSON(id, claim, inputs, expected string) string {
	b, _ := json.Marshal(map[string]string{"id": id, "claim": claim, "inputs": inputs, "expected": expected})
	return string(b)
}

func holdouts(items ...string) string { return `{"holdouts":[` + strings.Join(items, ",") + `]}` }

const doorClaim = "The door stays shut until a key that fits turns the lock"

// The confirmation round runs in one model call: the model proposes claims beside the plan's criteria and
// past failures. A compound claim is an ask and is refused. No code is drafted and nothing runs.
func TestARoundProposesClaimsWithoutCode(t *testing.T) {
	r := planRig(t, holdoutCriteriaPlan())
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "r1", Kind: "agent", Track: "direct", Status: "done", Repository: r.repo, Source: factoryd.SourceRevert, IssueNumber: 5000 + r.n,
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
	want := []factoryd.PlanProof{{Idx: 1, Round: 1, ID: "door_state", Origin: factoryd.ProofOriginHoldout, Claim: doorClaim,
		Inputs: "POST /doors/1/open with key 9", Expected: "403 and the door row still shut", State: factoryd.ProofProposed}}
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
	step := r.timelineLine(r.holdoutPlan(), "holdouts_proposed")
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

// The door refuses an id off the charset, a claim with a question mark, an ask, and an id a plan
// criterion holds, each by its line. A claim of 220 runes passes, and a cited past failure decodes.
func TestTheProposalDoorRefusesWhatTheBoundsDoNotAdmit(t *testing.T) {
	r := planRig(t, holdoutCriteriaPlan())
	door := `{"id":"door_state","claim":"The door stays shut","inputs":"key 9","expected":"403","from":"the slug broke on BAD000"}`
	long := holdoutJSON("long_claim", strings.Repeat("é", 220), "i", "e")
	r.gateway.answer(
		holdouts(door,
			holdoutJSON("Bad Id", "c", "i", "e"),
			long,
			holdoutJSON("slug_403", "The issue names no replacement for the slug. Is the 403 the right answer?", "GET /slugs/gone", "403"),
			holdoutJSON("green_login", strings.Repeat("é", 200), "i", "e")),
		holdouts(door, long))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, h := range r.proofRows() {
		ids = append(ids, h.ID)
	}
	asked := r.gateway.lastMessages()
	if !slices.Equal(ids, []string{"door_state", "long_claim"}) || len(asked) != 2 {
		t.Fatalf("ids = %v after %d calls, want door_state and long_claim from the repair", ids, len(asked))
	}
	want := "\nholdouts[1].id: Bad Id is not 2 to 32 lowercase letters, digits and underscores, a letter first" +
		"\nholdouts[3].claim: one statement, no question and no second sentence" +
		"\nholdouts[4].id: green_login is taken: name it apart"
	if !strings.HasSuffix(asked[1], want) {
		t.Fatalf("the repair call = %q, want it to end in %q", asked[1], want)
	}
}

// A claim of two sentences is a background or a compound, not one claim to judge: the answer ladder refuses
// it, and a second proposal of an id taken already in the same answer.
func TestAClaimOfTwoSentencesIsRefused(t *testing.T) {
	r := planRig(t, holdoutCriteriaPlan())
	one := holdoutJSON("one_sentence", "It lists rows sorted by name.", "GET /rows", "200")
	r.gateway.answer(
		holdouts(holdoutJSON("two_sentences", "It lists rows. It sorts them.", "GET /rows", "200"), one, one),
		holdouts(one))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	rows := r.proofRows()
	if len(rows) != 1 || rows[0].ID != "one_sentence" {
		t.Fatalf("rows %+v, want only one_sentence", rows)
	}
	want := "\nholdouts[0].claim: one statement, no question and no second sentence\nholdouts[2].id: one_sentence is taken: name it apart"
	if asked := r.gateway.lastMessages(); len(asked) != 2 || !strings.HasSuffix(asked[1], want) {
		t.Fatalf("calls %q, want the repair call to end in %q", asked, want)
	}
}

// The proof is built from a hold-out's inputs and expected, so the proposal takes them at any length, and a
// claim too: the face shortens the claim. A claim of 300 runes and inputs and expected of 500 each are stored
// whole on the first call.
func TestProposalsTakeLongTextsWhole(t *testing.T) {
	r := planRig(t, holdoutCriteriaPlan())
	claim, inputs, expected := strings.Repeat("c", 300), strings.Repeat("i", 500), strings.Repeat("e", 500)
	r.gateway.answer(holdouts(holdoutJSON("long_texts", claim, inputs, expected)))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	rows := r.proofRows()
	if len(rows) != 1 || len(r.gateway.asked()) != 1 || !strings.HasSuffix(rows[0].Claim, claim) || !strings.HasSuffix(rows[0].Inputs, inputs) || !strings.HasSuffix(rows[0].Expected, expected) {
		t.Fatalf("rows %+v after %d calls, want the one hold-out whole after one", rows, len(r.gateway.asked()))
	}
}

// A refusal leaves the round empty and the timeline names why: the confirmation question stands on its own,
// nothing waits on the model.
func TestARefusedRoundIsRecordedAndLeavesTheRoundEmpty(t *testing.T) {
	r := planRig(t, holdoutCriteriaPlan())
	r.gateway.answer("the model wrote prose", "the model wrote prose", "the model wrote prose")
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	if rows := r.proofRows(); len(rows) != 0 {
		t.Fatalf("rows = %+v, want none", rows)
	}
	if asked, pods := r.gateway.asked(), r.cluster.created(); len(asked) != 3 || len(pods) != 0 {
		t.Fatalf("chats %d, pods %d; want the ladder's three calls and no pod", len(asked), len(pods))
	}
	reason, _ := r.timelineLine(r.holdoutPlan(), "holdouts_not_drafted")["reason"].(string)
	if !strings.HasPrefix(reason, "step holdout-proposer on card "+r.holdoutPlan()+": no answer of its shape after 3 calls") {
		t.Fatalf("reason = %q", reason)
	}
}

// A round asks once: rows of the round mean an activity retry, no second model call.
func TestARoundAsksOnce(t *testing.T) {
	r := planRig(t, holdoutCriteriaPlan())
	seeded := []factoryd.PlanProof{{Idx: 1, Round: 1, ID: "door_state", Origin: factoryd.ProofOriginHoldout, Claim: "c", Inputs: "i", Expected: "e", State: factoryd.ProofProposed}}
	if _, err := r.pg.PutPlanProofs(context.Background(), r.holdoutPlan(), 1, seeded); err != nil {
		t.Fatal(err)
	}
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	if rows := r.proofRows(); !slices.Equal(rows, seeded) {
		t.Fatalf("rows = %+v, want the round's own untouched", rows)
	}
	if asked := r.gateway.asked(); len(asked) != 0 {
		t.Fatalf("%d model calls, want none", len(asked))
	}
}

// A criterion's proof the prover filed at a round is no hold-out of it: the round's hold-outs are asked still,
// numbered after the row.
func TestARoundThatHoldsOnlyACriterionsProofIsAsked(t *testing.T) {
	r := planRig(t, holdoutCriteriaPlan())
	filed := factoryd.PlanProof{Idx: 1, Round: 1, ID: "green_login", Origin: factoryd.ProofOriginCriterion, Criterion: "green_login", State: factoryd.ProofFiled,
		Path: "proofs/green_login/green_login_test.go", Suite: "./proofs/green_login", Name: "TestGreenLogin", Code: "package green_login"}
	if _, err := r.pg.PutPlanProofs(context.Background(), r.holdoutPlan(), 1, []factoryd.PlanProof{filed}); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(holdouts(holdoutJSON("key_log", "Every key turn lands in the log", "three turns of key 7", "three log rows")))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	want := []factoryd.PlanProof{filed, {Idx: 2, Round: 1, ID: "key_log", Origin: factoryd.ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: factoryd.ProofProposed}}
	if rows := r.proofRows(); len(r.gateway.asked()) != 1 || !slices.Equal(rows, want) {
		t.Fatalf("calls %d, rows %+v; want one call and %+v", len(r.gateway.asked()), rows, want)
	}
}

// A new round sweeps the previous round's undecided proposals before it asks; the model may then propose none.
func TestANewRoundSweepsThePreviousRoundsProposals(t *testing.T) {
	p := holdoutCriteriaPlan()
	p.Spec = nil
	r := planRig(t, p)
	if _, err := r.pg.PutPlanProofs(context.Background(), r.holdoutPlan(), 0,
		[]factoryd.PlanProof{{Idx: 1, Round: 0, ID: "old_gap", Origin: factoryd.ProofOriginHoldout, State: factoryd.ProofProposed}}); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(holdouts())
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	rows := r.proofRows()
	if len(rows) != 1 || rows[0].State != factoryd.ProofDropped || rows[0].ID != "old_gap" {
		t.Fatalf("rows = %+v, want the round 0 proposal dropped", rows)
	}
	if len(r.gateway.asked()) != 1 || len(r.cluster.created()) != 0 {
		t.Fatalf("calls %d, pods %d", len(r.gateway.asked()), len(r.cluster.created()))
	}
}

// The confirming answer waits for the round's hold-out clicks, and a normal question's answer does not. Once
// every proposal is decided the answer lands, sweeps older stragglers and signals the planner.
func TestTheConfirmingAnswerWaitsForTheHoldoutDecisions(t *testing.T) {
	p := holdoutCriteriaPlan()
	p.Questions = []factoryd.PlanQuestion{
		{Text: "How often does the checker probe a site?", Choices: []string{"30 seconds", "60 seconds", "5 minutes"}, Recommended: "60 seconds", Grounds: "a minute catches an outage soon enough",
			Changes: []string{"The checker probes twice a minute.", "The checker probes once a minute.", "The checker probes every five minutes."}},
		{Text: "How long are the results kept?", Choices: []string{"7 days", "30 days"}, Recommended: "30 days", Grounds: "a month covers a billing cycle",
			Changes: []string{"The results go after a week.", "The results stay a month."}},
	}
	r := planRig(t, p)
	ctx := context.Background()
	if _, err := r.pg.PutPlanProofs(ctx, r.holdoutPlan(), 0,
		[]factoryd.PlanProof{{Idx: 1, Round: 0, ID: "old_gap", Origin: factoryd.ProofOriginHoldout, State: factoryd.ProofProposed}}); err != nil {
		t.Fatal(err)
	}
	r.gateway.answer(holdouts(holdoutJSON("door_state", doorClaim, "i", "e")))
	if err := r.requestPlan(); err != nil {
		t.Fatal(err)
	}
	wf := &signalLog{}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.holdoutPlan(), 1, 1, "", "60 seconds", "alice"); err != nil {
		t.Fatalf("a normal answer waits on nothing: %v", err)
	}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.holdoutPlan(), 1, 3, factoryd.DecisionConfirm, "", "sebastian"); !errors.Is(err, factoryd.ErrHoldoutsOpen) {
		t.Fatalf("the confirming answer: %v", err)
	}
	if err := factoryd.DecideHoldout(ctx, r.pg, r.holdoutPlan(), 1, 2, "okay", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if err := factoryd.AnswerPlan(ctx, r.pg, wf, r.holdoutPlan(), 1, 3, factoryd.DecisionConfirm, "", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wf.got, []string{r.holdoutPlan() + " plan_answered alice revision 1 index 1", r.holdoutPlan() + " plan_answered sebastian revision 1 index 3"}) {
		t.Fatalf("signals %q", wf.got)
	}
	rows := r.proofRows()
	if len(rows) != 2 || rows[0].ID != "old_gap" || rows[0].State != factoryd.ProofDropped || rows[1].ID != "door_state" || rows[1].State != factoryd.ProofOkayed {
		t.Fatalf("rows = %+v, want the round's okayed and the old round swept", rows)
	}
	if open, _ := r.pg.UndecidedProofs(ctx, r.holdoutPlan(), 1); open != 0 {
		t.Fatalf("round 1 holds %d undecided", open)
	}
}

// signalLog is the workflow client that records the signals a task gets.
type signalLog struct {
	factoryd.Workflows
	got []string
}

func (w *signalLog) Signal(_ context.Context, taskID, name string, sig factoryd.TaskSignal) error {
	w.got = append(w.got, fmt.Sprintf("%s %s %s revision %d index %d", taskID, name, sig.Author, sig.Revision, sig.Index))
	return nil
}

// The page of an extra promise shows its claim cut at a word to fit the story's line of StoryMax (240) runes,
// marked with "…". A claim of 60 words keeps 44 of them after "The extra promise: ", 238 runes.
func TestTheHoldoutPageShortensALongClaim(t *testing.T) {
	claim := strings.Repeat("word ", 60)
	page := factoryd.OnHoldout(factoryd.Case{Kind: factoryd.CasePlanConfirmation, TaskID: "t-plan"}, factoryd.HoldoutFact{Idx: 1, Claim: claim})
	face := factoryd.FaceOf(page, factoryd.Facts{CaseFacts: factoryd.FactsOf(page), Card: kernel.Task{ID: "t-plan", Track: policy.TrackPlan}, Case: page})
	if want := "The extra promise: " + strings.Repeat("word ", 43) + "word…"; face.Story.Happened != want {
		t.Errorf("the story says %q, want %q", face.Story.Happened, want)
	}
}
