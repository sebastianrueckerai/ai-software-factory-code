package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// fakeEditStore records the card editor's writes.
type fakeEditStore struct {
	EditStore
	tasks     map[string]Task
	cases     []Case
	asks      map[int64]CaseAsk
	steps     map[int64][]CaseStep
	events    []Event
	chat      []string
	chatSpent float64
	chatRaise float64
	perRepo   []int
	edits     map[int64]CardEdit
	marks     map[int64]string
	repairs   answerRepairs
}

func (f *fakeEditStore) CreateHumanCard(ctx context.Context, t Task, ask HumanAsk) (Task, bool, error) {
	return f.repairs.CreateHumanCard(ctx, t, ask)
}

func (f *fakeEditStore) StandingQuestion(ctx context.Context, repository, marker string) (Task, bool, error) {
	return f.repairs.StandingQuestion(ctx, repository, marker)
}

func (f *fakeEditStore) AddAskLine(ctx context.Context, taskID, source, line string) error {
	return f.repairs.AddAskLine(ctx, taskID, source, line)
}

func (f *fakeEditStore) Task(ctx context.Context, id string) (Task, bool, error) {
	t, ok := f.tasks[id]
	return t, ok, nil
}

func (f *fakeEditStore) EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (Task, error) {
	f.chat = append(f.chat, name)
	return Task{ID: ChatTaskID(name, time.Time{}, at), Kind: KindChat, Status: "running", Repository: repository, BudgetEUR: budget + f.chatRaise, SpentEUR: f.chatSpent}, nil
}

func (f *fakeEditStore) UneditedCases(ctx context.Context, perRepo int) ([]Case, error) {
	f.perRepo = append(f.perRepo, perRepo)
	return f.cases, nil
}

func (f *fakeEditStore) SetCaseEdit(ctx context.Context, id int64, e CardEdit) error {
	f.edits[id] = e
	for i, c := range f.cases {
		if c.ID == id {
			f.cases[i].Edit, f.cases[i].EditError = &e, ""
		}
	}
	return nil
}

func (f *fakeEditStore) SetCaseEditError(ctx context.Context, id int64, e string) error {
	f.marks[id] = e
	for i, c := range f.cases {
		if c.ID == id {
			f.cases[i].EditError = e
		}
	}
	return nil
}

func (f *fakeEditStore) SetCaseWake(ctx context.Context, id int64, rung int, on []string, at *time.Time) error {
	for i, c := range f.cases {
		if c.ID == id {
			f.cases[i].OwnerRung, f.cases[i].WakeOn, f.cases[i].NextWakeAt = rung, on, at
		}
	}
	return nil
}

func (f *fakeEditStore) CaseSteps(ctx context.Context, caseID int64) ([]CaseStep, error) {
	return f.steps[caseID], nil
}

func (f *fakeEditStore) CaseAskOf(ctx context.Context, c Case) (CaseAsk, error) {
	return f.asks[c.ID], nil
}

func (f *fakeEditStore) Record(ctx context.Context, e Event) (int64, error) {
	f.events = append(f.events, e)
	return int64(len(f.events)), nil
}

// editTestBudget is the editor's model client's token budget.
var editTestBudget = TokenBudget{AnswerTokens: 512, HeadroomTokens: 512}

// editLife is the card's life the editor reads: card #12's head alone.
func editLife(context.Context, string) (CardDigest, error) {
	return CardDigest{Head: DigestHead{Issue: 12, BudgetEUR: 3, SpentEUR: 0.4, Status: "in-review", Gate: GateApproval}}, nil
}

func editTask() Task {
	return Task{ID: "t1", Repository: "o/r", RequiredCapabilities: []string{policy.ClassCoder}}
}

func editVersion() policy.Version {
	return policy.Version{Tree: policy.Tree{Document: policy.Document{Classes: map[string]policy.Class{
		policy.ClassCoder: {SupervisorModel: "supervisor"},
	}, Limits: policy.Limits{SupervisorTimeout: 6 * time.Minute}},
		Projects: map[string]policy.ProjectConfig{"proj": {Repository: "o/r"}, "code": {Repository: "sf/code"}}}}
}

// editAskAt is the time of the ask editAsk stores.
var editAskAt = time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC)

// editAsk is an ask that stored a face of two choices, extend and cancel.
func editAsk() CaseAsk {
	return CaseAsk{At: editAskAt, Detail: map[string]any{
		"ask":   "Should the card go on?",
		"why":   "The check-in stopped it.",
		"story": map[string]any{"Happened": "The check-in stopped the card."},
		"offers": []any{
			map[string]any{"value": ActExtend, "label": "Give more room", "effect": "Starts one more session."},
			map[string]any{"value": ActClose, "label": "Stop the card", "effect": "Ends the card."},
		},
	}}
}

// editAnswer is an edit that passes its checks for editAsk's two choices.
const editAnswer = `{"headline": "The check-in stopped the card on an edit outside the exporter.",
	"summary": "The card was to fix the exporter. The check-in found an edit of the importer. A human decides whether it goes on.",
	"effects": ["The card gets one more session to fix the exporter.", "The card ends and its branch is dropped."],
	"detail": "- the importer drops the accent on a round trip"}`

func editCaseStore(c Case, steps ...CaseStep) *fakeEditStore {
	return &fakeEditStore{tasks: map[string]Task{"t1": editTask()}, cases: []Case{c}, asks: map[int64]CaseAsk{c.ID: editAsk()},
		steps: map[int64][]CaseStep{c.ID: steps}, edits: map[int64]CardEdit{}, marks: map[int64]string{}}
}

func cardEditor(store *fakeEditStore, gw *httptest.Server) *CardEditor {
	return &CardEditor{Store: store, CardDigest: editLife, Model: &SupervisorModel{GatewayURL: gw.URL, Budget: editTestBudget},
		Current: editVersion, Clock: func() time.Time { return time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC) }}
}

func editGateway(status int, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

// editPass runs the editor's pass and fails the test on its error.
func editPass(t *testing.T, w *CardEditor) {
	t.Helper()
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// editPasses runs the editor's pass n times over its cases.
func editPasses(t *testing.T, w *CardEditor, n int) {
	t.Helper()
	for range n {
		editPass(t, w)
	}
}

func editCase() Case {
	return Case{ID: 5, TaskID: "t1", Repository: "o/r", Kind: CaseCheckinHuman, Status: CaseAtHuman}
}

func TestCardEditAnswerFaults(t *testing.T) {
	input := map[string]any{"choices": []map[string]string{{"label": "Give more room"}, {"label": "Stop the card"}}}
	base := CardEditAnswer{
		Headline: "The check-in stopped the card.",
		Summary:  "The card was to fix the exporter. The check-in found an importer edit. A human decides.",
		Effects:  []string{"The card gets one more session.", "The card ends."},
	}
	for _, tt := range []struct {
		name   string
		edit   func(*CardEditAnswer)
		faults []string
	}{
		{"clean", func(*CardEditAnswer) {}, nil},
		{"two-sentence headline", func(a *CardEditAnswer) { a.Headline = "The card stopped. It needs you." },
			[]string{"`headline` holds 2 sentences: write one"}},
		{"four-sentence summary", func(a *CardEditAnswer) { a.Summary = "One is here. Two is here. Three is here. Four is here." },
			[]string{"`summary` holds 4 sentences: write at most three"}},
		{"an effect short", func(a *CardEditAnswer) { a.Effects = []string{"The card gets one more session."} },
			[]string{"`effects` holds 1 sentence for 2 choices: write one for each choice, in their order"}},
		{"an empty effect", func(a *CardEditAnswer) { a.Effects = []string{"The card gets one more session.", " "} },
			[]string{"`effects` 2 is empty: say what the choice causes"}},
		{"a two-sentence effect", func(a *CardEditAnswer) {
			a.Effects = []string{"The card gets one more session. It costs more.", "The card ends."}
		}, []string{"`effects` 1 holds 2 sentences: write one"}},
		{"a sum in the headline", func(a *CardEditAnswer) { a.Headline = "The card spent 4.10 EUR and stopped." }, nil},
		{"a sum in the summary", func(a *CardEditAnswer) {
			a.Summary = "The card was to fix the exporter. It spent 4.10 EUR. A human decides."
		},
			[]string{"`summary` names the sum \"4.10 EUR\": the card shows the money next to your text. Write a count of sessions, or a session's worth, not a sum"}},
		{"a sum in an effect", func(a *CardEditAnswer) {
			a.Effects = []string{"The card gets one more session for 4.10 EUR.", "The card ends."}
		}, []string{"`effects` names the sum \"4.10 EUR\": the card shows the money next to your text. Write a count of sessions, or a session's worth, not a sum"}},
		{"a sum in the detail", func(a *CardEditAnswer) { a.Detail = "- the session cost 4.10 EUR" },
			[]string{"`detail` names the sum \"4.10 EUR\": the card shows the money next to your text. Write a count of sessions, or a session's worth, not a sum"}},
		{"a sentence in summary and detail", func(a *CardEditAnswer) { a.Detail = "The check-in found an importer edit." },
			[]string{"`detail` repeats the sentence \"The check-in found an importer edit.\" of `summary`: state each fact in one field"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := base
			a.Effects = slices.Clone(base.Effects)
			tt.edit(&a)
			if got := a.Faults(input); !slices.Equal(got, tt.faults) {
				t.Fatalf("faults = %q, want %q", got, tt.faults)
			}
		})
	}
}

// A sum of money in an effect is refused with what to write in its place,
// so every rung of the answer ladder tells the model the way out, and an
// effect that costs sessions passes.
func TestCardEditorRefusalNamesTheReplacement(t *testing.T) {
	input := map[string]any{"choices": []map[string]string{{"label": "Give more room"}, {"label": "Stop the card"}}}
	a := CardEditAnswer{
		Headline: "The card stopped and needs a human.",
		Summary:  "The card was to fix the importer. The importer's tests fail. A human must decide.",
		Effects:  []string{"The card gets one more session and costs 4.10 EUR.", "The card ends."},
	}
	want := []string{"`effects` names the sum \"4.10 EUR\": the card shows the money next to your text. Write a count of sessions, or a session's worth, not a sum"}
	if got := a.Faults(input); !slices.Equal(got, want) {
		t.Errorf("faults = %q, want %q", got, want)
	}
	a.Effects[0] = "The card costs one more session."
	if got := a.Faults(input); len(got) != 0 {
		t.Errorf("an effect that costs one more session: faults = %q, want none", got)
	}
}

// A case at the human gets its edit from one call booked on the project's chat task, not the
// card. The facts carry the steps' findings, each effect lands on its choice's value in the
// choices' order, and the edit holds the ask it read.
func TestCardEditorEditsACaseOnTheJudgmentBudget(t *testing.T) {
	var body []byte
	var task, purpose, card string
	const bearer = "abc123def456ghi789"
	answer := strings.Replace(editAnswer, "round trip", "round trip, as Authorization: Bearer "+bearer+" shows", 1)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		task, purpose, card = r.Header.Get(gateway.HeaderFactoryTask), r.Header.Get(gateway.HeaderFactoryPurpose), r.Header.Get(gateway.HeaderFactoryCard)
		_, _ = w.Write([]byte(answerReply(answer)))
	}))
	defer gw.Close()
	c := editCase()
	store := editCaseStore(c,
		CaseStep{ID: 1, Rung: 1, Actor: CheckinDecider, Found: "the check-in found a green build", Outcome: StepHandedUp},
		CaseStep{ID: 2, Rung: 2, Actor: "factory agent", Found: "rung two found the last review approved", Decision: ActExtend, Grounds: "one more session ends it", Outcome: StepHandedUp})
	editPass(t, cardEditor(store, gw))
	if task != "t-chat-proj-2026-11" || purpose != policy.PurposeBrief || card != policy.ClassCoder {
		t.Fatalf("the call's task %q purpose %q card %q, want the chat task t-chat-proj-2026-11, brief and the card's class coder", task, purpose, card)
	}
	for _, want := range []string{"the check-in found a green build", "rung two found the last review approved", "one more session ends it",
		"#12 · budget 3.00 spent 0.40 holds 0.00 EUR · in-review, approval", "Give more room", "Stop the card"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the facts lack %q: %s", want, body)
		}
	}
	if strings.Contains(string(body), `\"last_refusal\"`) {
		t.Errorf("the facts carry a last refusal: %s", body)
	}
	got, ok := store.edits[5]
	if !ok {
		t.Fatalf("no edit filed, marks %v", store.marks)
	}
	if got.Headline != "The check-in stopped the card on an edit outside the exporter." ||
		got.Summary != "The card was to fix the exporter. The check-in found an edit of the importer. A human decides whether it goes on." ||
		!strings.HasPrefix(got.Detail, "- the importer drops the accent on a round trip, as Authorization: ") || strings.Contains(got.Detail, bearer) {
		t.Errorf("the edit = %+v, want the answer's texts with the bearer masked", got)
	}
	want := map[string]string{ActExtend: "The card gets one more session to fix the exporter.", ActClose: "The card ends and its branch is dropped."}
	if len(got.Effects) != 2 || got.Effects[ActExtend] != want[ActExtend] || got.Effects[ActClose] != want[ActClose] {
		t.Errorf("the effects = %q, want %q", got.Effects, want)
	}
	if !got.AskAt.Equal(editAskAt) {
		t.Errorf("the edit's ask_at = %s, want the ask's %s", got.AskAt, editAskAt)
	}
	if len(store.marks) != 0 || len(store.events) != 0 {
		t.Fatalf("a good call marked a failure: %v %v", store.marks, store.events)
	}
}

// An answer whose summary names a sum goes to rung 1 of the answer ladder
// within the pass: the retry reads the refusal, and its answer is filed.
func TestCardEditorRefusesASumInTheSummary(t *testing.T) {
	var bodies []string
	answers := []string{
		strings.Replace(editAnswer, "A human decides whether it goes on.", "It spent 4.10 EUR.", 1),
		editAnswer,
	}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		_, _ = w.Write([]byte(answerReply(answers[min(len(bodies), 2)-1])))
	}))
	defer gw.Close()
	store := editCaseStore(editCase())
	editPass(t, cardEditor(store, gw))
	if len(bodies) != 2 || !strings.Contains(bodies[1], "`summary` names the sum") {
		t.Fatalf("rung 1 lacks the refusal: %v", bodies)
	}
	if got := store.edits[5]; got.Summary != "The card was to fix the exporter. The check-in found an edit of the importer. A human decides whether it goes on." || len(store.marks) != 0 {
		t.Fatalf("the edit after rung 1 = %+v, marks %v", got, store.marks)
	}
}

// The editor reads the card's life once per case, and the model reads it
// as the stop's life beside the facts. A life that cannot be read marks
// the case as a failed call does, and no model runs.
func TestCardEditorReadsTheCardsLife(t *testing.T) {
	var body []byte
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(answerReply(editAnswer)))
	}))
	defer gw.Close()
	store := editCaseStore(editCase())
	var read []string
	w := cardEditor(store, gw)
	w.CardDigest = func(ctx context.Context, taskID string) (CardDigest, error) {
		read = append(read, taskID)
		return editLife(ctx, taskID)
	}
	editPass(t, w)
	if len(read) != 1 || read[0] != "t1" {
		t.Fatalf("the editor read the lives of %v, want t1's once", read)
	}
	for _, want := range []string{`\"life\":\"#12 · budget 3.00 spent 0.40 holds 0.00 EUR · in-review, approval`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the model's call lacks %q: %s", want, body)
		}
	}
	if _, ok := store.edits[5]; !ok {
		t.Fatal("the edit was not filed")
	}

	body = nil
	store = editCaseStore(editCase())
	w.Store = store
	w.CardDigest = func(context.Context, string) (CardDigest, error) {
		return CardDigest{}, errors.New("the timeline does not read")
	}
	editPass(t, w)
	if body != nil || store.marks[5] != "the card's life: the timeline does not read" || len(store.events) != 1 {
		t.Fatalf("an unread life: call %s, mark %q, events %v; want no call, the case marked and the failure recorded", body, store.marks[5], store.events)
	}
}

// The edit's call is a supervisor call and waits as long as the policy's
// supervisor_timeout lets one: a model slower than the bound fails the
// case, one inside it files the edit.
func TestCardEditorTakesThePolicysTimeout(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(answerReply(editAnswer)))
	}))
	defer gw.Close()
	for _, tt := range []struct {
		bound time.Duration
		filed bool
	}{{50 * time.Millisecond, false}, {5 * time.Second, true}} {
		store := editCaseStore(editCase())
		w := cardEditor(store, gw)
		w.Current = func() policy.Version {
			v := editVersion()
			v.Document.Limits.SupervisorTimeout = tt.bound
			return v
		}
		editPass(t, w)
		if _, filed := store.edits[5]; filed != tt.filed || (store.marks[5] != "") == tt.filed {
			t.Fatalf("bound %s: filed %v, failure %q; want filed %v", tt.bound, filed, store.marks[5], tt.filed)
		}
	}
}

func TestCardEditorFallback(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "refused", status: http.StatusForbidden, body: "no headroom"},
		{name: "no edit in answer", status: http.StatusOK, body: `{"choices":[{"message":{"content":"hello"}}]}`},
		{name: "broken body", status: http.StatusOK, body: `not json`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gw := editGateway(tt.status, tt.body)
			defer gw.Close()
			store := editCaseStore(editCase())
			editPass(t, cardEditor(store, gw))
			if _, ok := store.edits[5]; ok {
				t.Fatal("a failed call filed an edit")
			}
			if store.marks[5] == "" {
				t.Fatal("the failure was not marked on the case")
			}
			if len(store.events) != 1 || store.events[0].Kind != EventEditFailed {
				t.Fatalf("the failure is not in telemetry: %v", store.events)
			}
		})
	}
}

// A terminal failure marks the case with the failure's class, so the pass
// never retries it, and telemetry hears it once: a pass that meets the same
// mark again records no second event.
func TestCardEditorMarksTerminalFailures(t *testing.T) {
	gw := editGateway(http.StatusOK, `{}`)
	defer gw.Close()
	store := editCaseStore(editCase())
	w := cardEditor(store, gw)
	w.CardDigest = func(context.Context, string) (CardDigest, error) {
		return CardDigest{}, terminalError("the card has no timeline")
	}
	editPasses(t, w, 2)
	if want := EditTerminal + "the card's life: the card has no timeline"; !strings.HasPrefix(store.marks[5], want) {
		t.Fatalf("the mark %q, want it to open with %q", store.marks[5], want)
	}
	if len(store.events) != 1 || store.events[0].Kind != EventEditFailed {
		t.Fatalf("the terminal failure's events = %+v, want one edit_failed", store.events)
	}
}

// The edit rides the brief purpose, so the gateway takes it on the judgment budget. A
// refusal marks the case with the gateway's decision and reason, and the next pass's refusal
// of the same kind keeps the mark and records no second edit_failed.
func TestCardEditorMarksARefusal(t *testing.T) {
	for _, tt := range []struct {
		decision, message, mark string
	}{
		{policy.RefusedBudget, "free headroom 0.000100 EUR fits 2 output tokens", "judgment budget spent"},
		{policy.RefusedMonthCap, "the month cap is spent", "refused_month_cap: the month cap is spent"},
		{"refused_task_status", "task t1 is done", "refused_task_status: task t1 is done"},
	} {
		var purpose, card string
		var calls atomic.Int32
		gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			purpose, card = r.Header.Get(gateway.HeaderFactoryPurpose), r.Header.Get(gateway.HeaderFactoryCard)
			message := tt.message
			if n := calls.Add(1); n > 1 {
				message += fmt.Sprintf(" (day %d.00 EUR)", n)
			}
			w.Header().Set(gateway.HeaderDecision, tt.decision)
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"` + message + `"}}`))
		}))
		store := editCaseStore(editCase())
		w := cardEditor(store, gw)
		editPasses(t, w, 2)
		gw.Close()
		if purpose != policy.PurposeBrief || card != policy.ClassCoder {
			t.Errorf("%s: the call's purpose is %q, its card %q; want %q and the card's class coder", tt.decision, purpose, card, policy.PurposeBrief)
		}
		if store.marks[5] != tt.mark || len(store.events) != 1 {
			t.Errorf("%s: mark %q after %d events, want %q after one", tt.decision, store.marks[5], len(store.events), tt.mark)
		}
	}
}

// A refused judgment budget marks the case once and asks nobody for money:
// the second pass meets the same mark and records no second event.
func TestCardEditorMarksASpentJudgmentBudgetOnce(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(gateway.HeaderDecision, policy.RefusedBudget)
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"message":"the chat's budget is spent"}}`))
	}))
	defer gw.Close()
	store := editCaseStore(editCase())
	w := cardEditor(store, gw)
	editPasses(t, w, 2)
	if want := "judgment budget spent"; store.marks[5] != want {
		t.Fatalf("the case's mark = %q, want %q", store.marks[5], want)
	}
	if len(store.events) != 1 || store.events[0].Kind != EventEditFailed || store.events[0].Detail["case"] != int64(5) {
		t.Fatalf("events = %+v, want one edit_failed of case 5", store.events)
	}
	if len(store.edits) != 0 {
		t.Fatalf("edits %v, want none", store.edits)
	}
}

// A step's finding with URL userinfo and a bearer value is masked in the
// facts the model reads and in the mark of a failed call.
func TestCardEditorMasksSecretsInTheCaseFacts(t *testing.T) {
	var body []byte
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.Header().Set(gateway.HeaderDecision, "refused_capability")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"https://user:pass@host refused Authorization: Bearer abc123def456ghi789"}}`))
	}))
	defer gw.Close()
	store := editCaseStore(editCase(),
		CaseStep{ID: 1, Rung: 1, Found: "cloned https://user:pass@host/r.git with Authorization: Bearer abc123def456ghi789", Outcome: StepHandedUp})
	editPass(t, cardEditor(store, gw))
	for _, leak := range []string{"user:pass", "abc123def456ghi789"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("the facts carry %q: %s", leak, body)
		}
		if strings.Contains(store.marks[5], leak) {
			t.Errorf("the mark carries %q: %s", leak, store.marks[5])
		}
	}
	if store.marks[5] == "" {
		t.Fatal("the refusal was not marked")
	}
}

// A project whose chat task has no money left gets no call: its case is
// marked "judgment budget spent" once, no event repeats, the face shows the
// digest's info, and the pass writes the edit once the budget has room.
func TestCardEditorSkipsASpentProjectAndTakesItUpAgain(t *testing.T) {
	calls := 0
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(answerReply(editAnswer)))
	}))
	defer gw.Close()
	store := editCaseStore(editCase())
	store.chatSpent = 1e6
	w := cardEditor(store, gw)
	editPasses(t, w, 2)
	if calls != 0 || store.marks[5] != "judgment budget spent" || len(store.events) != 1 {
		t.Fatalf("calls %d, mark %q, events %d; want no call, the mark once and one event", calls, store.marks[5], len(store.events))
	}
	face := CaseFace(store.cases[0], Task{}, CaseAsk{Detail: map[string]any{"info": "the digest's info"}})
	if face.Info != "the digest's info" {
		t.Fatalf("the face's info = %q, want the digest's", face.Info)
	}
	store.chatSpent = 0
	editPass(t, w)
	if calls != 1 || store.edits[5].Headline != "The check-in stopped the card on an edit outside the exporter." {
		t.Fatalf("after the raise: calls %d, edit %+v; want one call and the edit", calls, store.edits[5])
	}
}

// A model answer no rung of the answer ladder makes an edit — supervisor,
// supervisor again and premium — marks the case once and is tried again on
// the next pass; a second one is terminal.
func TestCardEditorRetriesANoEditAnswerOnce(t *testing.T) {
	calls := 0
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(answerReply(`{"headline": "cut mid`)))
	}))
	defer gw.Close()
	store := editCaseStore(editCase())
	w := cardEditor(store, gw)
	var marks []string
	for range 3 {
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		marks = append(marks, store.marks[5])
		if strings.HasPrefix(store.marks[5], EditTerminal) {
			store.cases = nil
		}
	}
	if calls != 6 || !strings.HasPrefix(marks[0], noEditMark) || !strings.HasPrefix(marks[1], EditTerminal) {
		t.Fatalf("calls %d, marks %q; want three calls a pass, the first mark %q and the second terminal", calls, marks, noEditMark)
	}
}

// An answer cut at its limit of 1024 tokens on every rung is no edit too:
// the case is marked once with the cause, the next pass hands the cause to
// the model as its last refusal, and its second cut answer is terminal.
func TestCardEditorNamesAnAnswerCutAtItsLimit(t *testing.T) {
	var limits []float64
	var users []string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		limit, _ := body["max_tokens"].(float64)
		limits = append(limits, limit)
		users = append(users, userMessage(body))
		w.Header().Set(gateway.HeaderOutputLimit, fmt.Sprint(limit))
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"answer","arguments":"{\""}}]},"finish_reason":"length"}]}`))
	}))
	defer gw.Close()
	store := editCaseStore(editCase())
	w := cardEditor(store, gw)
	var marks []string
	for range 3 {
		if err := w.Pass(context.Background()); err != nil {
			t.Fatal(err)
		}
		marks = append(marks, store.marks[5])
		if strings.HasPrefix(store.marks[5], EditTerminal) {
			store.cases = nil
		}
	}
	const cause = "the model's answer is no edit: step card-editor on card t1: no answer of its shape after 3 calls, the last on premium: cut at the output limit"
	if !slices.Equal(limits, []float64{1024, 1024, 1024, 1024, 1024, 1024}) || marks[0] != noEditMark+cause || marks[1] != EditTerminal+cause {
		t.Fatalf("asked %v, marks %q; want three calls of 1024 tokens a pass, the first mark %q and the second terminal", limits, marks, noEditMark+cause)
	}
	if !strings.Contains(users[3], `"last_refusal":"`+cause+`"`) {
		t.Fatalf("the second pass's facts carry no last refusal of the cut: %s", users[3])
	}
}

// Every string of the facts is scrubbed as the text it is, so a token at the
// start of a line and a header quoted in a command are masked, and the JSON
// the gateway reads stays valid.
func TestCardEditorMasksLineStartTokensAndQuotedHeaders(t *testing.T) {
	var user string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		user = userMessage(body)
		_, _ = w.Write([]byte(answerReply(editAnswer)))
	}))
	defer gw.Close()
	const token, bearer = "0123456789abcdef0123456789abcdef01234567", "abc123def456ghi789"
	store := editCaseStore(editCase(),
		CaseStep{ID: 1, Rung: 1, Found: "the request:\nAuthorization: token " + token + "\nBearer " + bearer + "\nend", Outcome: StepHandedUp},
		CaseStep{ID: 2, Rung: 2, Found: `it ran curl -H "Authorization: Bearer ` + bearer + `" https://host/x`, Outcome: StepHandedUp})
	editPass(t, cardEditor(store, gw))
	if _, ok := store.edits[5]; !ok || len(store.marks) != 0 {
		t.Fatalf("edits %v, marks %v; want the edit filed", store.edits, store.marks)
	}
	if !json.Valid([]byte(user)) {
		t.Fatalf("the facts are no JSON: %s", user)
	}
	for _, leak := range []string{token, bearer} {
		if strings.Contains(user, leak) {
			t.Errorf("the facts carry %q: %s", leak, user)
		}
	}
}

// A pass takes an equal share of each project's cases: two projects in the
// policy make a share of 10 of the 20.
func TestCardEditorPassTakesAShareOfEachProject(t *testing.T) {
	gw := editGateway(http.StatusOK, `{}`)
	defer gw.Close()
	store := &fakeEditStore{}
	editPass(t, cardEditor(store, gw))
	if !slices.Equal(store.perRepo, []int{10}) {
		t.Fatalf("the shares asked = %v, want one of 10 (20 over the version's two projects)", store.perRepo)
	}
}

// A gateway that refuses for want of money gets one call: the pass makes no
// more for the project while its chat task's budget has not grown, and takes
// it up again once it has.
func TestCardEditorMakesNoCallToARefusingBudgetUntilItGrows(t *testing.T) {
	calls := 0
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set(gateway.HeaderDecision, policy.RefusedBudget)
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"message":"free headroom 0.0001 EUR fits 2 output tokens"}}`))
	}))
	defer gw.Close()
	store := editCaseStore(editCase())
	store.cases = append(store.cases, Case{ID: 6, TaskID: "t1", Repository: "o/r", Kind: CasePolicyClass, Status: CaseAtHuman})
	w := cardEditor(store, gw)
	editPasses(t, w, 5)
	if calls != 1 || len(store.events) != 2 {
		t.Fatalf("calls %d, events %d after five passes; want one call (the second case waits too) and one event per case", calls, len(store.events))
	}
	store.chatRaise = 1
	editPass(t, w)
	if calls != 2 {
		t.Fatalf("calls %d after the raise, want a second", calls)
	}
}

// frozenChat is the gateway's local hold answering every check-in call
// with the named refusal.
type frozenChat struct{ until time.Time }

func (c frozenChat) Call(ctx context.Context, taskID, alias string, in CheckinRequest) (CheckinResponse, error) {
	return CheckinResponse{}, fmt.Errorf("gateway %s: %w", gateway.RefusedProviderLimit,
		&policy.Refusal{Decision: gateway.RefusedProviderLimit, Reason: "Usage limit reached for 5 hour", Until: c.until})
}

// The named refusal of a frozen class sets the case's wake, and the pass skips a case whose
// wake is ahead. The wake is the reset plus the margin, and the pass wakes the case then.
// A check-in inside the same hold records that the class is frozen and raises no flag.
func TestEditWakeAtReset(t *testing.T) {
	g := newMonitorRig(t)
	ctx := context.Background()
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(gateway.HeaderDecision, gateway.RefusedProviderLimit)
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprintf(w, `{"error":{"message":"Usage limit reached for 5 hour"},"reset":%q}`, reset.Format(time.RFC3339))
	}))
	defer gw.Close()
	v := editVersion()
	v.Projects["demo"] = policy.ProjectConfig{Repository: "demo-app/demo-app"}
	if err := g.s.CreateTask(ctx, Task{ID: "t-edit", Kind: "agent", Status: "running", Objective: "x",
		Repository: "demo-app/demo-app", IssueNumber: 21, Track: policy.TrackDirect, BudgetEUR: 3,
		RequiredCapabilities: []string{policy.ClassCoder}}); err != nil {
		t.Fatal(err)
	}
	g.filed(t, "t-edit", 21)
	c, _, err := openAtHuman(ctx, g.s, Case{TaskID: "t-edit", Repository: "demo-app/demo-app", Kind: CaseOther,
		StateKey: "stop", Problem: "the stop", Facts: map[string]any{"reason": "the stop"}})
	if err != nil {
		t.Fatal(err)
	}
	w := &CardEditor{Store: g.s, CardDigest: editLife, Current: func() policy.Version { return v },
		Model: &SupervisorModel{GatewayURL: gw.URL, Budget: editTestBudget}}
	rows := func() (n int, backoff float64) {
		t.Helper()
		if err := g.s.db.QueryRowContext(ctx, `SELECT count(*), min((detail->>'backoff_s')::float8)
			FROM events WHERE kind = $1 AND task_id = $2`, EventEditFailed, "t-edit").Scan(&n, &backoff); err != nil {
			t.Fatal(err)
		}
		return n, backoff
	}
	wake := reset.Add(freezeWakeMargin)

	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n, backoff := rows(); n != 1 || backoff < 3590 || backoff > 3610 {
		t.Fatalf("edit_failed rows = %d, backoff_s %v; want one row with the seconds to the reset (about 3600)", n, backoff)
	}
	if held := caseByID(t, g.s, c.ID); held.OwnerRung != 3 || held.NextWakeAt == nil || !held.NextWakeAt.Equal(wake) {
		t.Fatalf("the frozen case = rung %d, wake %v; want rung 3 woken at %s, the reset plus %s", held.OwnerRung, held.NextWakeAt, wake, freezeWakeMargin)
	}
	if cases, err := g.s.UneditedCases(ctx, 5); err != nil || len(cases) != 0 {
		t.Fatalf("UneditedCases inside the freeze = %v, %v; want none: the pass waits at the case wake", cases, err)
	}
	if due, err := g.s.DueCases(ctx, monitorAt, 10); err != nil || len(due) != 0 {
		t.Fatalf("DueCases before the reset = %v, %v; want none", due, err)
	}

	g.m.Now = func() time.Time { return wake }
	g.wakeCases(t)
	if woken := caseByID(t, g.s, c.ID); woken.NextWakeAt != nil || woken.Status != CaseAtHuman {
		t.Fatalf("the wake pass left the frozen case = %+v; want it woken at the human with no wake", woken)
	}
	if steps := caseStepsOf(t, g.s, c.ID); len(steps) == 0 || steps[len(steps)-1].Rung != 0 ||
		steps[len(steps)-1].Found != "the same stop again: the stop" {
		t.Fatalf("the woken case's steps = %+v; want rung 0's repeat step", steps)
	}
	if cases, err := g.s.UneditedCases(ctx, 5); err != nil || len(cases) != 1 || cases[0].ID != c.ID {
		t.Fatalf("UneditedCases after the wake = %v, %v; want the case again", cases, err)
	}

	if err := w.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := rows(); n != 1 {
		t.Fatalf("edit_failed rows = %d after the second pass; want one per freeze, not one per retry", n)
	}
	if held := caseByID(t, g.s, c.ID); held.NextWakeAt == nil || !held.NextWakeAt.Equal(wake) {
		t.Fatalf("the re-frozen case = wake %v; want %s again", held.NextWakeAt, wake)
	}

	out := assemble(&runnerBase{}).runCheckin(ctx, "t-1", "checkin", &CheckInAsk{Moment: CheckInGate, ParentSession: "s-1"},
		nil, frozenChat{until: reset}, scriptedTools{}, 6, 1.5, 1, 2000, time.Minute)
	want := CheckinFrozenReason + reset.UTC().Format("15:04") + " UTC"
	if out.Decision != CheckHandover || out.Record == nil || out.Record.Reason != want {
		t.Fatalf("the frozen check-in = %+v; want the handover recording %q", out.Record, want)
	}
	raw, err := json.Marshal(map[string]any{"step": "checkin", "reason": want, "decision": CheckHandover, "moment": string(CheckInGate)})
	if err != nil {
		t.Fatal(err)
	}
	var l timelineLine
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	if step := checkinStep(redact.New(), DigestStep{}, l); step.refused || step.state == "" {
		t.Fatalf("the frozen check-in's step = %+v; want no refused mark and a decision, so no flag", step)
	}
}

// A human card holds no capability class: its edit runs on the first class
// by name that names a brief alias and carries every class in the card
// header.
func TestCardEditorEditsAHumanCardAsThePolicysClassesBrief(t *testing.T) {
	var model, card string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model string `json:"model"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		model, card = in.Model, r.Header.Get(gateway.HeaderFactoryCard)
		_, _ = w.Write([]byte(answerReply(editAnswer)))
	}))
	defer gw.Close()
	store := editCaseStore(Case{ID: 5, TaskID: "t1", Repository: "o/r", Kind: CaseSessionCap, Status: CaseAtHuman, Problem: "p"})
	store.tasks["t1"] = Task{ID: "t1", Repository: "o/r", Kind: "human"}
	w := cardEditor(store, gw)
	w.Current = func() policy.Version {
		v := editVersion()
		v.Document.Classes = map[string]policy.Class{"alpha": {}, "beta": {SupervisorModel: "bb"}, policy.ClassCoder: {SupervisorModel: "supervisor"}}
		return v
	}
	editPass(t, w)
	if model != "bb" || card != "alpha,beta,coder" {
		t.Fatalf("the call's model %q card %q, want bb and alpha,beta,coder", model, card)
	}
	if _, ok := store.edits[5]; !ok || len(store.marks) != 0 {
		t.Fatalf("edits %v marks %v, want it written", store.edits, store.marks)
	}
}

// The editor is told of a refusal only when its message carries one.
func TestCardEditPromptTellsOfLastRefusalOnlyWhenSet(t *testing.T) {
	for refused, want := range map[bool]bool{false: false, true: true} {
		if got := strings.Contains(testPrompt(t, "card-editor", cardEditFacts{Refused: refused}).Text(), "last_refusal"); got != want {
			t.Errorf("refused %v: the prompt tells of it = %v, want %v", refused, got, want)
		}
	}
}

// The edit of the ask the face shows stands in the face's place: the
// headline as the ask, no why, the summary, the detail and each choice's
// effect. An edit of an older ask leaves the face as code composed it.
func TestCaseFaceWithEdit(t *testing.T) {
	edit := &CardEdit{Headline: "The check-in stopped the card.", Summary: "The card was to fix the exporter.", Detail: "- the importer drops the accent",
		Effects: map[string]string{ActExtend: "The card gets one more session.", ActClose: "The card ends."}, AskAt: editAskAt}
	c := editCase()
	c.Edit = edit
	face := CaseFace(c, editTask(), editAsk())
	if !face.Edited || face.Ask != "The check-in stopped the card." || face.Why != "" ||
		face.Summary != "The card was to fix the exporter." || face.Detail != "- the importer drops the accent" {
		t.Errorf("the edited face = %+v", face)
	}
	want := []AskOffer{{ActExtend, "Give more room", "The card gets one more session."}, {ActClose, "Stop the card", "The card ends."}}
	if !slices.Equal(face.Offers, want) {
		t.Errorf("the edited offers = %+v, want %+v", face.Offers, want)
	}

	stale := *edit
	stale.AskAt = editAskAt.Add(-time.Hour)
	c.Edit = &stale
	face = CaseFace(c, editTask(), editAsk())
	if face.Edited || face.Ask != "Should the card go on?" || face.Why != "The check-in stopped it." || face.Summary != "" || face.Detail != "" {
		t.Errorf("the face under a stale edit = %+v", face)
	}
	want = []AskOffer{{ActExtend, "Give more room", "Starts one more session."}, {ActClose, "Stop the card", "Ends the card."}}
	if !slices.Equal(face.Offers, want) {
		t.Errorf("the offers under a stale edit = %+v, want %+v", face.Offers, want)
	}
}

// The code's info line says the factory agent did not answer within 35m,
// and the editor's summary says the follow-up timed out after 35 minutes.
// An edited card shows that fact once, in the editor's levels: the info
// code composed leaves it, the open findings and the quoted analysis of the
// chat agent stay.
func TestAnEditedCardStatesEachFactOnce(t *testing.T) {
	ask := editAsk()
	ask.Detail["info"] = "The factory agent did not answer within 35m."
	ask.Detail["findings"] = []any{"network egress at internal/bump/web.go", "policy and workflow files at factory/update.yaml"}
	c := editCase()
	if face := CaseFace(c, editTask(), ask); face.Info != "The factory agent did not answer within 35m." {
		t.Fatalf("the composed info = %q, want the code's line", face.Info)
	}
	c.Edit = &CardEdit{Headline: "The latest changes lack a code review, so the security update cannot merge.",
		Summary: "The code review timed out after 6 minutes. An automated follow-up also timed out after 35 minutes.",
		Effects: map[string]string{ActExtend: "The card gets one more session.", ActClose: "The card ends."}, AskAt: editAskAt}
	face := CaseFace(c, editTask(), ask)
	if face.Info != "" || !slices.Equal(face.Findings, []string{"network egress at internal/bump/web.go", "policy and workflow files at factory/update.yaml"}) {
		t.Errorf("the edited card shows info %q and findings %q; want no info and the two findings", face.Info, face.Findings)
	}
	ask.Analysis = "The review stopped on the network check."
	if face := CaseFace(c, editTask(), ask); face.Info != "> The review stopped on the network check." {
		t.Errorf("the edited card with an analysis shows info %q, want the analysis quoted alone", face.Info)
	}
}

// The card lists one open finding word for word, and the editor retold it
// in its detail. The editor reads the open findings as the card shows them,
// in a field of their own.
func TestCardEditorReadsTheOpenFindings(t *testing.T) {
	finding := "`scripts/affected-packages.sh:38` treats a broken pipe as proof that every changed path is on the documentation allowlist."
	var input map[string]any
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.Unmarshal([]byte(body.Messages[len(body.Messages)-1].Content), &input)
		_, _ = w.Write([]byte(answerReply(editAnswer)))
	}))
	defer gw.Close()
	store := editCaseStore(editCase())
	store.asks[5].Detail["findings"] = []any{finding}
	editPass(t, cardEditor(store, gw))
	if got, _ := input["open_findings"].([]any); len(got) != 1 || got[0] != finding {
		t.Errorf("the editor reads the open findings %v, want [%q]", input["open_findings"], finding)
	}
}
