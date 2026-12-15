package console

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The chat waives a criterion on the human's word. Their typed line is the decision's
// authority, the verdict row and the event name them, and the request stays as it was.
func TestChatWaivesACriterionOnTheHumansWord(t *testing.T) {
	r, _, g := newChatRig(t)
	verdictRig(r)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	var calls []string
	r.c.cfg.DecideCriterion = func(_ context.Context, id, cid, verdict, by, reason string) error {
		calls = append(calls, fmt.Sprintf("%s %s %s by %s: %s", id, cid, verdict, by, reason))
		r.tasks.mu.Lock()
		defer r.tasks.mu.Unlock()
		r.tasks.criteria["t-int"] = append(r.tasks.criteria["t-int"], factoryd.CriterionVerdict{
			Criterion: cid, Verdict: verdict, Evidence: reason, Kind: factoryd.CriterionInvariant, Source: "approver", DecidedBy: by})
		return nil
	}
	ck, s := r.loggedIn(t)
	before := r.events.count()
	args := `{"task_id":"t-plan","action":"waive","criterion":"c3","reason":"the timeout is the provider's SLA"}`
	g.replies = [][]string{{call(1, "answer_criteria", args)}, {say("Waived c3.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"waive c3: the timeout is the provider's SLA"}})
	equal(t, "stream", events, []string{
		`tool {"arguments":` + args + `,"duration_ms":0,"name":"answer_criteria","result":"Criterion c3 waived."}`,
		`applied {"result":"Criterion c3 waived.","tool":"answer_criteria"}`,
		`text {"text":"Waived c3."}`, `done {}`})
	if want := []string{"t-plan c3 waived by sebastian: the timeout is the provider's SLA"}; fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	chatRows(t, r.events, before, "sebastian", kernel.Event{Repository: "sf/code", TaskID: "t-plan", IssueNumber: 3,
		Kind: kernel.EventCriterionDecided, Detail: map[string]any{"approval": int64(30), "criterion": "c3", "verb": "waived", "reason": "the timeout is the provider's SLA"}})
	if a := r.approvals.get(30); a.Status != "pending" {
		t.Errorf("the waiver decided the request itself: %+v", a)
	}
	if len(r.acted) != 1 || r.acted[0].Rung != 3 || r.acted[0].By != "sebastian" {
		t.Errorf("Act took %+v, want one answer of sebastian's on rung 3: the typed line is the human's word", r.acted)
	}
}

// grantArgs are answer's arguments for the grant on verdictRig's plan:
// its criteria request 30's case, 7030 on the rig.
const grantArgs = `{"task_id":"t-plan","case_id":7030,"action":"grant_criteria"}`

// grantOnDoIt has the chat propose answer's grant on the plan's criteria
// case and the human press Do it, and answers the press's stream; after
// are the model's replies to what the press answers.
func grantOnDoIt(t *testing.T, r *rig, g *chatGateway, after ...[]string) []string {
	t.Helper()
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{"answer"}}
	ck, s := r.loggedIn(t)
	g.replies = append([][]string{{fetchCall(1, "answer", grantArgs)}}, after...)
	_, events, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"grant the plan one more bounded card"}})
	if len(events) != 3 || !strings.HasPrefix(events[1], `proposal {"arguments":`+grantArgs) || len(tokens) != 1 {
		t.Fatalf("stream %q, tokens %q; want the grant proposed", events, tokens)
	}
	_, events, _ = chatPost(t, r, ck, s, chatPath+"/proposals/"+tokens[0], nil)
	return events
}

// The chat grants one more bounded card on the human's press: answer's
// grant on the plan's criteria case runs on their Do it as theirs, so the
// approval names them, not the chat identity.
func TestChatGrantsTheCriteriaCardOnTheHumansWord(t *testing.T) {
	r, _, g := newChatRig(t)
	verdictRig(r)
	var calls []string
	r.c.cfg.GrantCriteria = func(_ context.Context, id, by string, approval int64) (int, error) {
		calls = append(calls, fmt.Sprintf("grant %s by %s approval %d", id, by, approval))
		return 2, nil
	}
	before := r.events.count()
	events := grantOnDoIt(t, r, g)
	note := "Granted one more bounded card for 2 criteria; the planner drafts it and the board shows it."
	equal(t, "Do it", events, []string{
		`tool {"arguments":` + grantArgs + `,"duration_ms":0,"name":"answer","result":"` + note + `"}`,
		`applied {"result":"` + note + `","tool":"answer"}`, `done {}`})
	if want := []string{"grant t-plan by sebastian approval 30"}; fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	if a := r.approvals.get(30); a.Status != "approved" || a.DecidedBy != "sebastian" || a.DecisionNote != "granted: one more bounded card" {
		t.Errorf("the grant left the request %+v", a)
	}
	if !r.approvals.left[30] {
		t.Error("the grant's decision ended the case itself: it must leave the case to Act")
	}
	chatRows(t, r.events, before, "sebastian", kernel.Event{Repository: "sf/code", TaskID: "t-plan", IssueNumber: 3,
		Kind: kernel.EventCriterionDecided, Detail: map[string]any{"approval": int64(30), "criteria": 2, "verb": "granted"}})
}

// answer_criteria takes no grant: the chat's one grant door is answer on
// the plan's criteria case, which the refusal names, and nothing is granted.
func TestChatGrantsNoCriteriaCardThroughAnswerCriteria(t *testing.T) {
	r, _, g := newChatRig(t)
	verdictRig(r)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	r.c.cfg.GrantCriteria = func(context.Context, string, string, int64) (int, error) {
		t.Fatal("answer_criteria granted a card")
		return 0, nil
	}
	ck, s := r.loggedIn(t)
	args := `{"task_id":"t-plan","action":"grant"}`
	g.replies = [][]string{{call(1, "answer_criteria", args)}, {say("No.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"grant the plan one more bounded card"}})
	refused := "Refused: The action must be `waive`, `confirm`, `met` or `not_met`; a grant answers the plan's criteria case with `answer` and `grant_criteria`."
	equal(t, "stream", events, []string{
		`tool {"arguments":` + args + `,"duration_ms":0,"name":"answer_criteria","result":"` + refused + `"}`, `text {"text":"No."}`, `done {}`})
}

// The chat confirms the delivered cards on the human's word: their line
// in the thread is the evidence the confirmation records.
func TestChatConfirmsTheDeliveredCriteriaOnTheHumansWord(t *testing.T) {
	r, _, g := newChatRig(t)
	verdictRig(r)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	var calls []string
	r.c.cfg.ConfirmDeliveredCriteria = func(_ context.Context, id, by, line string) (int, error) {
		calls = append(calls, fmt.Sprintf("confirm %s by %s: %s", id, by, line))
		return 2, nil
	}
	ck, s := r.loggedIn(t)
	before := r.events.count()
	line := "the pages read well and no endpoint times out: confirm them"
	g.replies = [][]string{{call(1, "answer_criteria", `{"task_id":"t-plan","action":"confirm"}`)}, {say("Confirmed.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {line}})
	note := "Confirmed 2 criteria met on the delivered cards; the request closes on the next sweep."
	equal(t, "stream", events, []string{
		`tool {"arguments":{"task_id":"t-plan","action":"confirm"},"duration_ms":0,"name":"answer_criteria","result":"` + note + `"}`,
		`applied {"result":"` + note + `","tool":"answer_criteria"}`,
		`text {"text":"Confirmed."}`, `done {}`})
	if want := []string{"confirm t-plan by sebastian: " + line}; fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	chatRows(t, r.events, before, "sebastian", kernel.Event{Repository: "sf/code", TaskID: "t-plan", IssueNumber: 3,
		Kind: kernel.EventCriterionDecided, Detail: map[string]any{"approval": int64(30), "criteria": 2, "verb": "met"}})
	if len(r.acted) != 1 || r.acted[0].Rung != 3 || r.acted[0].By != "sebastian" {
		t.Errorf("Act took %+v, want one answer of sebastian's on rung 3: the typed line is the human's word", r.acted)
	}
}

// A wake's turn acts on no human's word, so answer_criteria refuses and nothing is decided.
// Rung 2's turn on a case gets rung 2's text, and a wake on no case gets the text that names
// the human's doors.
func TestChatAnswersCriteriaOnlyOnTheHumansLine(t *testing.T) {
	for _, tc := range []struct{ birth, want string }{
		{"case_climbed", "Refused: Settling a plan's criteria by word is the human's: take `grant_criteria` for one more bounded card, or hand the case up (`hand_up`) with `answer_criteria` (waive) or `confirm_criteria` as the recommendation."},
		{"wake_timer", "Refused: This turn runs on no line the human typed, so their word decides no promise: give them choices with `ask`, or let them answer on the board's card, and `answer_criteria` runs on their word."},
	} {
		t.Run(tc.birth, func(t *testing.T) {
			r, chat, g := newChatRig(t)
			verdictRig(r)
			var calls []string
			r.c.cfg.DecideCriterion = func(_ context.Context, id, cid, verdict, by, reason string) error {
				calls = append(calls, id+" "+cid+" "+verdict)
				return nil
			}
			g.replies = [][]string{{call(1, "answer_criteria", `{"task_id":"t-plan","action":"waive","criterion":"c3","reason":"not mine to decide"}`)}, {say("I asked them.")}}
			conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, tc.birth, "The criteria gap of #3 waits.", nil); err != nil {
				t.Fatalf("StartWake: %v", err)
			}
			rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 3 || len(rows[1].ToolCalls) != 1 || rows[1].Content != "" || rows[2].Content != "I asked them." {
				t.Fatalf("the wake's rows = %+v", rows)
			}
			if got := rows[1].ToolCalls[0].Result; got != tc.want {
				t.Errorf("the wake's tool result = %q\nwant %q", got, tc.want)
			}
			r.tasks.mu.Lock()
			criteria := len(r.tasks.criteria["t-int"])
			r.tasks.mu.Unlock()
			if len(calls) != 0 || criteria != 1 {
				t.Fatalf("a wake without the human's line decided something: calls %v, %d verdict rows", calls, criteria)
			}
		})
	}
}

// A queued human row that the turn lands after its own row is not the
// human's word: the criteria record the line the turn was started for.
func TestCriteriaRecordTheTurnsOwnLineNotALandedRow(t *testing.T) {
	r, _, _ := newChatRig(t)
	verdictRig(r)
	var calls []string
	r.c.cfg.ConfirmDeliveredCriteria = func(_ context.Context, id, by, line string) (int, error) {
		calls = append(calls, fmt.Sprintf("confirm %s by %s: %s", id, by, line))
		return 2, nil
	}
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	trn.cfg.Confirm = []string{}
	trn.owner = "sebastian"
	conv, _ := r.chat.NewConversation(t.Context(), "sf/code", "sebastian")
	trn.conv = conv
	own := "the pages read well: confirm them"
	id, _ := r.chat.AddChatMessage(t.Context(), "sf/code", "sebastian", factoryd.ChatMessage{Conversation: conv, Role: "user", Content: own})
	trn.line = id
	r.chat.AddChatMessage(t.Context(), "sf/code", "sebastian", factoryd.ChatMessage{Conversation: conv, Role: "user", Content: "and what about #12?", Queued: true})
	trn.landUnread()
	if err := trn.begin(); err != nil {
		t.Fatal(err)
	}
	trn.call(factoryd.OperatorCall{Name: "answer_criteria", Arguments: `{"task_id":"t-plan","action":"confirm"}`})
	if want := []string{"confirm t-plan by sebastian: " + own}; fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
}

// A message sent while a turn that takes none runs waits as a queued row and starts its own
// turn when that one ends. The turn reads its line by the landed row's new id, so the human's
// words decide the criteria.
func TestAQueuedMessageDecidesCriteriaOnItsLandedRow(t *testing.T) {
	r, chat, g := newChatRig(t)
	verdictRig(r)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	var calls []string
	r.c.cfg.ConfirmDeliveredCriteria = func(_ context.Context, id, by, line string) (int, error) {
		calls = append(calls, fmt.Sprintf("confirm %s by %s: %s", id, by, line))
		return 2, nil
	}
	ck, s := r.loggedIn(t)
	seedTurns(t, chat, "a", "b", "c")
	g.hold, g.arrived = make(chan struct{}), make(chan struct{}, 4)
	g.replies = [][]string{{call(1, "answer_criteria", `{"task_id":"t-plan","action":"confirm"}`)}, {say("Confirmed.")}}
	line := "the pages read well: confirm them"
	done := make(chan error, 2)
	post := func(text string) {
		_, _, _, err := postStream(r, ck, s, chatPath, url.Values{"message": {text}})
		done <- err
	}
	go post("/compact")
	<-g.arrived
	go post(line)
	var queued int64
	waitUntil(t, "the message stored as queued", func() bool {
		chat.mu.Lock()
		defer chat.mu.Unlock()
		i := slices.IndexFunc(chat.msgs["sf/code sebastian"], func(m factoryd.ChatMessage) bool { return m.Queued && m.Content == line })
		if i >= 0 {
			queued = chat.msgs["sf/code sebastian"][i].ID
		}
		return i >= 0
	})
	close(g.hold)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"confirm t-plan by sebastian: " + line}; fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
	if rows := rowsOf(t, chat, "sebastian", 1); !slices.Contains(rows, "user: "+line) || slices.ContainsFunc(chat.msgs["sf/code sebastian"], func(m factoryd.ChatMessage) bool { return m.ID == queued }) {
		t.Errorf("thread %v: want the line landed under a new id, not %d", rows, queued)
	}
}

// criteriaChatRig is the chat rig with the plan's criteria to confirm and
// no tool on the confirm list; the channel gets each confirmation's
// record.
func criteriaChatRig(t *testing.T) (*rig, *fakeChat, *chatGateway, chan string) {
	t.Helper()
	r, chat, g := newChatRig(t)
	verdictRig(r)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	records := make(chan string, 4)
	r.c.cfg.ConfirmDeliveredCriteria = func(_ context.Context, id, by, line string) (int, error) {
		records <- fmt.Sprintf("confirm %s by %s: %s", id, by, line)
		return 2, nil
	}
	g.replies = [][]string{{call(1, "answer_criteria", `{"task_id":"t-plan","action":"confirm"}`)}, {say("Confirmed.")}}
	return r, chat, g, records
}

// criteriaRecords is every confirmation the rig recorded so far.
func criteriaRecords(records chan string) []string {
	out := []string{}
	for {
		select {
		case line := <-records:
			out = append(out, line)
		default:
			return out
		}
	}
}

// A card answer in words that match none of its choices runs the human's
// chat turn on the row it stores: those words, as the thread shows them,
// decide the criteria.
func TestACardAnswerInWordsDecidesCriteriaOnItsRow(t *testing.T) {
	r, chat, _, records := criteriaChatRig(t)
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: kernel.Task{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13, Objective: "Use a replica?"},
		Question: &factoryd.HumanQuestion{Ask: "Which store?", Choices: []factoryd.QuestionChoice{{Value: "say:Postgres", Label: "Postgres"}, {Value: "say:SQLite", Label: "SQLite"}}}})
	r.tasks.mu.Unlock()
	_, s := r.loggedIn(t)
	words := "the pages read well: confirm them"
	if _, err := r.c.doAnswerValue(t.Context(), actor{s: s, repository: "sf/code", via: kernel.ViaButton}, "t-e", words, "", ""); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the turn's last answer", func() bool {
		rows := rowsOf(t, chat, "sebastian", 1)
		return len(rows) > 0 && rows[len(rows)-1] == "assistant: Confirmed."
	})
	if got, want := criteriaRecords(records), []string{"confirm t-plan by sebastian: About card #13 (t-e): " + words}; !slices.Equal(got, want) {
		t.Errorf("the criteria records %q, want %q", got, want)
	}
}

// An ask's press runs the human's turn on the row it stores: their choice
// decides the criteria.
func TestAnAskPressDecidesCriteriaOnTheChoice(t *testing.T) {
	r, chat, _, records := criteriaChatRig(t)
	ck, s := r.loggedIn(t)
	choice := "They read well: confirm them"
	id, err := chat.AddChatMessage(t.Context(), "sf/code", "sebastian", factoryd.ChatMessage{Conversation: 1, Role: "assistant", Kind: factoryd.MessageAsk,
		Content: "Do the pages read well?", Choices: []string{choice, "Not yet"}})
	if err != nil {
		t.Fatal(err)
	}
	code, _, _ := chatPost(t, r, ck, s, chatPath+"/answer", url.Values{"conversation": {"1"}, "message": {strconv.FormatInt(id, 10)}, "choice": {choice}})
	if got, want := criteriaRecords(records), []string{"confirm t-plan by sebastian: " + choice}; code != http.StatusOK || !slices.Equal(got, want) {
		t.Errorf("the press = %d, the criteria records %q; want 200 and %q", code, got, want)
	}
}
