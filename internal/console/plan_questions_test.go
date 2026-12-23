package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	agentStep      = " Record your analysis and the option you recommend (`attach_analysis`)."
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
	trn.a.level, trn.a.wake, trn.owner = policy.AutonomyFullAuto, true, "sebastian"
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
	const facts = "This revision's extra promises wait to be kept or dropped, and its confirmation waits for them: each is a claim the plan's criteria missed, which a test the building agents never see checks once it is kept. " +
		"Keep or drop each with the answer tool (revision 1, holdout its number, decision keep or drop, your reason as text).\n" +
		"- holdout 4: Two writes with one revision keep the first\n  inputs: two PUTs of revision 3 at once\n  expected: one 200 and one 409"
	keep := func(idx string) string {
		res, _, _ := trn.call(factoryd.OperatorCall{Name: "answer", Arguments: `{"task_id":"t-p","revision":1,"holdout":` + idx + `,"decision":"keep","text":"the request implies it"}`})
		return res
	}
	trn.a.level = policy.AutonomyAutonomous
	if got, want := keep("4"), "Refused: The project runs at autonomous, and below full auto an extra promise is the human's, kept or dropped with Keep it or Drop it on its page of the plan's card."+agentStep; got != want {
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
	const bare = "Dropping a kept extra promise takes your reason in the note, 1 to 1000 characters."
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

// A confirmation that carries a change past what was asked is the
// human's alone, as the intent question it stands for: the agent's
// confirm and its revise are refused at full auto, and the human's
// confirm joins the intent as the change it kept.
func TestAConfirmationThatCarriesTheChangeIsTheHumansAlone(t *testing.T) {
	r, _ := newReadsRig(t)
	plan, _ := json.Marshal(plans.Plan{Summary: "An API."})
	r.patch(t, "t-p", `status = 'waiting-human'`)
	r.rewritePlan(t, "t-p", 1, plan)
	r.questions(t, "t-p", 1, plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: "Confirm revision 1 of the plan.", Intent: policy.IntentWidens,
		Change: []string{"stage export added", "csv_export added", "stage old dropped: Nobody uses it."}})
	r.request(t, kernel.ApprovalRequest{ID: 40, Kind: kernel.ApprovalPlan, TaskID: "t-p", Project: "sf/code", Status: "pending"})
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	agent := trn.a
	agent.decider, agent.level = "agent", policy.AutonomyFullAuto
	const want = "Whether the plan keeps a change past what was asked is the human's decision, made on the plan's card." + agentStep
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
	if err != nil || len(intent) != 1 || intent[0].Author != s.user || intent[0].Text != "Kept the change of revision 1 (stage export added; csv_export added; stage old dropped): Keep the export to one file." {
		t.Fatalf("intent %+v (%v), want the kept change without the planner's reason, and the human's words", intent, err)
	}
}

// An intent question is the human's alone: the agent is refused at full
// auto, and the human's press joins the plan's intent, which the plan's
// drawer lists.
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
	const want = "Whether the plan keeps a change past what was asked is the human's decision, made on the plan's card." + agentStep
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
