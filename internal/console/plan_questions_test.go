package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// askedQuestions are a plan revision's two open questions, of 3 and 2
// choices.
func askedQuestions() []plans.PlanQuestion {
	return []plans.PlanQuestion{
		{Text: "How often does the checker probe a site?", Choices: []string{"30 seconds", "60 seconds", "5 minutes"}},
		{Text: "How long are the results kept?", Choices: []string{"7 days", "30 days"}},
	}
}

// chatTurnOf is the human's turn on the chat project, as the route builds
// it; its stream events land in events.
func (r *rig) chatTurnOf(t *testing.T, s *session, events *[]string) *turn {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/projects/ai-software-factory-code/chat", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	p, ok, err := r.c.projectOf(req.Context(), "ai-software-factory-code")
	if err != nil || !ok {
		t.Fatalf("the chat's project: %v, %v", ok, err)
	}
	v, _ := r.c.inForce(req.Context())
	trn := &turn{c: r.c, r: req, a: actor{s: s, repository: p.Repository, via: kernel.ViaChat}, p: p,
		cfg: v.Document.ChatOf(v.Projects[p.Name])}
	trn.stream(func(line string) error {
		event, data := "", ""
		for _, f := range strings.Split(strings.TrimRight(line, "\n"), "\n") {
			switch {
			case strings.HasPrefix(f, "event: "):
				event = strings.TrimPrefix(f, "event: ")
			case strings.HasPrefix(f, "data: "):
				data = strings.TrimPrefix(f, "data: ")
			}
		}
		*events = append(*events, event+" "+durationField.ReplaceAllString(data, `"duration_ms":0`))
		return nil
	}, nil)
	return trn
}

// planGuardRig is the reads rig's plan t-p #20 waiting at revision 1 with
// the confirmation, or the two questions, open; takeOff names merged cards
// the revision takes off main.
func planGuardRig(t *testing.T, confirmation bool, takeOff ...string) (*rig, *turn, *[]string) {
	t.Helper()
	r, _ := newReadsRig(t)
	plan, _ := json.Marshal(plans.Plan{Summary: "An API.", TakeOffMain: takeOff})
	qs := askedQuestions()
	if confirmation {
		qs = []plans.PlanQuestion{{Kind: plans.QuestionConfirmation, Text: "Does the plan match the spec?"}}
	}
	r.patch(t, "t-p", `status = 'waiting-human'`)
	r.rewritePlan(t, "t-p", 1, plan)
	r.questions(t, "t-p", 1, qs...)
	r.request(t, kernel.ApprovalRequest{ID: 40, Kind: kernel.ApprovalPlan, TaskID: "t-p", Project: "sf/code", Status: "pending"})
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	trn.cfg.Confirm = nil
	return r, trn, &events
}

const (
	refusedOffMain = "Refused: This revision takes merged work off main, or its reverts could not be read, so its confirmation is the human's, made with Confirm the plan on the plan's card."
	refusedBelowC  = "Refused: A plan confirmation below full auto is the human's, made with Confirm the plan on the plan's card."
	refusedBelowA  = "Refused: A plan's answer below full auto is the human's, made on the plan's card with its choices or its Ask for changes."
	agentStep      = " Record your analysis and the option you recommend beside the card's ask (`attach_analysis`)."
	wakeStep       = " Hand the case up with your analysis and the option you recommend (`hand_up`)."
)

// The agent's plan answer in a human's turn is the agent's, whatever line the human typed: the
// plan's guard refuses it below full auto, and at full auto on a revision that takes work off
// main, with the agent's step. The human's press of the same call decides it as the human.
func TestAPlanAnswerIsTheHumansOnlyOnTheirPress(t *testing.T) {
	const confirm = `{"task_id":"t-p","revision":1,"question":1,"decision":"confirm","text":"fine"}`
	const changes = `{"task_id":"t-p","text":"split the API card"}`
	for _, c := range []struct {
		name, level, tool, args, want string
		pressed                       bool
	}{
		{"the agent's confirm at autonomous", policy.AutonomyAutonomous, "answer", confirm, refusedBelowC + agentStep, false},
		{"the agent's confirm at full auto, work off main", policy.AutonomyFullAuto, "answer", confirm, refusedOffMain + agentStep, false},
		{"the agent's request_changes at autonomous", policy.AutonomyAutonomous, "request_changes", changes, refusedBelowA + agentStep, false},
		{"the human's press of the confirm at autonomous", policy.AutonomyAutonomous, "answer", confirm, "Confirmed plan #20", true},
		{"the human's press of request_changes at autonomous", policy.AutonomyAutonomous, "request_changes", changes, "Your change request is on plan #20", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, trn, _ := planGuardRig(t, true, "api")
			fetchIn(t, trn, "answer")
			trn.a.level = c.level
			trn.owner = "sebastian"
			conv, err := r.pg.NewConversation(t.Context(), "sf/code", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			trn.conv = conv
			line, err := r.pg.AddChatMessage(t.Context(), "sf/code", "sebastian", messenger.ChatMessage{Role: "user", Content: "confirm it: the plan matches", Conversation: conv})
			if err != nil {
				t.Fatal(err)
			}
			trn.line = line
			if err := trn.begin(); err != nil {
				t.Fatal(err)
			}
			var res string
			if c.pressed {
				tool, _ := r.c.chatTool(c.tool)
				var in toolInput
				if err := json.Unmarshal([]byte(c.args), &in); err != nil {
					t.Fatal(err)
				}
				trn.a.decider = "member"
				res, _ = trn.runTool(tool, c.args, in)
			} else {
				res, _, _ = trn.call(factoryd.OperatorCall{Name: c.tool, Arguments: c.args})
			}
			if !strings.HasPrefix(res, c.want) || strings.HasPrefix(c.want, "Refused") && res != c.want {
				t.Errorf("result %q, want %q", res, c.want)
			}
		})
	}
}

// The plan buttons' own actor (button, no decider and no level) passes the
// guard on a revision that takes work off main: the confirmation, an answer
// and Request changes.
func TestAPlanButtonPressPassesTheGuard(t *testing.T) {
	r, trn, _ := planGuardRig(t, true, "api")
	fetchIn(t, trn, "answer")
	req := httptest.NewRequest(http.MethodPost, "/tasks/t-p/plan/answer", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, trn.a.s))
	a := button(req)
	if _, err := r.c.doAnswerPlanQuestion(t.Context(), a, "t-p", 1, 1, plans.DecisionConfirm, "fine"); err != nil {
		t.Errorf("the Confirm button: %v", err)
	}
	if _, err := r.c.doRequestChanges(t.Context(), a, "t-p", "split the API card"); err != nil {
		t.Errorf("the Request changes button: %v", err)
	}
}

// A second press of a plan's answer, after the first decided the plan's
// request, is refused in words a human reads: no task id, no store text.
func TestASecondPlanAnswerPressIsRefusedInWords(t *testing.T) {
	r, trn, _ := planGuardRig(t, false)
	req := httptest.NewRequest(http.MethodPost, "/tasks/t-p/plan/answer", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, trn.a.s))
	a := button(req)
	if _, err := r.c.doAnswerPlanQuestion(t.Context(), a, "t-p", 1, 1, "", "30 seconds"); err != nil {
		t.Fatalf("the first press: %v", err)
	}
	if _, err := r.c.doAnswerPlanQuestion(t.Context(), a, "t-p", 1, 2, "", "30 days"); err != nil {
		t.Fatalf("the second question: %v", err)
	}
	_, err := r.c.doAnswerPlanQuestion(t.Context(), a, "t-p", 1, 1, "", "60 seconds")
	var no *refusal
	const want = "Plan #20 waits for no answers now: it was answered already, or it moved on. Reload the board."
	if !errors.As(err, &no) || no.status != http.StatusConflict || no.msg != want {
		t.Errorf("a press after the plan was answered = %v, want 409 %q", err, want)
	}
}

// At full auto the agent keeps an extra promise only on the facts its
// thread holds: a number no open one has is refused with each open one's
// claim, inputs and expected values, and so is a known number while the
// thread lacks them; once a result of the turn carried them it keeps it.
// Below full auto the refusal is the level's, before any facts.
func TestAnExtraPromiseIsKeptOnlyOnTheFactsTheThreadHolds(t *testing.T) {
	r, trn, _ := planGuardRig(t, true)
	fetchIn(t, trn, "answer")
	trn.a.level, trn.a.wake, trn.a.birth, trn.owner = policy.AutonomyFullAuto, true, kernel.EventCaseClimbed, "sebastian"
	conv, err := r.pg.NewConversation(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	trn.conv = conv
	if _, err := r.pg.AddChatMessage(t.Context(), "sf/code", "sebastian", messenger.ChatMessage{Role: "user", Content: "Wake: plan #20 waits.", Conversation: conv}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.PutPlanProofs(t.Context(), "t-p", 1, []gateresults.PlanProof{{Idx: 4, Round: 1, ID: "one_write", Origin: gateresults.ProofOriginHoldout,
		State: gateresults.ProofProposed, Claim: "Two writes with one revision keep the first", Inputs: "two PUTs of revision 3 at once", Expected: "one 200 and one 409"}}); err != nil {
		t.Fatal(err)
	}
	if err := trn.begin(); err != nil {
		t.Fatal(err)
	}
	const facts = "This revision's extra promises wait to be kept or dropped before its confirmation. " +
		"Keep or drop each with the answer tool (revision 1, holdout its number, decision keep or drop, your reason as text). A kept one: The prover writes its hidden test, which no card's brief carries, and the gate on the stage's last card runs it. A red one opens to that card's builder.\n" +
		"- holdout 4: Two writes with one revision keep the first\n  inputs: two PUTs of revision 3 at once\n  expected: one 200 and one 409"
	keep := func(idx string) string {
		res, _, _ := trn.call(factoryd.OperatorCall{Name: "answer", Arguments: `{"task_id":"t-p","revision":1,"holdout":` + idx + `,"decision":"keep","text":"the request implies it"}`})
		return res
	}
	mixed, _, _ := trn.call(factoryd.OperatorCall{Name: "answer", Arguments: `{"task_id":"t-p","action":"drop_promise","holdout":4,"text":"it cannot pass"}`})
	if want := "Refused: Pass either `action` or `holdout`, never both. `action` answers the card's ask, and its action `drop_promise` names promises in `holdouts`. To keep or drop one extra promise, pass `holdout`, the plan's `revision`, `decision` keep or drop and your reason as `text`."; mixed != want {
		t.Errorf("an action with a holdout: %q, want %q", mixed, want)
	}
	trn.a.level = policy.AutonomyAutonomous
	if got, want := keep("4"), "Refused: The project runs at autonomous, and below full auto an extra promise is the human's, kept or dropped with Keep it or Drop it on its page of the plan's card."+wakeStep; got != want {
		t.Errorf("below full auto: %q, want %q", got, want)
	}
	trn.a.level = policy.AutonomyFullAuto
	if got, want := keep("2"), "Refused: Revision 1 of plan #20 has no open extra promise 2. "+facts; got != want {
		t.Errorf("an unknown number: %q, want %q", got, want)
	}
	got := keep("4")
	if want := "Refused: Extra promise 4 of plan #20 is decided on its claim, inputs and expected values, which this thread does not hold yet: read them here, then keep or drop it. " + facts; got != want {
		t.Errorf("a number whose facts the thread lacks: %q, want %q", got, want)
	}
	trn.calls = []messenger.ChatToolCall{{Name: "answer", Result: got}}
	if got, want := keep("4"), "Kept extra promise 4 of plan #20. It cannot be undone."; got != want {
		t.Errorf("after the refusal carried the facts: %q, want %q", got, want)
	}
}

// A human drops a kept extra promise on the plan's card: the plan's fold
// lists the extra promises a decision reached, a kept one with Drop it and
// a note, and one a criteria gate of the plan's cards found green as met,
// with no Drop it. A press with no note is refused, the agent is told the
// drop is the human's, and the human's drop with a note takes it off the
// plan, the drawer then showing it dropped with the note.
func TestAHumanDropsAKeptExtraPromiseOnThePlansCard(t *testing.T) {
	r, _ := newReadsRig(t)
	plan, _ := json.Marshal(plans.Plan{Summary: "An API."})
	r.patch(t, "t-p", `status = 'running'`)
	r.rewritePlan(t, "t-p", 1, plan)
	const claim, green = "A label holding a double quote is stored and read back as the same label", "An edge a to b and b to a both draw"
	if _, err := r.pg.PutPlanProofs(t.Context(), "t-p", 1, []gateresults.PlanProof{{Idx: 1, Round: 1, ID: "label_round_trip", Origin: gateresults.ProofOriginHoldout,
		State: gateresults.ProofOkayed, Claim: claim, Inputs: "a label a\"b", Expected: "the label a\"b"},
		{Idx: 2, Round: 1, ID: "edge_pair", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed, Claim: green, Inputs: "edges a-b and b-a", Expected: "two arrows"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-p-int", Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: "sf/code",
		Source: kernel.SourcePlan, Parent: "t-p", PlanKey: "int", Objective: "card"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.DB().ExecContext(t.Context(), `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ('sf/code', 't-p-int', 'gate_criteria', 'factoryd', 'factoryd', '{"holdouts": [{"id": "holdout-2", "verdict": "green"}]}')`); err != nil {
		t.Fatal(err)
	}
	ck, s := r.loggedIn(t)
	opened := drawer(t, r, ck, "t-p", "overview")
	for _, want := range []string{"<h4>The extra promises</h4>", "<b>" + claim + "</b> kept", "<b>" + green + "</b> kept, met at a criteria gate", `data-answer="drop_holdout/kept"`, "Why it goes", `name="verb" value="drop"`} {
		if !strings.Contains(opened, want) {
			t.Fatalf("the plan's drawer lacks %q:\n%s", want, opened)
		}
	}
	if n := strings.Count(opened, `name="index" value=`); n != 1 {
		t.Fatalf("the plan's drawer offers %d drops, want the unmet one's alone:\n%s", n, opened)
	}
	req := httptest.NewRequest(http.MethodPost, "/tasks/t-p/plan/holdout", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	var no *refusal
	const bare = "Write your reason for the drop in the note."
	if err := r.c.doDecideHoldout(t.Context(), button(req), "t-p", 1, 1, "drop", " ", nil); !errors.As(err, &no) || no.status != http.StatusBadRequest || no.msg != bare {
		t.Fatalf("a drop with no note = %v, want 400 %q", err, bare)
	}
	var events []string
	agent := r.chatTurnOf(t, s, &events).a
	agent.decider, agent.level = "agent", policy.AutonomyFullAuto
	const human = "Extra promise 1 of plan #20 is kept, and a kept one is the human's to drop, with Drop it and a note on the plan's card. Tell the human why it should go, and leave the drop to the human."
	if err := r.c.doDecideHoldout(t.Context(), agent, "t-p", 1, 1, "drop", "the merged parser refuses a double quote", nil); !errors.As(err, &no) || no.status != http.StatusConflict || no.msg != human {
		t.Fatalf("the agent's drop = %v, want 409 %q", err, human)
	}
	const why = "The merged parser refuses a double quote in a label."
	if err := r.c.doDecideHoldout(t.Context(), button(req), "t-p", 1, 1, "drop", why, nil); err != nil {
		t.Fatalf("the human's drop: %v", err)
	}
	rows, err := r.pg.PlanProofs(t.Context(), "t-p")
	if err != nil || len(rows) != 2 || rows[0].State != gateresults.ProofDropped || rows[0].DropReason != why {
		t.Fatalf("rows %+v (%v), want the extra promise dropped with the note", rows, err)
	}
	opened = drawer(t, r, ck, "t-p", "overview")
	if !strings.Contains(opened, "<b>"+claim+"</b> dropped") || !strings.Contains(opened, why) || strings.Contains(opened, `data-answer="drop_holdout/kept"`) {
		t.Fatalf("the drawer after the drop:\n%s", opened)
	}
}

// A confirmation that carries a change of the spec's outcome past what was
// asked is the human's alone, as the intent question it stands for: the
// agent's confirm and its revise are refused at full auto, and the human's
// confirm joins the intent as the change it kept.
func TestAConfirmationThatCarriesTheChangeIsTheHumansAlone(t *testing.T) {
	r, _ := newReadsRig(t)
	plan, _ := json.Marshal(plans.Plan{Summary: "An API."})
	r.patch(t, "t-p", `status = 'waiting-human'`)
	r.rewritePlan(t, "t-p", 1, plan)
	r.questions(t, "t-p", 1, plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan.", Intent: policy.IntentWidens,
		Change: []string{plans.OutcomeChanged, "stage export added", "csv_export added", "stage old dropped: Nobody uses it."}})
	r.request(t, kernel.ApprovalRequest{ID: 40, Kind: kernel.ApprovalPlan, TaskID: "t-p", Project: "sf/code", Status: "pending"})
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	agent := trn.a
	agent.decider, agent.level = "agent", policy.AutonomyFullAuto
	const want = "Whether the plan keeps a change of the spec's outcome past what was asked is the human's decision, made on the plan's card." + agentStep
	for _, decision := range []string{plans.DecisionConfirm, factoryd.DecisionRevise} {
		_, err := r.c.doAnswerPlanQuestion(t.Context(), agent, "t-p", 1, 1, decision, "Fine by the plan.")
		var no *refusal
		if !errors.As(err, &no) || no.status != http.StatusConflict || no.msg != want {
			t.Fatalf("the agent's %s = %v, want 409 %q", decision, err, want)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/tasks/t-p/plan/answer", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	if _, err := r.c.doAnswerPlanQuestion(t.Context(), button(req), "t-p", 1, 1, plans.DecisionConfirm, "Keep the export to one file."); err != nil {
		t.Fatalf("the human's confirm: %v", err)
	}
	intent, err := r.pg.PlanIntent(t.Context(), "t-p")
	if err != nil || len(intent) != 1 || intent[0].Author != s.user || intent[0].Text != "Kept the change of revision 1 (the outcome changed; stage export added; csv_export added; stage old dropped): Keep the export to one file." {
		t.Fatalf("intent %+v (%v), want the kept change without the planner's reason, and the human's words", intent, err)
	}
}

// A confirmation that carries a change past what was asked of the
// criteria and the stages alone is the agent's at full auto: its confirm
// passes the plan's guard.
func TestAConfirmationThatCarriesACriteriaChangeIsTheAgentsAtFullAuto(t *testing.T) {
	r, _ := newReadsRig(t)
	plan, _ := json.Marshal(plans.Plan{Summary: "An API."})
	r.patch(t, "t-p", `status = 'waiting-human'`)
	r.rewritePlan(t, "t-p", 1, plan)
	r.questions(t, "t-p", 1, plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan.", Intent: policy.IntentWidens,
		Change: []string{"stage export added", "csv_export added"}})
	r.request(t, kernel.ApprovalRequest{ID: 40, Kind: kernel.ApprovalPlan, TaskID: "t-p", Project: "sf/code", Status: "pending"})
	_, s := r.loggedIn(t)
	var events []string
	agent := r.chatTurnOf(t, s, &events).a
	agent.decider, agent.level = "agent", policy.AutonomyFullAuto
	if _, err := r.c.doAnswerPlanQuestion(t.Context(), agent, "t-p", 1, 1, plans.DecisionConfirm, "The export is what the issue asks for."); err != nil {
		t.Fatalf("the agent's confirm = %v, want it passed", err)
	}
}

// An intent question whose change lines change the spec's outcome is the
// human's alone: the agent is refused at full auto, and the human's press
// joins the plan's intent, which the plan's drawer lists.
func TestAnIntentQuestionIsTheHumansAlone(t *testing.T) {
	r, _ := newReadsRig(t)
	plan, _ := json.Marshal(plans.Plan{Summary: "An API."})
	r.patch(t, "t-p", `status = 'waiting-human'`)
	r.rewritePlan(t, "t-p", 1, plan)
	r.questions(t, "t-p", 1, plans.PlanQuestion{Kind: plans.QuestionIntent, Text: "The change to plan \u201cAPI\u201d narrows what was asked. Keep the change?",
		Choices: []string{plans.IntentKeep, plans.IntentUndo}, Recommended: plans.IntentKeep, Intent: policy.IntentNarrows, Change: []string{"the outcome changed"}})
	r.request(t, kernel.ApprovalRequest{ID: 40, Kind: kernel.ApprovalPlan, TaskID: "t-p", Project: "sf/code", Status: "pending"})
	ck, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	agent := trn.a
	agent.decider, agent.level = "agent", policy.AutonomyFullAuto
	_, err := r.c.doAnswerPlanQuestion(t.Context(), agent, "t-p", 1, 1, "", plans.IntentKeep)
	var no *refusal
	const want = "Whether the plan keeps a change of the spec's outcome past what was asked is the human's decision, made on the plan's card." + agentStep
	if !errors.As(err, &no) || no.status != http.StatusConflict || no.msg != want {
		t.Fatalf("the agent's answer = %v, want 409 %q", err, want)
	}
	req := httptest.NewRequest(http.MethodPost, "/tasks/t-p/plan/answer", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	if _, err := r.c.doAnswerPlanQuestion(t.Context(), button(req), "t-p", 1, 1, "", plans.IntentUndo); err != nil {
		t.Fatalf("the human's press: %v", err)
	}
	intent, err := r.pg.PlanIntent(t.Context(), "t-p")
	if err != nil || len(intent) != 1 || intent[0].Kind != plans.IntentAnswer || intent[0].Author != s.user ||
		intent[0].Text != "Undid the change of revision 1: the outcome changed." {
		t.Fatalf("intent %+v (%v), want the human's answer", intent, err)
	}
	r.request(t, kernel.ApprovalRequest{ID: 41, Kind: kernel.ApprovalPlan, TaskID: "t-p", Project: "sf/code", Status: "pending"})
	if opened := drawer(t, r, ck, "t-p", "overview"); !strings.Contains(opened, "<h4>Intent</h4>") ||
		!strings.Contains(opened, "An answer by "+s.user+"</p>") || !strings.Contains(opened, "Undid the change of revision 1") {
		t.Fatalf("the drawer lists no intent:\n%s", opened)
	}
}

// Every word a human addresses to the plan on its card joins its intent,
// each with its kind: an answer to a plan question, a change request, a
// replan's note, a message to its running planner session, an answer's
// note on an ask of the plan card. The same doors through the chat carry the project
// agent's writing, in a turn the human started too, and add none.
func TestOnlyAHumansOwnWordsOnThePlanJoinItsIntent(t *testing.T) {
	ctx := t.Context()
	r, trn, _ := planGuardRig(t, false)
	req := httptest.NewRequest(http.MethodPost, "/tasks/t-p/plan/answer", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, trn.a.s))
	human, chat := button(req), trn.a
	chat.decider = "member"
	if _, err := r.c.doAnswerPlanQuestion(ctx, chat, "t-p", 1, 1, "", "30 seconds"); err != nil {
		t.Fatalf("the chat's answer: %v", err)
	}
	if _, err := r.c.doAnswerPlanQuestion(ctx, human, "t-p", 1, 2, "", "30 days"); err != nil {
		t.Fatalf("the human's answer: %v", err)
	}
	for _, a := range []actor{chat, human} {
		if _, err := r.c.doRequestChanges(ctx, a, "t-p", "Split the API card via "+a.via+"."); err != nil {
			t.Fatalf("the change request via %s: %v", a.via, err)
		}
	}
	for _, a := range []actor{chat, human} {
		if _, err := r.c.doReplan(ctx, a, "t-p", "Too wide, via "+a.via+".", false); err != nil {
			t.Fatalf("the replan via %s: %v", a.via, err)
		}
	}
	r.patch(t, "t-p", `status = 'running'`)
	r.c.cfg.Steer = func(context.Context, string, string, string) error { return nil }
	plan, _, err := r.pg.Task(ctx, "t-p")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []actor{chat, human} {
		if _, err := r.c.doSteer(ctx, a, "t-p", "Keep revision 3 as filed, via "+a.via+"."); err != nil {
			t.Fatalf("the message via %s: %v", a.via, err)
		}
		if _, err := r.c.actOn(ctx, a, plan, 0, cases.Resolution{Action: cases.ActNote, Note: "The change request is withdrawn, via " + a.via + "."}, nil); err != nil {
			t.Fatalf("the note via %s: %v", a.via, err)
		}
	}
	got, err := r.pg.PlanIntent(ctx, "t-p")
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, e := range got {
		rows = append(rows, e.Kind+" by "+e.Author+": "+e.Text)
	}
	who := human.s.user
	if want := []string{
		"answer by " + who + ": How long are the results kept?: 30 days",
		"comment by " + who + ": Split the API card via button.",
		"comment by " + who + ": Too wide, via button.",
		"message by " + who + ": Keep revision 3 as filed, via button.",
		"answer by " + who + ": The change request is withdrawn, via button.",
	}; !slices.Equal(rows, want) {
		t.Fatalf("intent %q, want %q", rows, want)
	}
}

// A turn a human started lends the agent none of their rights, whatever the human typed: at
// every autonomy state the agent's hold is a proposal, and its plan answers pass the agent's
// own rules, a proposal where the confirm list names them, refused below full auto once it
// names none, and at full auto the agent's act, in rows that name it as the actor and the
// human as turn_of. No call writes a row as the human.
func TestAHumansTurnLendsTheAgentNoneOfTheirRights(t *testing.T) {
	const confirm = `{"task_id":"t-p","revision":1,"question":1,"decision":"confirm","text":"fine"}`
	const changes = `{"task_id":"t-p","text":"split the API card"}`
	const hold = `{"task_id":"t-c1","reason":"wait for the review"}`
	line := strings.Repeat("main meets the promises: ", 8) + "the acceptance run is green"
	criteria := `{"task_id":"t-p","action":"confirm","reason":"` + line + `"}`
	const proposed = "Proposed to sebastian: "
	for _, c := range []struct{ state, tool, args, want string }{
		{policy.AutonomyManual, "answer", confirm, proposed},
		{policy.AutonomyManual, "request_changes", changes, proposed},
		{policy.AutonomyManual, "hold_card", hold, proposed},
		{policy.AutonomyManual, "answer_criteria", criteria, proposed},
		{policy.AutonomyAssisted, "answer", confirm, proposed},
		{policy.AutonomyAssisted, "request_changes", changes, proposed},
		{policy.AutonomyAssisted, "hold_card", hold, proposed},
		{policy.AutonomyAssisted, "answer_criteria", criteria, proposed},
		{policy.AutonomyAutonomous, "answer", confirm, refusedBelowC + agentStep},
		{policy.AutonomyAutonomous, "request_changes", changes, refusedBelowA + agentStep},
		{policy.AutonomyAutonomous, "hold_card", hold, proposed},
		{policy.AutonomyAutonomous, "answer_criteria", criteria, proposed},
		{policy.AutonomyFullAuto, "answer", confirm, "Confirmed plan #20"},
		{policy.AutonomyFullAuto, "request_changes", changes, "Your change request is on plan #20"},
		{policy.AutonomyFullAuto, "hold_card", hold, proposed},
		{policy.AutonomyFullAuto, "answer_criteria", criteria, proposed},
	} {
		t.Run(c.state+" "+c.tool, func(t *testing.T) {
			r, trn, _ := planGuardRig(t, true)
			r.request(t, kernel.ApprovalRequest{ID: 41, Kind: kernel.ApprovalCriteria, TaskID: "t-p", Project: "sf/code", Status: "pending"})
			level, rule := c.state, policy.MergeHuman
			if c.state == policy.AutonomyFullAuto {
				level, rule = policy.AutonomyAutonomous, policy.MergeAuto
			}
			trn.a.level, trn.a.mergeRule = c.state, rule
			trn.cfg.Confirm = policy.ConfirmFor(level, rule, policy.DefaultChat.Confirm)
			trn.owner = "sebastian"
			conv, err := r.pg.NewConversation(t.Context(), "sf/code", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			trn.conv = conv
			if trn.line, err = r.pg.AddChatMessage(t.Context(), "sf/code", "sebastian", messenger.ChatMessage{Role: "user", Content: "do it, I agree", Conversation: conv}); err != nil {
				t.Fatal(err)
			}
			if err := trn.begin(); err != nil {
				t.Fatal(err)
			}
			fetchIn(t, trn, c.tool)
			before := r.events.count()
			res, _, _ := trn.call(factoryd.OperatorCall{Name: c.tool, Arguments: c.args})
			if !strings.HasPrefix(res, c.want) || strings.HasPrefix(c.want, "Refused") && res != c.want {
				t.Fatalf("result %q, want %q", res, c.want)
			}
			if c.tool == "answer_criteria" && !strings.Contains(res, "reason "+line) {
				t.Errorf("the proposal %q shows no whole line its press confirms", res)
			}
			rows := r.events.all()[before:]
			if ran := !strings.HasPrefix(c.want, proposed) && !strings.HasPrefix(c.want, "Refused"); ran != (len(rows) > 0) {
				t.Fatalf("%d rows for %q", len(rows), res)
			}
			for _, e := range rows {
				if e.Actor != kernel.ChatUser || e.Detail[kernel.TurnOf] != "sebastian" {
					t.Errorf("row %s by %s, turn_of %v: want the agent's in sebastian's turn", e.Kind, e.Actor, e.Detail[kernel.TurnOf])
				}
			}
		})
	}
}

// planWakeRig is plan t-p #20 waiting at revision 1 with qs open, each with
// its case as the plan's ask opens it, at full auto: rung 2 holds the first
// question's case, the others wait at rung 0, as on 2026-12-23. It answers
// the wake's thread and the cases in qs's order, which r.questions keeps
// when each confirmation and intent question comes after the others.
func planWakeRig(t *testing.T, qs ...plans.PlanQuestion) (*rig, *chatGateway, int64, []int64) {
	t.Helper()
	r, g := newReadsRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAutonomous, MergeRule: policy.MergeAuto}}
	plan, _ := json.Marshal(plans.Plan{Summary: "A whiteboard."})
	r.patch(t, "t-p", `status = 'waiting-human', repository = 'sf/code'`)
	r.rewritePlan(t, "t-p", 1, plan)
	r.questions(t, "t-p", 1, qs...)
	r.request(t, kernel.ApprovalRequest{ID: 40, Kind: kernel.ApprovalPlan, TaskID: "t-p", Project: "sf/code", Status: "pending"})
	k, _, err := r.pg.Task(t.Context(), "t-p")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i, q := range qs {
		c, err := factoryd.CaseFromAsk(k, kernel.Event{TaskID: "t-p", Kind: kernel.EventQuestionAsked, Detail: factoryd.PlanAskRow(q, 1, i+1)}, "")
		if err != nil {
			t.Fatal(err)
		}
		if c, _, err = r.pg.OpenCase(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE cases SET owner_rung = 2 WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	conv, err := r.pg.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	return r, g, conv, ids
}

// measuredQuestions are the four questions of the measured revision, their
// choices cut short.
func measuredQuestions() []plans.PlanQuestion {
	return []plans.PlanQuestion{
		{Text: "Where does a write send the revision it builds on?", Choices: []string{"Revision in the JSON body", "If-Match header", "A hash of the text"}, Recommended: "Revision in the JSON body"},
		{Text: "Should the staging smoke test write a real board?", Choices: []string{"Yes", "No"}, Recommended: "Yes"},
		{Text: "How does a client ask for the board text?", Choices: []string{"Either", "Accept header only"}, Recommended: "Either"},
		{Text: "Text A has an Images entry for n4 but no node line.", Choices: []string{"A gains the node line", "The parser makes the node"}, Recommended: "A gains the node line"},
	}
}

// wakeResults are the results of the wake's tool calls on the thread, by
// tool, the last of each.
func wakeResults(t *testing.T, r *rig, conv int64) map[string]string {
	t.Helper()
	rows, err := r.pg.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 30)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{}
	for _, m := range rows {
		for _, tc := range m.ToolCalls {
			results[tc.Name] = tc.Result
		}
	}
	return results
}

// The measured call of 2026-12-23: the wake of question 1's case answers all
// five of revision 1 at once, the three questions and the confirmation at
// rung 0 too, and each case ends resolved by the agent at rung 2. The
// hand-up's schema this turn offers takes a choice of the held question.
func TestAPlanRevisionsAnswersAreOneJudgmentOfItsWake(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, append(measuredQuestions(), plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan."})...)
	const answers = `{"task_id":"t-p","revision":1,"answers":[{"question":1,"text":"Revision in the JSON body"},{"question":2,"text":"Yes"},` +
		`{"question":3,"text":"Either"},{"question":4,"text":"A gains the node line"},{"question":5,"decision":"confirm"}]}`
	g.replies = [][]string{{call(1, "answer", answers)}, {say("Answered revision 1.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	results := wakeResults(t, r, conv)
	equal(t, "the answer", results["answer"],
		"Answered question 1: Revision in the JSON body, question 2: Yes, question 3: Either, question 4: A gains the node line, question 5: confirm of plan #20. It cannot be undone.")
	for _, id := range ids {
		if k, err := r.pg.CaseByID(t.Context(), id); err != nil || k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.By != kernel.ChatUser || k.Resolution.Rung != 2 {
			t.Fatalf("case %d = %+v, %v; want it resolved by the agent at rung 2", id, k, err)
		}
	}
	var props map[string]any
	for _, tool := range g.calls()[0]["tools"].([]any) {
		if f := tool.(map[string]any)["function"].(map[string]any); f["name"] == "hand_up" {
			props = f["parameters"].(map[string]any)["properties"].(map[string]any)
		}
	}
	equal(t, "hand_up's reason", props["reason"], map[string]any{"type": "string", "enum": []any{"intent", "money", "credential"},
		"description": "`intent` when the human's words and the project's documents do not say what is wanted; " +
			"`money` when it needs more money than the policy lets the factory grant; `credential` when it needs a secret or an access the factory lacks"})
	equal(t, "hand_up's recommended", props["recommended"], map[string]any{"type": "object",
		"description": "the plan answer the human is asked to take", "required": []any{"answer"},
		"properties": map[string]any{"answer": map[string]any{"type": "string", "enum": []any{"Revision in the JSON body", "If-Match header", "A hash of the text"},
			"description": "a choice of the question you hold, as written; confirm or revise on a confirmation"}}})
}

// The measured call of 2026-12-24: the agent put a decision on the entry of
// a plain question beside its answer and was refused five times. The entry
// is answered by its text, the decision beside it decides nothing, and the
// confirmation's own entry confirms.
func TestADecisionBesideAQuestionsAnswerDecidesNothing(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, append(measuredQuestions()[:1], plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan."})...)
	const answers = `{"task_id":"t-p","revision":1,"answers":[{"question":1,"text":"Revision in the JSON body","decision":"confirm"},{"question":2,"decision":"confirm"}]}`
	g.replies = [][]string{{call(1, "answer", answers)}, {say("Answered revision 1.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	equal(t, "the answer", wakeResults(t, r, conv)["answer"],
		"Answered question 1: Revision in the JSON body, question 2: confirm of plan #20. It cannot be undone.")
}

// An answer of the list refused for its own reason leaves the others
// stored: the intent question is the human's at full auto, so the result
// names it with why and its case stays open, while the other four resolve.
// A hand-up of a case of another card names the case the turn holds and
// how the turn ends it, and the hand-up of the intent question in this turn
// is refused without calling it another judgment.
func TestAPlanAnswerRefusedForItselfLeavesTheOthersStored(t *testing.T) {
	qs := append(measuredQuestions()[:3],
		plans.PlanQuestion{Kind: plans.QuestionIntent, Text: "The change narrows what was asked. Keep the change?", Choices: []string{plans.IntentKeep, plans.IntentUndo},
			Recommended: plans.IntentKeep, Intent: policy.IntentNarrows, Change: []string{"the outcome changed"}},
		plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan."})
	r, g, conv, ids := planWakeRig(t, qs...)
	other, _, err := r.pg.OpenCase(t.Context(), cases.Case{TaskID: "t-m", Repository: "sf/code", Kind: casekinds.CaseSessionCap, StateKey: "cap", Problem: "#5 is at its session cap."})
	if err != nil {
		t.Fatal(err)
	}
	answers := `{"task_id":"t-p","revision":1,"answers":[{"question":1,"text":"Revision in the JSON body"},{"question":2,"text":"Yes"},` +
		`{"question":3,"text":"Either"},{"question":4,"text":"` + plans.IntentKeep + `"},{"question":5,"decision":"confirm"}]}`
	sibling := fmt.Sprintf(`{"task_id":"t-p","case_id":%d,"found":"The change narrows the ask.","recommendation":"keep it"}`, ids[3])
	elsewhere := fmt.Sprintf(`{"task_id":"t-m","case_id":%d,"found":"The card is at its cap.","recommendation":"give it room"}`, other.ID)
	r.c.cfg.AttachAnalysis = func(context.Context, string, string, string, kernel.Event) error { return nil }
	g.replies = [][]string{{call(3, "hand_up", elsewhere)},
		{call(4, "answer", answers)}, {call(5, "hand_up", sibling)}, {say("Question 4 is the human's.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	rows, err := r.pg.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 30)
	if err != nil {
		t.Fatal(err)
	}
	var analyses []string
	results := map[string]string{}
	for _, m := range rows {
		for _, tc := range m.ToolCalls {
			results[tc.Name] = tc.Result
			if tc.Name == "hand_up" {
				analyses = append(analyses, tc.Result)
			}
		}
	}
	equal(t, "the answer", results["answer"], "Answered question 1: Revision in the JSON body, question 2: Yes, question 3: Either, question 5: confirm of plan #20. "+
		"Question 4 is not answered: Whether the plan keeps a change of the spec's outcome past what was asked is the human's decision, made on the plan's card. Hand the case up with your analysis and the option you recommend (`hand_up`). It cannot be undone.")
	for i, id := range ids {
		want := cases.CaseResolved
		if i == 3 {
			want = cases.CaseOpen
		}
		if k, err := r.pg.CaseByID(t.Context(), id); err != nil || k.Status != want {
			t.Fatalf("case %d of question %d = %+v, %v; want it %s", id, i+1, k, err, want)
		}
	}
	equal(t, "the hand-ups", analyses, []string{
		fmt.Sprintf("Refused: Case %d of #5 is with its check-in at rung 0: leave it, and it wakes you as rung 2 if the check-in hands it up. "+
			"This turn holds case %d: end it with `answer` or `hand_up` and its `case_id`, as the wake says.", other.ID, ids[0]),
		fmt.Sprintf("Refused: Case %d is question 4 of revision 1 of plan #20, one judgment with case %d, which this turn holds: its answer goes in the same `answer` call as the others, "+
			"with `revision` 1 and `answers`. A question this turn does not answer climbs to its own wake once the turn ends, where `hand_up` hands it up.", ids[3], ids[0])})
}

// The measured revision held open extra promises: the call's confirmation
// waits for them and is refused for itself with each one's facts, while the
// four questions' answers are stored and their cases resolve.
func TestAPlanConfirmationTheExtraPromisesHoldLeavesTheAnswersStored(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, append(measuredQuestions(), plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan."})...)
	if _, err := r.pg.PutPlanProofs(t.Context(), "t-p", 1, []gateresults.PlanProof{{Idx: 1, Round: 1, ID: "one_write", Origin: gateresults.ProofOriginHoldout,
		State: gateresults.ProofProposed, Claim: "Two writes with one revision keep the first", Inputs: "two PUTs of revision 3 at once", Expected: "one 200 and one 409"}}); err != nil {
		t.Fatal(err)
	}
	const answers = `{"task_id":"t-p","revision":1,"answers":[{"question":1,"text":"Revision in the JSON body"},{"question":2,"text":"Yes"},` +
		`{"question":3,"text":"Either"},{"question":4,"text":"A gains the node line"},{"question":5,"decision":"confirm"}]}`
	g.replies = [][]string{{call(2, "answer", answers)}, {say("The extra promise waits.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	equal(t, "the answer", wakeResults(t, r, conv)["answer"],
		"Answered question 1: Revision in the JSON body, question 2: Yes, question 3: Either, question 4: A gains the node line of plan #20. "+
			"Question 5 is not answered: Plan #20 is not confirmed: This revision's extra promises wait to be kept or dropped before its confirmation. "+
			"Keep or drop each with the answer tool (revision 1, holdout its number, decision keep or drop, your reason as text). A kept one: The prover writes its hidden test, which no card's brief carries, and the gate on the stage's last card runs it. A red one opens to that card's builder.\n"+
			"- holdout 1: Two writes with one revision keep the first\n  inputs: two PUTs of revision 3 at once\n  expected: one 200 and one 409. It cannot be undone.")
	for i, id := range ids {
		want := cases.CaseResolved
		if i == 4 {
			want = cases.CaseOpen
		}
		if k, err := r.pg.CaseByID(t.Context(), id); err != nil || k.Status != want {
			t.Fatalf("case %d of question %d = %+v, %v; want it %s", id, i+1, k, err, want)
		}
	}
}

// measuredAnswers answer the four measured questions of revision 1.
const measuredAnswers = `{"task_id":"t-p","revision":1,"answers":[{"question":1,"text":"Revision in the JSON body"},{"question":2,"text":"Yes"},` +
	`{"question":3,"text":"Either"},{"question":4,"text":"A gains the node line"}]}`

// cutReply is an answer the model's output limit cut before it wrote
// anything: its thinking took the whole limit.
func cutReply() string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "length"}}})
	return string(b)
}

// toolNames are the names of the tools a model call offered, in order.
func toolNames(req map[string]any) []string {
	var names []string
	for _, tool := range req["tools"].([]any) {
		names = append(names, tool.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	return names
}

// lastCallContent is the one message after the system prompt that a case
// wake's last call holds.
func lastCallContent(t *testing.T, req map[string]any) string {
	t.Helper()
	msgs := messages(t, req)
	if len(msgs) != 2 || msgs[0]["role"] != "system" || msgs[1]["role"] != "user" {
		t.Fatalf("the last call's messages = %v, want the system prompt and one message", msgs)
	}
	return msgs[1]["content"].(string)
}

// A wake on a plan's question holds the reads of the plan, its card and the
// planner's sessions and the case's two ends, within its budget: any other
// call, as the measured turn's inspect, is refused with the case and what
// ends the turn, and the answer resolves the case.
func TestAPlanQuestionsWakeHoldsItsReadsAndItsEnds(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, measuredQuestions()...)
	g.replies = [][]string{{call(1, "inspect", `{"command":"git log --oneline -8"}`)}, {call(2, "answer", measuredAnswers)}, {say("Answered revision 1.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	calls := g.calls()
	if len(calls) != 3 {
		t.Fatalf("%d model calls, want 3", len(calls))
	}
	equal(t, "tools", toolNames(calls[0]), []string{"card", "history", "card_step", "plan", "session", "session_steps", "session_step", "session_search",
		"answer", "hand_up", "read_reply"})
	words := 0
	for _, tool := range calls[0]["tools"].([]any) {
		f := tool.(map[string]any)["function"].(map[string]any)
		params, _ := f["parameters"].(map[string]any)
		words += prompts.ToolWords(prompts.Tool{Description: f["description"].(string), Parameters: params})
	}
	if p, _ := prompts.ProfileOf(planQuestionStep, policy.StepChange{}); words > p.BudgetToolWords {
		t.Errorf("the wake's tools hold %d words, over budget_tool_words %d", words, p.BudgetToolWords)
	}
	equal(t, "the refusal", wakeResults(t, r, conv)["inspect"], fmt.Sprintf("Refused: this turn decides case %d, a plan's question, and `inspect` is none of its tools: "+
		"it reads the plan, its card and the planner's sessions. End the case with `answer` on the plan's revision, or hand it up with `hand_up`, its `case_id` and the recommended answer.", ids[0]))
	if k, err := r.pg.CaseByID(t.Context(), ids[0]); err != nil || k.Status != cases.CaseResolved {
		t.Fatalf("case %d = %+v, %v; want it resolved", ids[0], k, err)
	}
}

// A plan question's wake that reaches its time gets one last call: on the
// wake's text and the start of each result the turn read, not the turn's
// context, offering the case's two ends alone and made to call one. Its
// answer ends the case.
func TestAPlanQuestionsWakeAtItsTimeEndsTheCaseInItsLastCall(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, measuredQuestions()...)
	r.ledger.caseTurn = time.Second
	g.slow = 1200 * time.Millisecond
	g.replies = [][]string{{call(1, "plan", `{"task_id":"t-p"}`)}, {call(2, "answer", measuredAnswers)}}
	const wake = "Wake: 1 case waits for the factory agent: #20. This turn has 1s; past it, its last call may only end the case."
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, wake, []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	calls := g.calls()
	if len(calls) != 2 {
		t.Fatalf("%d model calls, want 2", len(calls))
	}
	equal(t, "the last call's tools", toolNames(calls[1]), []string{"answer", "hand_up"})
	equal(t, "the last call's tool choice", calls[1]["tool_choice"], "required")
	content := lastCallContent(t, calls[1])
	head := wake + "\n\n---\nThis turn ends here, as the turn ran its 1s: this is its last call.\nWhat this turn called, each result cut to its start:\n- plan {\"task_id\":\"t-p\"}: revision 1, sha256 "
	tail := fmt.Sprintf("\nEnd case %d now with what you found: `answer` as the wake says, or `hand_up` with its `case_id`, your findings and the recommended answer, "+
		"and its `reason` when the decision is yours.", ids[0])
	if !strings.HasPrefix(content, head) || !strings.HasSuffix(content, tail) || strings.Count(content, "\n- ") != 1 || strings.Contains(content, "The project now") {
		t.Fatalf("the last call reads %q; want the wake, why it ends, the plan read's start alone and the case's end", content)
	}
	if k, err := r.pg.CaseByID(t.Context(), ids[0]); err != nil || k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.Rung != 2 {
		t.Fatalf("case %d = %+v, %v; want it resolved by the agent at rung 2", ids[0], k, err)
	}
}

// The measured turn of 2026-12-23 on whiteboard3: a call cut at its output
// limit before it wrote anything gets the case's last call instead of a row
// that asks a human to send a message, at low thinking depth, as case
// 16831's turn of 2026-12-24 thought its last call's whole limit away at
// big's own depth. Each call of the 10 minute turn asks (200 s - 19 s) ×
// 36 = 6516 tokens, a third of it at the slowest rate, and the cuts name
// that limit. A first cut call goes again at low depth, and when that call
// is cut too the case gets its last call. When that call is cut too the case
// goes to a human at once, with why.
func TestAPlanQuestionsWakeCutAtItsOutputLimitHandsTheCaseUp(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, measuredQuestions()...)
	var handed []string
	r.c.cfg.HandUpRung2 = func(_ context.Context, _ string, id int64, found string, _ factoryd.RungTwoRecommendation, _ []cases.CaseRead) (int64, error) {
		handed = append(handed, fmt.Sprintf("%d %s", id, found))
		return id, nil
	}
	g.replies = [][]string{{call(1, "card", `{"task_id":"t-p"}`)}, {cutReply()}, {cutReply()}, {cutReply()}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	calls := g.calls()
	if len(calls) != 4 {
		t.Fatalf("%d model calls, want 4", len(calls))
	}
	equal(t, "the repeat's tools", toolNames(calls[2]), toolNames(calls[1]))
	equal(t, "the last call's tools", toolNames(calls[3]), []string{"answer", "hand_up"})
	equal(t, "the calls' thinking depth", []any{calls[0]["reasoning_effort"], calls[1]["reasoning_effort"], calls[2]["reasoning_effort"], calls[3]["reasoning_effort"]}, []any{nil, nil, "low", "low"})
	equal(t, "the calls' output limits", []any{calls[0]["max_tokens"], calls[1]["max_tokens"], calls[2]["max_tokens"], calls[3]["max_tokens"]}, []any{6516.0, 6516.0, 6516.0, 6516.0})
	if content := lastCallContent(t, calls[3]); !strings.Contains(content, "\nThis turn ends here, as a call was cut at its output limit of 6516 tokens before it wrote anything: this is its last call.\n") {
		t.Fatalf("the last call reads %q; want why the turn ends", content)
	}
	const found = "The factory agent did not answer: a call was cut at its output limit of 6516 tokens before it wrote anything, and its last call was cut at its output limit of 6516 tokens."
	equal(t, "the hand-up", handed, []string{fmt.Sprintf("%d %s", ids[0], found)})
	rows, err := r.pg.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 30)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "the turn's last row", rows[len(rows)-1].Content, fmt.Sprintf("Case %d went to a human. %s", ids[0], found))
	if slices.ContainsFunc(rows, func(m messenger.ChatMessage) bool { return strings.Contains(m.Content, "a message to try again") }) {
		t.Fatal("a row asks a human to send a message, which no human of a wake reads")
	}
}

// A case wake's first call cut with nothing written goes again with the
// turn's full tool list at low depth, no last call in its request, and its
// answer ends the case.
func TestACaseWakesFirstCutCallGoesAgainAtLowDepth(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, measuredQuestions()...)
	g.replies = [][]string{{cutReply()}, {call(1, "answer", measuredAnswers)}, {say("Answered revision 1.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	calls := g.calls()
	if len(calls) != 3 {
		t.Fatalf("%d model calls, want 3", len(calls))
	}
	equal(t, "the repeat's tools", toolNames(calls[1]), toolNames(calls[0]))
	if slices.Equal(toolNames(calls[1]), []string{"answer", "hand_up"}) {
		t.Fatal("the repeat offers the last call's two tools")
	}
	equal(t, "the calls' thinking depth", []any{calls[0]["reasoning_effort"], calls[1]["reasoning_effort"]}, []any{nil, "low"})
	if b, _ := json.Marshal(calls[1]["messages"]); strings.Contains(string(b), "this is its last call") {
		t.Fatalf("the repeat's messages carry a last call: %s", b)
	}
	if k, err := r.pg.CaseByID(t.Context(), ids[0]); err != nil || k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.Rung != 2 {
		t.Fatalf("case %d = %+v, %v; want it resolved by the agent at rung 2", ids[0], k, err)
	}
}

// Two cut calls in a row send the turn to its last call after the second.
func TestACaseWakesSecondCutCallGoesToItsLastCall(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, measuredQuestions()...)
	g.replies = [][]string{{cutReply()}, {cutReply()}, {call(1, "answer", measuredAnswers)}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	calls := g.calls()
	if len(calls) != 3 {
		t.Fatalf("%d model calls, want 3", len(calls))
	}
	equal(t, "the last call's tools", toolNames(calls[2]), []string{"answer", "hand_up"})
	if !strings.Contains(lastCallContent(t, calls[2]), "this is its last call") {
		t.Fatal("the third call is not the last call")
	}
}

// The measured confirmation wake of 2026-12-23 on whiteboard3 called
// attach_analysis to note its reasons before it confirmed, and the call
// handed the case to a human. A case's wake holds hand_up, which says it
// hands the case up, and not attach_analysis: that call is refused naming
// both ends, the case stays the agent's, and its answer confirms with its
// reasons in text. A human's turn holds attach_analysis, and hand_up is
// refused there naming it.
func TestACaseWakesDoorToAHumanIsHandUp(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan."})
	var recorded []string
	r.c.cfg.AttachAnalysis = func(_ context.Context, taskID, found, _ string, _ kernel.Event) error {
		recorded = append(recorded, taskID+" "+found)
		return nil
	}
	r.c.cfg.HandUpRung2 = func(_ context.Context, _ string, id int64, found string, _ factoryd.RungTwoRecommendation, _ []cases.CaseRead) (int64, error) {
		recorded = append(recorded, fmt.Sprintf("hand-up %d %s", id, found))
		return id, nil
	}
	analysis := fmt.Sprintf(`{"case_id":%d,"found":"Revision 1 states the spec as issue #1 asks for it.","recommendation":"Confirm.","task_id":"t-p"}`, ids[0])
	g.replies = [][]string{{call(1, "attach_analysis", analysis)},
		{call(2, "answer", `{"task_id":"t-p","revision":1,"answers":[{"question":1,"decision":"confirm","text":"Revision 1 states the spec as the issue asks for it."}]}`)},
		{say("Confirmed revision 1.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	calls := g.calls()
	if len(calls) != 3 {
		t.Fatalf("%d model calls, want 3", len(calls))
	}
	var about string
	for _, tool := range calls[0]["tools"].([]any) {
		if f := tool.(map[string]any)["function"].(map[string]any); f["name"] == "hand_up" {
			about = f["description"].(string)
		}
	}
	if !strings.HasPrefix(about, "Hand the case your wake holds to a human, with what you found and recommend. It cannot be undone;") ||
		slices.Contains(toolNames(calls[0]), "attach_analysis") {
		t.Fatalf("the wake's tools %v, hand_up's text %q: want hand_up, saying it hands the case up, and no attach_analysis", toolNames(calls[0]), about)
	}
	equal(t, "the refused analysis", wakeResults(t, r, conv)["attach_analysis"], fmt.Sprintf("Refused: this turn holds case %d, and `attach_analysis` moves no case: "+
		"hand it to a human with `hand_up`, or decide it with `answer`, your reasons in its text.", ids[0]))
	if k, err := r.pg.CaseByID(t.Context(), ids[0]); err != nil || k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.Rung != 2 || len(recorded) != 0 {
		t.Fatalf("case %d = %+v, %v, recorded %q; want it resolved by the agent and nothing handed up or recorded", ids[0], k, err, recorded)
	}

	_, s := r.loggedIn(t)
	var events []string
	result, _, status := r.chatTurnOf(t, s, &events).call(factoryd.OperatorCall{Name: "hand_up", Arguments: analysis})
	equal(t, "hand_up in a human's turn", []any{result, status}, []any{"Refused: `hand_up` hands up the case a wake holds, and this turn holds none: " +
		"record what you found beside a card's ask with `attach_analysis`.", http.StatusConflict})
}

// The measured confirmation call of 2026-12-23 on whiteboard3 named a
// decision and no question, and its refusal said "Question 0 takes an
// answer, not a decision". A plan question's wake offers answer with the
// plan's parameters alone; a decision that names no question decides the
// revision's confirmation, refused here with what still blocks it and how
// to settle it; a decision on another question is refused naming the
// confirmation's number; and once the question is answered and the extra
// promise kept the decision confirms.
func TestAPlanConfirmationIsTheDecisionThatNamesNoQuestion(t *testing.T) {
	r, g, conv, ids := planWakeRig(t, measuredQuestions()[0], plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan."})
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE cases SET owner_rung = CASE WHEN id = $2 THEN 2 ELSE 0 END WHERE id IN ($1, $2)`, ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.PutPlanProofs(t.Context(), "t-p", 1, []gateresults.PlanProof{{Idx: 1, Round: 1, ID: "one_write", Origin: gateresults.ProofOriginHoldout,
		State: gateresults.ProofProposed, Claim: "Two writes with one revision keep the first", Inputs: "two PUTs of revision 3 at once", Expected: "one 200 and one 409"}}); err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{
		{call(1, "answer", `{"task_id":"t-p","revision":1,"question":1,"decision":"confirm"}`)},
		{call(5, "answer", `{"task_id":"t-p","revision":1,"answers":[{"question":1,"choice":1}]}`)},
		{call(2, "answer", `{"action":"confirm_criteria","args":{"criterion":"","summary":"","task_id":"","title":"","verdict":"met","why":""},"decision":"confirm","revision":1,"task_id":"t-p"}`)},
		{call(3, "answer", `{"task_id":"t-p","revision":1,"holdout":1,"decision":"keep","text":"It restates the spec's rule on stale writes."}`)},
		{call(4, "answer", `{"task_id":"t-p","revision":1,"decision":"confirm","text":"Revision 1 states the issue's scope."}`)},
		{say("Confirmed revision 1.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[1]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	calls := g.calls()
	if len(calls) != 6 {
		t.Fatalf("%d model calls, want 6", len(calls))
	}
	var keys []string
	for _, tool := range calls[0]["tools"].([]any) {
		if f := tool.(map[string]any)["function"].(map[string]any); f["name"] == "answer" {
			keys = slices.Sorted(maps.Keys(f["parameters"].(map[string]any)["properties"].(map[string]any)))
		}
	}
	equal(t, "answer's parameters", keys, []string{"answers", "decision", "holdout", "question", "revision", "task_id", "text"})
	rows, err := r.pg.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 30)
	if err != nil {
		t.Fatal(err)
	}
	var results []string
	for _, m := range rows {
		for _, tc := range m.ToolCalls {
			results = append(results, tc.Result)
		}
	}
	equal(t, "the answers", results, []string{
		"Refused: Question 1 of plan #20 needs an answer, not a decision: the confirmation of revision 1 is question 2.",
		"Answered question 1: Revision in the JSON body of plan #20. It cannot be undone.",
		"Refused: Plan #20 is not confirmed: This revision's extra promises wait to be kept or dropped before its confirmation. " +
			"Keep or drop each with the answer tool (revision 1, holdout its number, decision keep or drop, your reason as text). A kept one: The prover writes its hidden test, which no card's brief carries, and the gate on the stage's last card runs it. A red one opens to that card's builder.\n" +
			"- holdout 1: Two writes with one revision keep the first\n  inputs: two PUTs of revision 3 at once\n  expected: one 200 and one 409",
		"Kept extra promise 1 of plan #20. It cannot be undone.",
		"Confirmed plan #20; its cards file. It cannot be undone."})
	if k, err := r.pg.CaseByID(t.Context(), ids[1]); err != nil || k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.Rung != 2 {
		t.Fatalf("the confirmation's case %d = %+v, %v; want it resolved by the agent at rung 2", ids[1], k, err)
	}
}

// A plan answer past its length is refused with the length it has, so its
// writer knows how far to cut: 4001 characters against the 4000 allowed.
// The 1383 characters of an agent's confirmation pass the length check.
func TestAPlanAnswerPastItsLengthIsRefusedWithItsLength(t *testing.T) {
	r, _ := newReadsRig(t)
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodPost, "/tasks/t-p/plan/answer", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	_, err := r.c.doAnswerPlanQuestion(t.Context(), button(req), "t-p", 1, 1, "", strings.Repeat("a", 4001))
	const want = "Your answer has 4001 characters. Cut it to 4000 or fewer."
	var no *refusal
	if !errors.As(err, &no) || no.status != http.StatusBadRequest || no.msg != want {
		t.Fatalf("the long answer = %v, want 400 %q", err, want)
	}
	_, err = r.c.doAnswerPlanQuestion(t.Context(), button(req), "t-p", 1, 1, "", strings.Repeat("a", 1383))
	if err != nil && strings.HasPrefix(err.Error(), "an answer of 1 to") {
		t.Fatalf("an answer of 1383 characters is refused for its length: %v", err)
	}
}

// hand_up takes its reason at full auto alone: below it the tool's shape
// is as it was.
func TestHandUpTakesAReasonAtFullAutoAlone(t *testing.T) {
	r, _, _ := newChatRig(t)
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	i := slices.IndexFunc(tools, func(tool chatTool) bool { return tool.name == handUpTool })
	for _, level := range []string{policy.AutonomyFullAuto, policy.AutonomyAutonomous, policy.AutonomyManual} {
		trn.a.level = level
		_, has := trn.def(tools[i]).Parameters.(map[string]any)["properties"].(map[string]any)["reason"]
		if has != (level == policy.AutonomyFullAuto) {
			t.Errorf("at %s: hand_up takes a reason %v, want %v", level, has, level == policy.AutonomyFullAuto)
		}
	}
}

// The agent gives a plan's question only an answer that stays inside what
// was asked: an offer by its stored label, its own words by their check now.
// Each refusal names the answers it may give, or that the question is a
// human's, and leaves the other answers stored.
func TestTheAgentAnswersAPlanQuestionOnlyInsideWhatWasAsked(t *testing.T) {
	qs := append(measuredQuestions(), plans.PlanQuestion{Text: "Where does the version show?", Choices: []string{"In the header", "Nowhere"}, Recommended: "In the header"})
	qs[0].OfferLabels = []string{policy.IntentInside, policy.IntentWidens, policy.IntentWidens}
	qs[1].OfferLabels = []string{policy.IntentInside, policy.IntentWidens}
	qs[2].OfferLabels = []string{policy.IntentWidens, policy.IntentContradicts}
	qs[3].OfferLabels = []string{policy.IntentInside, policy.IntentWidens}
	qs[4].OfferLabels = []string{policy.IntentInside, policy.IntentNarrows}
	r, g, conv, ids := planWakeRig(t, qs...)
	r.answerLabels = map[string]string{"Drop the entry": policy.IntentNarrows, "In the footer": policy.IntentInside}
	const answers = `{"task_id":"t-p","revision":1,"answers":[{"question":1,"choice":1},{"question":2,"choice":2},` +
		`{"question":3,"choice":1},{"question":4,"text":"Drop the entry"},{"question":5,"text":"In the footer"}]}`
	g.replies = [][]string{{call(1, "answer", answers)}, {say("Answered two.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	equal(t, "the answer", wakeResults(t, r, conv)["answer"],
		"Answered question 1: Revision in the JSON body, question 5: In the footer of plan #20. "+
			"Question 2 is not answered: The answer \u201cNo\u201d goes beyond what was asked, so only a human may give it, on the plan's card. "+
			"You may give an offered answer that stays inside what was asked: `choice` 1, \u201cYes\u201d. If none of them fits, the question is the human's."+wakeStep+" "+
			"Question 3 is not answered: The answer \u201cEither\u201d goes beyond what was asked, so only a human may give it, on the plan's card. "+
			"No offered answer stays inside what was asked, so the question waits for a human. Leave it there. "+
			"Question 4 is not answered: Your answer leaves out something that was asked, so only a human may give it, on the plan's card. "+
			"You may give an offered answer that stays inside what was asked: `choice` 1, \u201cA gains the node line\u201d. If none of them fits, the question is the human's."+wakeStep+
			" It cannot be undone.")
	for i, id := range ids {
		want := cases.CaseOpen
		if i == 0 || i == 4 {
			want = cases.CaseResolved
		}
		if k, err := r.pg.CaseByID(t.Context(), id); err != nil || k.Status != want {
			t.Fatalf("case %d of question %d = %+v, %v; want it %s", id, i+1, k, err, want)
		}
	}
}

// A human gives a plan's question any offer and any words, unchecked. A
// check that fails stores nothing of the agent's and says to try again.
func TestAHumanGivesAPlanQuestionAnyAnswer(t *testing.T) {
	qs := measuredQuestions()[:2]
	qs[0].OfferLabels = []string{policy.IntentInside, policy.IntentWidens, policy.IntentWidens}
	qs[1].OfferLabels = []string{policy.IntentWidens, policy.IntentContradicts}
	r, _, _, _ := planWakeRig(t, qs...)
	r.answerLabelErr = errors.New("the gateway is gone")
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	ctx := trn.r.Context()
	agent := trn.a
	agent.decider, agent.level = "agent", policy.AutonomyFullAuto
	const unchecked = "The answer could not be checked against what was asked, so it was not given. Try again."
	if _, err := r.c.doAnswerPlanQuestion(ctx, agent, "t-p", 1, 1, "", "A header of our own"); err == nil || err.Error() != unchecked {
		t.Fatalf("the agent's unchecked words: %v, want %q", err, unchecked)
	}
	human := trn.a
	human.decider = "member"
	for i, answer := range []string{"If-Match header", "Write it to a scratch board"} {
		if _, err := r.c.doAnswerPlanQuestion(ctx, human, "t-p", 1, i+1, "", answer); err != nil {
			t.Fatalf("the human's answer to question %d: %v", i+1, err)
		}
	}
}

// While a question of the planner waits, at a human too, the agent's own
// words reach the planner through no other tool and end no case: each act is
// refused with the question and the answer tool. A human's request for
// changes goes through and ends the question.
func TestTheAgentsWordsReachNoPlannerPastAnOpenQuestion(t *testing.T) {
	r, _, conv, ids := planWakeRig(t, measuredQuestions()[0], plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan."})
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE cases SET status = $1, owner_rung = 3 WHERE task_id = 't-p'`, cases.CaseAtHuman); err != nil {
		t.Fatal(err)
	}
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	trn.cfg.Confirm = nil
	trn.a.level, trn.owner, trn.conv = policy.AutonomyFullAuto, "sebastian", conv
	line, err := r.pg.AddChatMessage(t.Context(), "sf/code", "sebastian", messenger.ChatMessage{Role: "user", Content: "how is the plan?", Conversation: conv})
	if err != nil {
		t.Fatal(err)
	}
	trn.line = line
	if err := trn.begin(); err != nil {
		t.Fatal(err)
	}
	const open = "Question 1 of the plan's revision 1 is open. Until it has its answer, you may only answer it: call `answer` with `revision` 1 and an answer that stays inside what was asked. " +
		"If you have none, leave the plan to a human, or hand up the case you hold with `hand_up`."
	for _, c := range []struct{ name, tool, args, want string }{
		{"a request for changes", "request_changes", `{"task_id":"t-p","text":"Add a login page."}`, "Refused: " + open},
		{"a revise in a list", "answer", `{"task_id":"t-p","revision":1,"answers":[{"question":2,"decision":"revise","text":"Add a login page."}]}`, "Refused: Question 2 is not answered: " + open},
		{"a revise alone", "answer", `{"task_id":"t-p","revision":1,"question":2,"decision":"revise","text":"Add a login page."}`, "Refused: " + open},
		{"a confirm with words", "answer", `{"task_id":"t-p","revision":1,"question":2,"decision":"confirm","text":"Add a login page."}`, "Refused: " + open},
		{"a message", "tell_card", `{"task_id":"t-p","text":"Add a login page."}`, "Refused: " + open},
		{"a comment", "comment", `{"task_id":"t-p","text":"Add a login page."}`, "Refused: " + open},
		{"a new brief", "edit", `{"task_id":"t-p","body":"Add a login page."}`, "Refused: " + open},
		{"a replan", "replan", `{"task_id":"t-p","note":"Add a login page."}`, "Refused: " + open},
		{"a close", "close", `{"task_id":"t-p","note":"Add a login page."}`, "Refused: " + open},
	} {
		if !slices.Contains(trn.fetched, c.tool) {
			fetchIn(t, trn, c.tool)
			if c.tool == "edit" {
				// the first call reads how a brief is written
				trn.call(factoryd.OperatorCall{Name: c.tool, Arguments: c.args})
			}
		}
		if res, _, _ := trn.call(factoryd.OperatorCall{Name: c.tool, Arguments: c.args}); res != c.want && (c.tool != "edit" || !strings.HasPrefix(res, c.want+" The edit is kept.")) {
			t.Errorf("%s = %q, want %q", c.name, res, c.want)
		}
	}
	for i, id := range ids {
		if k, err := r.pg.CaseByID(t.Context(), id); err != nil || k.Status != cases.CaseAtHuman {
			t.Fatalf("case %d of question %d = %+v, %v; want it at the human still", id, i+1, k, err)
		}
	}
	human := trn.a
	human.decider = "member"
	if _, err := r.c.doRequestChanges(trn.r.Context(), human, "t-p", "Add a login page."); err != nil {
		t.Fatalf("the human's request for changes: %v", err)
	}
	if k, err := r.pg.CaseByID(t.Context(), ids[0]); err != nil || k.Status != cases.CaseResolved {
		t.Fatalf("the question's case = %+v, %v; want the human's request to end it", k, err)
	}
}

// An offered answer is named by its number alone: a number the question does
// not offer, and a number beside words, are refused, and words that repeat a
// choice are the agent's own, checked now.
func TestAnOfferedAnswerIsNamedByItsNumber(t *testing.T) {
	qs := measuredQuestions()
	for i := range qs {
		qs[i].OfferLabels = slices.Repeat([]string{policy.IntentInside}, len(qs[i].Choices))
	}
	r, g, conv, ids := planWakeRig(t, qs...)
	r.answerLabels = map[string]string{"yes": policy.IntentWidens}
	const answers = `{"task_id":"t-p","revision":1,"answers":[{"question":1,"choice":2},{"question":2,"text":"yes"},{"question":3,"choice":7},{"question":4,"choice":1,"text":"and a test"}]}`
	g.replies = [][]string{{call(1, "answer", answers)}, {say("Answered one.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, kernel.EventCaseClimbed, "Wake: 1 case waits for the factory agent: #20.", []string{"t-p"}, ids[0]); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	equal(t, "the answer", wakeResults(t, r, conv)["answer"], "Answered question 1: If-Match header of plan #20. "+
		"Question 2 is not answered: Your answer goes beyond what was asked, so only a human may give it, on the plan's card. "+
		"You may give an offered answer that stays inside what was asked: `choice` 1, \u201cYes\u201d; `choice` 2, \u201cNo\u201d. If none of them fits, the question is the human's."+wakeStep+" "+
		"Question 3 is not answered: Question 3 of plan #20 has 2 choices, and there is no choice 7. "+
		"Question 4 is not answered: give `choice` for an offered answer or `text` for your own words, never both. It cannot be undone.")
}
