package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The agent's escalate ends the session like an escalation,
// without a check-in conversation: the worker is stopped, the outcome
// carries the question for the workflow's Escalate.
func TestRunSessionAgentEscalation(t *testing.T) {
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	runner, hub, store := newTestRunner(t, supervisedTask("t2"), kube, objects)
	chat := &scriptedChat{}
	runner.Checkin = chat
	runner.stopWait = 200 * time.Millisecond

	delivered := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := runner.EscalateSession(t.Context(), "t2", licenseAsk)
			if !errors.Is(err, ErrNoLiveSession) || time.Now().After(deadline) {
				delivered <- err
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, hangLogs)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("EscalateSession = %v", err)
	}
	if res.Outcome != OutcomeEscalate || !strings.HasPrefix(res.Reason, "The agent asks: Which license applies?\n\nDetector: agent_escalation") ||
		!slices.Equal(res.Choices, []string{"MIT", "Apache-2.0", "GPL-3.0"}) ||
		res.Asked == nil || !reflect.DeepEqual(*res.Asked, AskFacts{Question: "Which license applies?", Why: "the issue names none", Recommendation: "MIT, as the other repositories"}) {
		t.Fatalf("result = %+v", res)
	}
	if chat.calls != 0 {
		t.Fatalf("check-in conversations = %d, want none", chat.calls)
	}
	// the agent's question opens no alert and no trip
	if alerts := store.alertRows(); len(alerts) != 0 {
		t.Fatalf("alerts = %+v, want none from the session", alerts)
	}
	if len(kube.deletedPods) == 0 {
		t.Fatal("the worker was not stopped")
	}
	// the question reaches the issue through the workflow's Escalate, once
	if len(hub.comments) != 0 {
		t.Fatalf("comments = %q", hub.comments)
	}
	record := string(objGet(objects, "sessions/t2/"+res.SessionID+".jsonl"))
	var ev harness.Event
	json.Unmarshal([]byte(strings.TrimSpace(record)), &ev)
	if ev.Kind != harness.EventSupervisor || ev.Detail["detector"] != "agent_escalation" || ev.Detail["decision"] != "escalate" || ev.Detail["called"] != false {
		t.Fatalf("record = %s", record)
	}
	// the session is gone (it was on the first escalation): a late one finds none
	if err := runner.EscalateSession(t.Context(), "t2", licenseAsk); !errors.Is(err, ErrNoLiveSession) {
		t.Fatalf("late escalation = %v", err)
	}
}

// An escalate that arrives while a check-in conversation is in
// flight wins: the agent was told "escalated", so the check-in's message
// never takes effect, and the conversation is cut.
func TestRunSessionAgentEscalationBeatsCheckin(t *testing.T) {
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	task := supervisedTask("t2")
	task.Repository = judgmentRepository
	runner, hub, _ := newTestRunner(t, task, kube, objects)
	runner.stopWait = 5 * time.Second
	inFlight := make(chan struct{})
	var once sync.Once
	chat := &scriptedChat{answers: []CheckinResponse{{Text: `{"decision":"continue","guidance":"try another way"}`}}, delay: 20 * time.Second}
	chat.onCall = func() { once.Do(func() { close(inFlight) }) }
	runner.Checkin = chat

	delivered := make(chan error, 1)
	go func() {
		<-inFlight
		delivered <- runner.EscalateSession(t.Context(), "t2", licenseAsk)
	}()
	logs := loopFailure(1) + loopFailure(2) + loopFailure(3) + cutLogs +
		pushedLine("c-wip") + "\n" + resultLine(false, "stopped; work in progress pushed at c-wip") + "\n"
	began := time.Now()
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, logs)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("EscalateSession = %v", err)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("took %s: the escalation did not cut the conversation", took)
	}
	if chat.calls != 1 {
		t.Fatalf("check-in conversations = %d, want the cut one", chat.calls)
	}
	if res.Outcome != OutcomeEscalate || !strings.HasPrefix(res.Reason, "The agent asks: Which license applies?") || res.Commit != "c-wip" {
		t.Fatalf("result = %+v, want the agent's escalation with the work in progress", res)
	}
	if strings.Contains(strings.Join(res.Findings, "\n"), "try another way") {
		t.Fatalf("findings = %v carry the superseded message", res.Findings)
	}
	if len(hub.comments) != 0 {
		t.Fatalf("comments = %q, want the question left to the workflow's Escalate", hub.comments)
	}
	record := string(objGet(objects, "sessions/t2/"+res.SessionID+".jsonl"))
	if !strings.Contains(record, `"detector":"agent_escalation"`) || strings.Contains(record, `"guidance":"try another way"`) {
		t.Fatalf("record = %s", record)
	}
	// the stopped session takes no second escalation
	if err := runner.EscalateSession(t.Context(), "t2", licenseAsk); !errors.Is(err, ErrNoLiveSession) {
		t.Fatalf("escalation after the stop = %v", err)
	}
}

type fakeSessions struct {
	err   error
	calls []string
	asks  []AgentAsk
}

func (f *fakeSessions) AdmitAsk(context.Context, Task, AgentAsk) ([]string, error) { return nil, nil }

func (f *fakeSessions) EscalateSession(_ context.Context, taskID string, a AgentAsk) error {
	f.calls = append(f.calls, strings.Join([]string{taskID, a.Kind, a.Question, a.Reason, a.Recommendation, a.Tried, a.Needs}, "|"))
	f.asks = append(f.asks, a)
	return f.err
}

// licenseAsk is an agent's escalate with its choices.
var licenseAsk = AgentAsk{Kind: AskEscalation, Question: "Which license applies?", Reason: "the issue names none", Recommendation: "MIT, as the other repositories",
	Choices: []string{"MIT", "Apache-2.0", "GPL-3.0"}}

func TestEscalationHandler(t *testing.T) {
	store := newFakeStore()
	store.CreateTask(t.Context(), Task{ID: "t-run", Status: "running", Track: "direct"})
	store.CreateTask(t.Context(), Task{ID: "t-wait", Status: "waiting-human", Track: "direct"})
	post := func(sessions *fakeSessions, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		EscalationHandler(store, sessions).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(body)))
		return rec
	}
	body := func(task string) string {
		return fmt.Sprintf(`{"task_id":%q,"kind":"escalation","question":"Which license?","reason":"none named","recommendation":" MIT "}`, task)
	}

	s := &fakeSessions{}
	if rec := post(s, body("t-run")); rec.Code != http.StatusAccepted {
		t.Fatalf("running task = %d %s", rec.Code, rec.Body)
	}
	info := `{"task_id":"t-run","kind":"info_request","question":"Which browser?","tried":"the steps","needs":"the version"}`
	if rec := post(s, info); rec.Code != http.StatusAccepted {
		t.Fatalf("info request = %d %s", rec.Code, rec.Body)
	}
	if len(s.calls) != 2 || s.calls[0] != "t-run|escalation|Which license?|none named|MIT||" || s.calls[1] != "t-run|info_request|Which browser?|||the steps|the version" {
		t.Fatalf("delivered = %v", s.calls)
	}
	if e := store.intakeEvents; len(e) != 2 || e[0].Kind != IntakeAgentEscalation || e[0].Author != "agent" || e[0].Trusted ||
		e[0].Body != "Which license?\n\nWhy: none named\n\nRecommendation: MIT" ||
		e[1].Kind != IntakeAgentInfoRequest || e[1].Body != "Which browser?\n\nTried: the steps\n\nNeeds: the version" {
		t.Fatalf("intake events = %+v", e)
	}
	for name, tc := range map[string]struct {
		sessions *fakeSessions
		body     string
		want     int
	}{
		"unknown task":        {&fakeSessions{}, body("t-none"), http.StatusNotFound},
		"not running":         {&fakeSessions{}, body("t-wait"), http.StatusConflict},
		"no live session":     {&fakeSessions{err: ErrNoLiveSession}, body("t-run"), http.StatusConflict},
		"no question":         {&fakeSessions{}, `{"task_id":"t-run","kind":"escalation","question":" ","reason":"r","recommendation":"x"}`, http.StatusBadRequest},
		"too long":            {&fakeSessions{}, fmt.Sprintf(`{"task_id":"t-run","kind":"escalation","question":%q,"reason":"r","recommendation":"x"}`, strings.Repeat("q", 4001)), http.StatusBadRequest},
		"no recommendation":   {&fakeSessions{}, `{"task_id":"t-run","kind":"escalation","question":"q","reason":"r"}`, http.StatusBadRequest},
		"long recommendation": {&fakeSessions{}, fmt.Sprintf(`{"task_id":"t-run","kind":"escalation","question":"q","reason":"r","recommendation":%q}`, strings.Repeat("x", 2001)), http.StatusBadRequest},
		"info without needs":  {&fakeSessions{}, `{"task_id":"t-run","kind":"info_request","question":"q","tried":"t"}`, http.StatusBadRequest},
		"unknown kind":        {&fakeSessions{}, `{"task_id":"t-run","kind":"chat","question":"q","reason":"r","recommendation":"x"}`, http.StatusBadRequest},
		"replan":              {&fakeSessions{}, `{"task_id":"t-run","kind":"replan","question":"q","reason":"r","recommendation":"x"}`, http.StatusBadRequest},
		"no kind":             {&fakeSessions{}, `{"task_id":"t-run","question":"q","reason":"r","recommendation":"x"}`, http.StatusBadRequest},
		"not json":            {&fakeSessions{}, `nope`, http.StatusBadRequest},
	} {
		if rec := post(tc.sessions, tc.body); rec.Code != tc.want {
			t.Errorf("%s = %d %s, want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
	// only the accepted asks are recorded
	if n := len(store.intakeEvents); n != 2 {
		t.Fatalf("intake events = %d, want 1: %+v", n, store.intakeEvents)
	}
}

// An escalation's choices are 2 to 5, none empty or over 60 characters,
// each trimmed: they reach the session and the agent's intake event. Any
// other list is dropped and logged, and the question still delivered.
func TestEscalationHandlerChoices(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	store := newFakeStore()
	store.CreateTask(t.Context(), Task{ID: "t-run", Status: "running", Track: "direct"})
	wide := strings.Repeat("ä", 60) // 60 characters in 120 bytes
	for _, tc := range []struct {
		name, choices, logged string
		want                  []string
	}{
		{"three", `[" MIT ","Apache-2.0","GPL-3.0"]`, "", []string{"MIT", "Apache-2.0", "GPL-3.0"}},
		{"60 characters", `["` + wide + `","no"]`, "", []string{wide, "no"}},
		{"none", `[]`, "", nil},
		{"six", `["a","b","c","d","e","f"]`, "task t-run: the agent's 6 choices are dropped", nil},
		{"61 characters", `["` + strings.Repeat("a", 61) + `","no"]`, "task t-run: the agent's 2 choices are dropped", nil},
		{"an empty one", `["yes"," "]`, "task t-run: the agent's 2 choices are dropped", nil},
		{"one", `["yes"]`, "task t-run: the agent's 1 choices are dropped", nil},
	} {
		logs.Reset()
		store.intakeEvents = nil
		s := &fakeSessions{}
		rec := httptest.NewRecorder()
		EscalationHandler(store, s).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(
			`{"task_id":"t-run","kind":"escalation","question":"Which license?","reason":"none named","recommendation":"MIT","choices":`+tc.choices+`}`)))
		if rec.Code != http.StatusAccepted || len(s.asks) != 1 || !slices.Equal(s.asks[0].Choices, tc.want) {
			t.Errorf("%s: %d, delivered %+v; want 202 with choices %q", tc.name, rec.Code, s.asks, tc.want)
		}
		if e := store.intakeEvents; len(e) != 1 || e[0].Kind != IntakeAgentEscalation {
			t.Errorf("%s: intake events %+v, want the one agent escalation", tc.name, e)
		}
		if got := logs.String(); tc.logged == "" && strings.Contains(got, "dropped") || !strings.Contains(got, tc.logged) {
			t.Errorf("%s: log %q, want %q", tc.name, got, tc.logged)
		}
	}
	// the issue's author answers an information request on Forgejo: it keeps no choices
	store.intakeEvents = nil
	s := &fakeSessions{}
	rec := httptest.NewRecorder()
	EscalationHandler(store, s).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(
		`{"task_id":"t-run","kind":"info_request","question":"Which browser?","tried":"the steps","needs":"the version","choices":["Firefox","Chrome"]}`)))
	if rec.Code != http.StatusAccepted || len(s.asks) != 1 || s.asks[0].Choices != nil || len(store.intakeEvents) != 1 {
		t.Fatalf("info request = %d, delivered %+v, stored %+v; want no choices and one row", rec.Code, s.asks, store.intakeEvents)
	}
}

// The agent's pick is the number of one of its choices: it rides the
// reason as its own line, beside the question, and a number past the
// choices is refused. A pick among dropped choices is dropped with them.
func TestEscalationHandlerTakesTheAgentsPick(t *testing.T) {
	store := newFakeStore()
	store.CreateTask(t.Context(), Task{ID: "t-run", Status: "running", Track: "direct"})
	post := func(choices string, pick int) (*httptest.ResponseRecorder, *fakeSessions) {
		s := &fakeSessions{}
		rec := httptest.NewRecorder()
		EscalationHandler(store, s).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(fmt.Sprintf(
			`{"task_id":"t-run","kind":"escalation","question":"Which license?","reason":"none named","recommendation":"MIT","choices":%s,"choice":%d}`, choices, pick))))
		return rec, s
	}
	rec, s := post(`["MIT","Apache-2.0"]`, 2)
	if rec.Code != http.StatusAccepted || len(s.asks) != 1 || s.asks[0].reason() != AgentAsks+"Which license?" ||
		!reflect.DeepEqual(*s.asks[0].facts(), AskFacts{Question: "Which license?", Why: "none named", Recommendation: "MIT", Choice: 2}) {
		t.Fatalf("pick 2 = %d, delivered %+v", rec.Code, s.asks)
	}
	if rec, s := post(`["MIT","Apache-2.0"]`, 3); rec.Code != http.StatusBadRequest || len(s.asks) != 0 || !strings.Contains(rec.Body.String(), "choice 3 names none of the 2 choices") {
		t.Fatalf("pick 3 = %d %q, delivered %+v", rec.Code, rec.Body, s.asks)
	}
	if rec, s := post(`["yes"]`, 1); rec.Code != http.StatusAccepted || len(s.asks) != 1 || s.asks[0].Choice != 0 || s.asks[0].facts().Choice != 0 {
		t.Fatalf("a pick among dropped choices = %d, delivered %+v", rec.Code, s.asks)
	}
}

// An escalation counts as delivered only once the session took it: one the
// session never reads before it ends is refused, never accepted and lost.
func TestEscalateSessionNeedsTheSessionToTakeIt(t *testing.T) {
	runner := assemble(&runnerBase{})
	esc, unregister := runner.liveSession("t1", sessionWorker{})
	go func() {
		time.Sleep(50 * time.Millisecond)
		unregister()
	}()
	if err := runner.EscalateSession(t.Context(), "t1", licenseAsk); !errors.Is(err, ErrNoLiveSession) {
		t.Fatalf("escalation to a session that ended without reading = %v, want ErrNoLiveSession", err)
	}
	select {
	case e := <-esc:
		t.Fatalf("escalation %+v left behind", e)
	default:
	}

	esc, unregister = runner.liveSession("t1", sessionWorker{})
	defer unregister()
	took := make(chan AgentAsk, 1)
	go func() { took <- <-esc }()
	if err := runner.EscalateSession(t.Context(), "t1", licenseAsk); err != nil {
		t.Fatalf("escalation to a reading session = %v", err)
	}
	if e := <-took; !reflect.DeepEqual(e, licenseAsk) {
		t.Fatalf("took %+v", e)
	}
}

// The agent's request_tool reaches the session as a missing_tool ask, the tool and
// the need trimmed and no choices. A tool of 1 to 80 characters and a need of 1 to
// 600 pass, as at the gateway.
func TestEscalationHandlerToolRequest(t *testing.T) {
	store := newFakeStore()
	store.CreateTask(t.Context(), Task{ID: "t-run", Status: "running", Track: "direct"})
	post := func(s *fakeSessions, body string) int {
		rec := httptest.NewRecorder()
		EscalationHandler(store, s).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(body)))
		return rec.Code
	}
	s := &fakeSessions{}
	if code := post(s, `{"task_id":"t-run","kind":"missing_tool","tool":" ffmpeg ","need":" cut the demo video ","choices":["a","b"]}`); code != http.StatusAccepted {
		t.Fatalf("tool request = %d", code)
	}
	if want := (AgentAsk{Kind: AskTool, Tool: "ffmpeg", Need: "cut the demo video"}); len(s.asks) != 1 || !reflect.DeepEqual(s.asks[0], want) {
		t.Fatalf("delivered %+v, want %+v", s.asks, want)
	}
	if e := store.intakeEvents; len(e) != 1 || e[0].Kind != IntakeAgentToolRequest || e[0].Author != "agent" || e[0].Body != "ffmpeg\n\nNeed: cut the demo video" {
		t.Fatalf("intake events = %+v", e)
	}
	if code := post(s, fmt.Sprintf(`{"task_id":"t-run","kind":"missing_tool","tool":%q,"need":%q}`, strings.Repeat("ä", 80), strings.Repeat("ö", 600))); code != http.StatusAccepted {
		t.Fatalf("80 and 600 characters = %d, want accepted", code)
	}
	for name, body := range map[string]string{
		"no tool":             `{"task_id":"t-run","kind":"missing_tool","need":"n"}`,
		"no need":             `{"task_id":"t-run","kind":"missing_tool","tool":"ffmpeg","need":" "}`,
		"long tool":           fmt.Sprintf(`{"task_id":"t-run","kind":"missing_tool","tool":%q,"need":"n"}`, strings.Repeat("a", 81)),
		"long need":           fmt.Sprintf(`{"task_id":"t-run","kind":"missing_tool","tool":"ffmpeg","need":%q}`, strings.Repeat("n", 601)),
		"tool on two lines":   `{"task_id":"t-run","kind":"missing_tool","tool":"ff\nmpeg","need":"n"}`,
		"need with a control": `{"task_id":"t-run","kind":"missing_tool","tool":"ffmpeg","need":"cut\u0007"}`,
	} {
		if code := post(&fakeSessions{}, body); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, code)
		}
	}
}

// The agent's request_cut reaches the session as a cut ask, the reason and each
// part trimmed and no choices. A reason of 1 to 4000 bytes and 2 to 5 parts of 1 to
// 400 bytes on one line pass, as at the gateway.
func TestEscalationHandlerCut(t *testing.T) {
	store := newFakeStore()
	store.CreateTask(t.Context(), Task{ID: "t-run", Status: "running", Track: "direct"})
	post := func(s *fakeSessions, body string) int {
		rec := httptest.NewRecorder()
		EscalationHandler(store, s).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(body)))
		return rec.Code
	}
	s := &fakeSessions{}
	if code := post(s, `{"task_id":"t-run","kind":"cut","reason":" a store and a UI ","parts":[" the store ","the UI"],"choices":["a","b"]}`); code != http.StatusAccepted {
		t.Fatalf("cut = %d", code)
	}
	if want := (AgentAsk{Kind: AskCut, Reason: "a store and a UI", Parts: []string{"the store", "the UI"}}); len(s.asks) != 1 || !reflect.DeepEqual(s.asks[0], want) {
		t.Fatalf("delivered %+v, want %+v", s.asks, want)
	}
	if e := store.intakeEvents; len(e) != 1 || e[0].Kind != IntakeAgentCut || e[0].Author != "agent" || e[0].Trusted ||
		e[0].Body != "a store and a UI\n\nParts:\n- the store\n- the UI" {
		t.Fatalf("intake events = %+v", e)
	}
	five := fmt.Sprintf(`[%q,%q,%q,%q,%q]`, strings.Repeat("a", 400), strings.Repeat("b", 400), strings.Repeat("c", 400), strings.Repeat("d", 400), strings.Repeat("e", 400))
	if code := post(s, fmt.Sprintf(`{"task_id":"t-run","kind":"cut","reason":%q,"parts":%s}`, strings.Repeat("r", 4000), five)); code != http.StatusAccepted {
		t.Fatalf("a reason of 4000 bytes and five parts of 400 = %d, want accepted", code)
	}
	for name, body := range map[string]string{
		"one part":            `{"task_id":"t-run","kind":"cut","reason":"r","parts":["a"]}`,
		"six parts":           `{"task_id":"t-run","kind":"cut","reason":"r","parts":["a","b","c","d","e","f"]}`,
		"no reason":           `{"task_id":"t-run","kind":"cut","reason":" ","parts":["a","b"]}`,
		"an empty part":       `{"task_id":"t-run","kind":"cut","reason":"r","parts":["a"," "]}`,
		"a part on two lines": `{"task_id":"t-run","kind":"cut","reason":"r","parts":["the\nstore","b"]}`,
		"a long reason":       fmt.Sprintf(`{"task_id":"t-run","kind":"cut","reason":%q,"parts":["a","b"]}`, strings.Repeat("r", 4001)),
		"a long part":         fmt.Sprintf(`{"task_id":"t-run","kind":"cut","reason":"r","parts":[%q,"b"]}`, strings.Repeat("a", 401)),
		"a part with a tab":   `{"task_id":"t-run","kind":"cut","reason":"r","parts":["the\tstore","b"]}`,
	} {
		if code := post(&fakeSessions{}, body); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, code)
		}
	}
}

// The agent's request_close reaches the session as a close ask, the reason
// and the evidence trimmed and no choices, and is recorded. A session whose
// card cannot close refuses it with a line the agent reads, and nothing is
// recorded.
func TestEscalationHandlerClose(t *testing.T) {
	store := newFakeStore()
	store.CreateTask(t.Context(), Task{ID: "t-run", Status: "running", Track: "direct"})
	post := func(s SessionEscalator, body string) (int, string) {
		rec := httptest.NewRecorder()
		EscalationHandler(store, s).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(body)))
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}
	s := &fakeSessions{}
	if code, _ := post(s, `{"task_id":"t-run","kind":"close","reason":" the fault is gone ","evidence":" curl answers 200 ","choices":["a","b"]}`); code != http.StatusAccepted {
		t.Fatalf("close = %d", code)
	}
	if want := (AgentAsk{Kind: AskClose, Reason: "the fault is gone", Evidence: "curl answers 200"}); len(s.asks) != 1 || !reflect.DeepEqual(s.asks[0], want) {
		t.Fatalf("delivered %+v, want %+v", s.asks, want)
	}
	if e := store.intakeEvents; len(e) != 1 || e[0].Kind != IntakeAgentClose || e[0].Author != "agent" || e[0].Body != "the fault is gone\n\nEvidence: curl answers 200" {
		t.Fatalf("intake events = %+v", e)
	}
	for name, body := range map[string]string{
		"no reason":       `{"task_id":"t-run","kind":"close","reason":" ","evidence":"e"}`,
		"no evidence":     `{"task_id":"t-run","kind":"close","reason":"r"}`,
		"a long evidence": fmt.Sprintf(`{"task_id":"t-run","kind":"close","reason":"r","evidence":%q}`, strings.Repeat("e", 4001)),
	} {
		if code, _ := post(&fakeSessions{}, body); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, code)
		}
	}

	runner := assemble(&runnerBase{})
	_, unregister := runner.liveSession("t-run", sessionWorker{closable: false})
	defer unregister()
	code, body := post(runner, `{"task_id":"t-run","kind":"close","reason":"r","evidence":"e"}`)
	if code != http.StatusUnprocessableEntity || body != "this card cannot close: it is on a plan, or its branch holds work. Finish the card, or escalate" || len(store.intakeEvents) != 1 {
		t.Fatalf("close of a session that cannot close = %d %q, intake events %+v; want the refusal and nothing more recorded", code, body, store.intakeEvents)
	}
}

// The check-in may close a card only where the run handles the close, the
// card is outside a plan, and the session starts from the card's base.
func TestCloseOfferedOnlyOutsideAPlanFromTheBase(t *testing.T) {
	for name, tc := range map[string]struct {
		s    sessionSpec
		want bool
	}{
		"from the base":      {sessionSpec{close: true, startRef: "b0", base: "b0"}, true},
		"a run from before":  {sessionSpec{startRef: "b0", base: "b0"}, false},
		"a plan's card":      {sessionSpec{close: true, cardRole: RoleFeature, startRef: "b0", base: "b0"}, false},
		"a branch with work": {sessionSpec{close: true, startRef: "c1", base: "b0"}, false},
	} {
		if got := closeOffered(tc.s); got != tc.want {
			t.Errorf("%s: closeOffered = %v, want %v", name, got, tc.want)
		}
	}
}

// A session that cannot be cut (a direct card without a plan track, a
// report) refuses the agent's cut with a line it reads: the session runs
// on and nothing is recorded, while its escalate still reaches it.
func TestEscalationHandlerRefusesACutOfASessionThatCannotBeCut(t *testing.T) {
	runner := assemble(&runnerBase{})
	esc, unregister := runner.liveSession("t-run", sessionWorker{cuttable: false})
	defer unregister()
	took := make(chan AgentAsk, 1)
	go func() { took <- <-esc }()
	store := newFakeStore()
	store.CreateTask(t.Context(), Task{ID: "t-run", Status: "running", Track: "direct"})
	rec := httptest.NewRecorder()
	EscalationHandler(store, runner).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(
		`{"task_id":"t-run","kind":"cut","reason":"a store and a UI","parts":["the store","the UI"]}`)))
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusUnprocessableEntity ||
		body != "this card cannot be cut: finish it as it is, or escalate" || len(store.intakeEvents) != 0 {
		t.Fatalf("cut = %d %q, intake events %+v; want the refusal and nothing recorded", rec.Code, body, store.intakeEvents)
	}
	if err := runner.EscalateSession(t.Context(), "t-run", licenseAsk); err != nil {
		t.Fatalf("escalation from a session that cannot be cut = %v", err)
	}
	if e := <-took; !reflect.DeepEqual(e, licenseAsk) {
		t.Fatalf("took %+v", e)
	}
}

// A report session's card restarts on no image: its request_tool is
// refused with a line the agent reads, the session left running and
// nothing recorded, while its escalate still reaches it.
func TestReportSessionRefusesARequestTool(t *testing.T) {
	runner := assemble(&runnerBase{})
	esc, unregister := runner.liveSession("t-run", sessionWorker{report: true})
	defer unregister()
	took := make(chan AgentAsk, 1)
	go func() { took <- <-esc }()
	store := newFakeStore()
	store.CreateTask(t.Context(), Task{ID: "t-run", Status: "running", Track: "direct"})
	rec := httptest.NewRecorder()
	EscalationHandler(store, runner).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(
		`{"task_id":"t-run","kind":"missing_tool","tool":"ffmpeg","need":"cut the demo video"}`)))
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusUnprocessableEntity ||
		body != "this session cannot wait for a new image: finish with what the sandbox has" || len(store.intakeEvents) != 0 {
		t.Fatalf("tool request = %d %q, intake events %+v; want the refusal and nothing recorded", rec.Code, body, store.intakeEvents)
	}
	if err := runner.EscalateSession(t.Context(), "t-run", licenseAsk); err != nil {
		t.Fatalf("escalation from a report session = %v", err)
	}
	if e := <-took; !reflect.DeepEqual(e, licenseAsk) {
		t.Fatalf("took %+v", e)
	}
}

// The agent's request_tool ends the session with the outcome missing_tool,
// the tool, the need and the work in progress, no supervisor call and no
// trip alert.
func TestRunSessionAgentToolRequest(t *testing.T) {
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	runner, hub, store := newTestRunner(t, supervisedTask("t2"), kube, objects)
	f := &fakeLiteLLM{content: `{"action":"continue"}`}
	runner.supervisor = testSupervisorModel(f.srv(t).URL)
	runner.stopWait = 200 * time.Millisecond
	ask := AgentAsk{Kind: AskTool, Tool: "ffmpeg", Need: "cut the demo video"}
	delivered := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := runner.EscalateSession(t.Context(), "t2", ask)
			if !errors.Is(err, ErrNoLiveSession) || time.Now().After(deadline) {
				delivered <- err
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, hangLogs)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("EscalateSession = %v", err)
	}
	if res.Outcome != OutcomeMissingTool || res.Tool != "ffmpeg" || res.Need != "cut the demo video" ||
		res.Reason != "The agent asks: a sandbox with ffmpeg\nWhy: cut the demo video" {
		t.Fatalf("result = %+v", res)
	}
	if len(f.chats) != 0 || len(store.alertRows()) != 0 || len(hub.comments) != 0 {
		t.Fatalf("supervisor calls %d, alerts %+v, comments %q: want none from the session", len(f.chats), store.alertRows(), hub.comments)
	}
	if !strings.Contains(string(objGet(objects, "sessions/t2/"+res.SessionID+".jsonl")), `"detector":"agent_tool_request"`) {
		t.Fatal("the session record lacks the tool request")
	}
}

// The agent's request_info ends the session like an escalation, with the
// outcome needs_info and the request as its reason, no supervisor call,
// no trip alert (the workflow's RequestInfo records info_request).
func TestRunSessionAgentInfoRequest(t *testing.T) {
	kube := newFakeKube()
	objects := &fakeObjectStore{}
	runner, hub, store := newTestRunner(t, supervisedTask("t2"), kube, objects)
	f := &fakeLiteLLM{content: `{"action":"continue"}`}
	runner.supervisor = testSupervisorModel(f.srv(t).URL)
	runner.stopWait = 200 * time.Millisecond
	ask := AgentAsk{Kind: AskInfo, Question: "Which browser?", Tried: "the steps on Go 1.26", Needs: "the browser and its version"}
	delivered := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := runner.EscalateSession(t.Context(), "t2", ask)
			if !errors.Is(err, ErrNoLiveSession) || time.Now().After(deadline) {
				delivered <- err
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, hangLogs)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-delivered; err != nil {
		t.Fatalf("EscalateSession = %v", err)
	}
	want := "The agent asks the issue's author: Which browser?\nTried: the steps on Go 1.26\nNeeds: the browser and its version"
	if res.Outcome != OutcomeNeedsInfo || res.Reason != want {
		t.Fatalf("result = %+v, want needs_info with %q", res, want)
	}
	if len(f.chats) != 0 || len(store.alertRows()) != 0 || len(hub.comments) != 0 {
		t.Fatalf("supervisor calls %d, alerts %+v, comments %q: want none from the session", len(f.chats), store.alertRows(), hub.comments)
	}
	if !strings.Contains(string(objGet(objects, "sessions/t2/"+res.SessionID+".jsonl")), `"detector":"agent_info_request"`) {
		t.Fatal("the session record lacks the info request")
	}
}

// A pushed session leaves the agent's last message on the task row: its
// recommendation.
func TestRunSessionKeepsTheAgentsLastWord(t *testing.T) {
	task := Task{ID: "t1", Status: "running", Objective: "fix the slug", Repository: "sf/ai-software-factory-code", SHA: "abc123", BudgetEUR: 2, Track: "direct"}
	runner, _, _, store := soloRig(t, task)
	last := "Fixed the slug check.\nThe report's URL is gone, and the check refused every dash."
	logs := envLine(harness.Event{Kind: harness.EventFinished, Time: time.Now(), Detail: map[string]any{"success": true, "summary": last}}) + "\n" +
		pushedLine("c0ffee") + "\n" + resultLine(true, "pushed branch factory/t1 at c0ffee")
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil, logs)
	if err != nil || res.Outcome != OutcomePushed {
		t.Fatalf("RunSession = %+v, %v", res, err)
	}
	if got := store.tasks["t1"].AgentSummary; got != last {
		t.Fatalf("agent summary = %q, want %q", got, last)
	}
	// a pushed session without a last message keeps it (review M5)
	task.AgentSummary = last
	runner, _, store = newTestRunner(t, task, newFakeKube(), &fakeObjectStore{})
	logs = pushedLine("c0ffee2") + "\n" + resultLine(true, "pushed branch factory/t1 at c0ffee2")
	if res, err := runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 2, Model: "factory/small"}, nil, logs); err != nil || res.Outcome != OutcomePushed {
		t.Fatalf("RunSession = %+v, %v", res, err)
	}
	if got := store.tasks["t1"].AgentSummary; got != last {
		t.Fatalf("agent summary after a silent session = %q, want %q", got, last)
	}
}

// A session the gateway refused at the month cap waits on a human with the
// refusal as its reason: no later session could spend, whatever it tried.
func TestRunSessionParksAtTheMonthCap(t *testing.T) {
	task := Task{ID: "t1", Status: "running", Objective: "fix the slug", Repository: "sf/ai-software-factory-code", SHA: "abc123", BudgetEUR: 2, Track: "direct"}
	runner, _, _, store := soloRig(t, task)
	refusal := "free headroom 0.000100 EUR (task 1.900000, day 19.000000, month 0.000100) fits 25 output tokens after at most 4000 input tokens, below the minimum call of 1024; the month cap budget.month_eur in policy.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit"
	store.capRefusals = map[string]CapRefusal{"t1": {Refusal: policy.Refusal{Decision: policy.RefusedMonthCap, Reason: refusal}}}
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil,
		resultLine(false, "the model call failed: 402 budget_exceeded"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeEscalate || res.Reason != capRefused(policy.Refusal{Decision: policy.RefusedMonthCap, Reason: refusal}) {
		t.Fatalf("result = %+v, want escalate with the month cap's refusal", res)
	}
	if res.Capped == nil || res.Capped.Decision != policy.RefusedMonthCap || res.Capped.Reason != refusal {
		t.Fatalf("capped = %+v, want the month cap's refusal", res.Capped)
	}
	if got := res.Kind; got != CaseMonthCap {
		t.Fatalf("case kind = %q, want CaseMonthCap", got)
	}
	// a session the month cap did not refuse ends as before
	runner, _, _ = newTestRunner(t, task, newFakeKube(), &fakeObjectStore{})
	res, err = runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil,
		resultLine(false, "the model call failed: 402 budget_exceeded"))
	if err != nil || res.Outcome != OutcomeNoPush {
		t.Fatalf("result without a month cap refusal = %+v, %v, want no_push", res, err)
	}
}

// A session the gateway refused at the day cap ends day_cap with the refusal. Its
// card names the refusal and resumes on its own once the day's headroom funds a
// session or at the next 00:00 UTC.
func TestRunSessionWaitsForTheDayCap(t *testing.T) {
	task := Task{ID: "t1", Status: "running", Objective: "fix main", Repository: "sf/ai-software-factory-code", SHA: "abc123", BudgetEUR: 2, Track: "direct"}
	runner, _, _, store := soloRig(t, task)
	refusal := "free headroom -23.44 EUR (task 2.00, day -23.44, month 54.55) fits 0 output tokens after a request of 61234 bytes (at most 61234 prompt tokens), below the minimum call of 1024"
	capped := CapRefusal{Refusal: policy.Refusal{Decision: policy.RefusedDayCap, Reason: refusal}, At: time.Date(2026, 10, 14, 20, 43, 31, 0, time.UTC), Allowed: true}
	store.capRefusals = map[string]CapRefusal{"t1": capped}
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil,
		resultLine(false, "the model call failed: 402 refused_day_cap"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeDayCap || res.Capped == nil || res.Capped.Refusal != capped.Refusal || !res.Capped.At.Equal(capped.At) || !res.Capped.Allowed {
		t.Fatalf("result = %+v, want day_cap with the refusal", res)
	}
	question := "the day cap is reached: the card resumes on its own once a session fits under the cap" +
		", at the latest when the UTC day turns at 2026-10-15T00:00:00Z. Reset the day's count in the console's status panel, or raise the day cap in policy.yaml, to resume it sooner, or close the card."
	run := &taskRun{}
	reason, until := CapRefusalReason(*res.Capped), run.capUntil(*res.Capped)
	if want := question + "\nthe gateway refused this task's spend (refused_day_cap): " + refusal; reason.Reason != want || !until.Equal(time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("reason %q until %v, want %q until 2026-10-15 00:00 UTC", reason.Reason, until, want)
	}
	if got := EscalationQuestion(reason.Reason); got != question {
		t.Fatalf("question row = %q, want %q", got, question)
	}
	if got := reason.Kind; got != CaseDayCap {
		t.Fatalf("case kind = %q, want CaseDayCap", got)
	}
}

// A session whose first model call the provider refused ends provider_refused with
// the provider's status and the worker's message. A refusal after work ends no_push
// as before.
func TestRunSessionNamesAProviderRefusal(t *testing.T) {
	task := Task{ID: "t1", Status: "running", Objective: "fix the slug", Repository: "sf/ai-software-factory-code", SHA: "abc123", BudgetEUR: 2, Track: "direct"}
	const said = "DashscopeException: budget exhausted (status 429)"
	for name, tc := range map[string]struct {
		audit   string // ProviderRefusal's reason; "" for none
		outcome SessionOutcome
		status  int
	}{
		"refused at the first call": {"upstream 429", OutcomeProviderRefused, 429},
		"refused in words":          {"upstream 429: rate limited", OutcomeProviderRefused, 429},
		"payment required":          {"upstream 402", OutcomeProviderRefused, 402},
		"provider down":             {"upstream 503", OutcomeProviderRefused, 503},
		"provider down in words":    {"upstream 503: Service Unavailable: the model is overloaded", OutcomeProviderRefused, 503},
		"litellm unreachable":       {"dial tcp 10.0.0.9:4000: connect: connection refused", OutcomeProviderRefused, 502},
		"a bad request":             {"upstream 400", OutcomeNoPush, 0},
		"a bad request in words":    {"upstream 400: max_tokens: must be at least 1", OutcomeNoPush, 0},
		"after work or no call":     {"", OutcomeNoPush, 0},
	} {
		t.Run(name, func(t *testing.T) {
			runner, _, _, store := soloRig(t, task)
			if tc.audit != "" {
				store.providerRefusals = map[string]string{"t1": tc.audit}
			}
			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil, resultLine(false, said))
			if err != nil {
				t.Fatal(err)
			}
			if res.Outcome != tc.outcome || res.Status != tc.status || tc.status != 0 && res.Reason != said {
				t.Fatalf("result = %+v, want %s, status %d", res, tc.outcome, tc.status)
			}
		})
	}
	// the month cap is the factory's own refusal: a human raises it
	runner, _, _, store := soloRig(t, task)
	store.providerRefusals = map[string]string{"t1": "upstream 429"}
	store.capRefusals = map[string]CapRefusal{"t1": {Refusal: policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "spent"}}}
	if res, err := runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil, resultLine(false, said)); err != nil || res.Outcome != OutcomeEscalate {
		t.Fatalf("month cap and a provider refusal = %+v, %v, want escalate", res, err)
	}
}

// A session whose first call the gateway refused with a named provider limit ends
// provider_refused carrying the reset, and the card holds to the reset. A reason
// whose reset does not read keeps the card's ordinary backoff.
func TestRunSessionNamesAProviderLimitRefusal(t *testing.T) {
	task := Task{ID: "t1", Status: "running", Objective: "fix the slug", Repository: "sf/ai-software-factory-code", SHA: "abc123", BudgetEUR: 2, Track: "direct"}
	const said = "Rate limit reached (status 429)"
	audit := "provider limit for class big: reset %s: %s"
	for name, tc := range map[string]struct {
		reason  string
		outcome SessionOutcome
		until   time.Time
		words   string
	}{
		"named with an offset": {
			fmt.Sprintf(audit, "2026-10-14T18:04:50Z", "five-hour limit resets at 2026-11-15 01:04:50 (GMT+8)"),
			OutcomeProviderRefused,
			time.Date(2026, 10, 14, 18, 4, 50, 0, time.UTC), "five-hour limit resets at 2026-11-15 01:04:50 (GMT+8)"},
		"an unreadable reset": {fmt.Sprintf(audit, "six o'clock", "soon"), OutcomeProviderRefused, time.Time{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			runner, _, _, store := soloRig(t, task)
			store.providerRefusals = map[string]string{"t1": tc.reason}
			store.providerDecisions = map[string]string{"t1": gateway.RefusedProviderLimit}
			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil, resultLine(false, said))
			if err != nil {
				t.Fatal(err)
			}
			if res.Outcome != tc.outcome || !res.Until.Equal(tc.until) || res.Words != tc.words {
				t.Fatalf("result = %+v, want %s, the reset %v and the words %q", res, tc.outcome, tc.until, tc.words)
			}
			if tc.outcome == OutcomeProviderRefused && (res.Status != 429 || res.Reason != said) {
				t.Fatalf("result = %+v, want provider_refused at 429 with the worker's message", res)
			}
		})
	}
}

// A failed session that pushed its work is unfinished, not without a
// commit, in the next brief; one that pushed nothing keeps the old line.
func TestRunSessionFailedSessionsLine(t *testing.T) {
	for name, tc := range map[string]struct{ said, push, line string }{
		"a 400 after work, pushed": {"APIError: context window exceeded (status 400)", "c-wip",
			"previous session ended unfinished: APIError: context window exceeded (status 400); work in progress pushed to factory/t2 at c-wip"},
		"nothing pushed": {"APIError: context window exceeded (status 400)", "",
			"previous session ended without a pushed commit: APIError: context window exceeded (status 400)"},
	} {
		t.Run(name, func(t *testing.T) {
			runner, _, _, _ := soloRig(t, supervisedTask("t2"))
			worker := &fakeWorkerEndpoint{status: http.StatusNoContent}
			worker.start(t, runner)
			said, logs := tc.said, reads(0, 2)
			if tc.push != "" {
				said += "; work in progress pushed to factory/t2 at " + tc.push
				logs += pushRequestLine(tc.push) + "\n" + tokenLogs + pushedLine(tc.push) + "\n"
			}
			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, logs+resultLine(false, said))
			if err != nil || res.Outcome != OutcomeNoPush || res.Trip != "" {
				t.Fatalf("result = (%+v, %v), want no_push without a trip", res, err)
			}
			if got := res.Findings[len(res.Findings)-1]; got != tc.line {
				t.Fatalf("line = %q, want %q", got, tc.line)
			}
		})
	}
}

// A session whose model call crossed its cost hold ends naming the call's state:
// how the last step finished, the tokens, the cost, the hold and the fitting
// action. The line reaches the next brief and the card.
func TestRunSessionNamesACostHoldCrossing(t *testing.T) {
	p := &opencodeParser{}
	p.line([]byte(`{"type":"step_finish","sessionID":"ses_x","part":{"reason":"length","tokens":{"input":13784,"output":24576,"reasoning":0,"cache":{"read":8896,"write":0}},"cost":0}}`), func(harness.Event) {})
	said := p.summary()
	if want := `the agent's last model step finished on "length" after 24576 output and 0 reasoning tokens, not on "stop"`; said != want {
		t.Fatalf("worker summary = %q, want %q", said, want)
	}
	for name, tc := range map[string]struct {
		call *OverHoldCall
		want string
	}{
		"the output at its limit": {&OverHoldCall{Alias: "big", PromptTokens: 22680, CachedTokens: 8896, OutputTokens: 24576, OutputLimit: 24576, HoldEUR: 0.122078, CostEUR: 0.129745},
			said + ". A model call on big crossed its cost hold: 22680 prompt tokens (8896 cached) and 24576 output tokens cost 0.13 EUR against a hold of 0.12 EUR. " +
				"Its output ran to the limit of 24576 tokens, so a shorter output fits: write the change in smaller pieces"},
		"the prompt over its price": {&OverHoldCall{Alias: "big", PromptTokens: 90000, OutputTokens: 3000, OutputLimit: 24576, HoldEUR: 0.131, CostEUR: 0.1392},
			said + ". A model call on big crossed its cost hold: 90000 prompt tokens (0 cached) and 3000 output tokens cost 0.14 EUR against a hold of 0.13 EUR. " +
				"Its prompt cost more than the hold priced, so a smaller context fits: read fewer and smaller files"},
		"no call crossed its hold": {nil, said},
	} {
		t.Run(name, func(t *testing.T) {
			runner, _, _, store := soloRig(t, supervisedTask("t2"))
			if tc.call != nil {
				store.overHolds = map[string]OverHoldCall{"t2": *tc.call}
			}
			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 13, Model: "m"}, nil, reads(0, 2)+resultLine(false, said))
			if err != nil || res.Outcome != OutcomeNoPush || res.Summary != tc.want {
				t.Fatalf("result = (%+v, %v), want no_push with summary %q", res, err, tc.want)
			}
			line := "previous session ended without a pushed commit: " + tc.want
			if got := res.Findings[len(res.Findings)-1]; got != line {
				t.Fatalf("line = %q, want %q", got, line)
			}
			var run taskRun
			run.remember("session", 13, res.Findings)
			card := run.sessionCapCard(CapReached, res.Summary, nil).Reason
			if !strings.Contains(card, "\nlast: "+tc.want+"\n") || !strings.HasSuffix(card, "\n- session, attempt 13: "+line) {
				t.Fatalf("card = %q, want the state as its last line and its newest finding", card)
			}
		})
	}
}

// A session the gateway refused at the project's month cap waits on a
// human with the refusal, which names the file a human raises the cap in.
func TestProjectCapRefusalEscalates(t *testing.T) {
	task := Task{ID: "t1", Status: "running", Objective: "add the stats page", Repository: "sf/ai-software-factory-code", SHA: "abc123", BudgetEUR: 2, Track: "direct"}
	runner, _, _, store := soloRig(t, task)
	refusal := "free headroom -0.000100 EUR (task 1.900000, day 19.000000, month 49.000000, project -0.000100) fits 0 output tokens after at most 4000 input tokens, below the minimum call of 1024; " +
		"the project cap budget.month_eur in projects/linkshort.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit"
	store.capRefusals = map[string]CapRefusal{"t1": {Refusal: policy.Refusal{Decision: policy.RefusedProjectCap, Reason: refusal}}}
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, nil,
		resultLine(false, "the model call failed: 402 budget_exceeded"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "the project's month cap is reached: the gateway refused this task's spend (refused_project_cap): " + refusal; res.Outcome != OutcomeEscalate || res.Reason != want {
		t.Fatalf("result = %+v, want escalate with %q", res, want)
	}
	if res.Capped == nil || res.Capped.Decision != policy.RefusedProjectCap || res.Capped.Reason != refusal {
		t.Fatalf("capped = %+v, want the project cap's refusal", res.Capped)
	}
	if got := res.Kind; got != CaseProjectCap {
		t.Fatalf("case kind = %q, want CaseProjectCap", got)
	}
}

// closeIssueAsFactory records the close with its comment, posts the comment, closes
// the issue and confirms the record. A failed step leaves the record unconfirmed,
// and a second call finishes the close.
func TestCloseIssueAsFactory(t *testing.T) {
	ctx := context.Background()
	card := Task{ID: "t-a", Repository: "linkshort/linkshort", IssueNumber: 5, Track: "direct"}
	const comment = "Closing this issue."
	rig := func(failCall string) (*fakeStore, *planForgejo, *Forgejo) {
		fj := &planForgejo{issues: map[int64]*planIssue{5: {state: "open"}}, failCall: failCall}
		return newFakeStore(), fj, &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	}
	check := func(name string, store *fakeStore, fj *planForgejo, comments []string, state string, confirmed bool, calls ...string) {
		t.Helper()
		var on5 []string
		for _, c := range fj.comments {
			if c.issue == 5 {
				on5 = append(on5, c.body)
			}
		}
		if !slices.Equal(on5, comments) || fj.issues[5].state != state || !slices.Equal(fj.calls, calls) {
			t.Fatalf("%s: comments %q, #5 %q, calls %q; want %q, %q, %q", name, on5, fj.issues[5].state, fj.calls, comments, state, calls)
		}
		if got := store.confirmedCloses[[2]any{"t-a", int64(5)}]; got != confirmed {
			t.Fatalf("%s: confirmed %v, want %v", name, got, confirmed)
		}
	}
	intent := func(body string) []IntakeEvent {
		return []IntakeEvent{{ID: 1, TaskID: "t-a", Kind: IntakeFactoryClosed, Author: "factoryd", CommentID: 5, Body: body}}
	}
	recorded := func(store *fakeStore) []IntakeEvent {
		out := slices.Clone(store.intakeEvents)
		for i := range out {
			out[i].CreatedAt = time.Time{}
		}
		return out
	}

	// (a) a fresh close
	store, fj, f := rig("")
	if err := closeIssueAsFactory(ctx, store, f, card, comment); err != nil {
		t.Fatal(err)
	}
	check("fresh", store, fj, []string{comment}, "closed", true, "GET issues/5/dependencies", "POST issues/5/comments", "PATCH issues/5")
	if got := recorded(store); !reflect.DeepEqual(got, intent(comment)) {
		t.Fatalf("intake events %+v, want %+v", got, intent(comment))
	}

	// (b) the close fails, then a second call closes without a second comment
	store, fj, f = rig("PATCH issues/5")
	if err := closeIssueAsFactory(ctx, store, f, card, comment); err == nil {
		t.Fatal("a failed close returned no error")
	}
	check("close failed", store, fj, []string{comment}, "open", false, "GET issues/5/dependencies", "POST issues/5/comments", "PATCH issues/5")
	fj.calls = nil
	if err := closeIssueAsFactory(ctx, store, f, card, comment); err != nil {
		t.Fatal(err)
	}
	check("close retried", store, fj, []string{comment}, "closed", true, "GET issues/5/dependencies", "GET issues/5/comments", "PATCH issues/5")
	if got := recorded(store); !reflect.DeepEqual(got, intent(comment)) {
		t.Fatalf("intake events %+v, want one intent %+v", got, intent(comment))
	}

	// (c) no comment
	store, fj, f = rig("")
	if err := closeIssueAsFactory(ctx, store, f, card, ""); err != nil {
		t.Fatal(err)
	}
	check("no comment", store, fj, nil, "closed", true, "GET issues/5/dependencies", "PATCH issues/5")
	if got := recorded(store); !reflect.DeepEqual(got, intent("")) {
		t.Fatalf("intake events %+v, want %+v", got, intent(""))
	}

	// (d) the comment fails (a 500), then a second call whose comment
	// changed posts the recorded one once and closes
	store, fj, f = rig("POST issues/5/comments")
	if err := closeIssueAsFactory(ctx, store, f, card, comment); err == nil {
		t.Fatal("a failed comment returned no error")
	}
	check("comment failed", store, fj, nil, "open", false, "GET issues/5/dependencies", "POST issues/5/comments")
	fj.calls = nil
	if err := closeIssueAsFactory(ctx, store, f, card, "Closing this issue for another reason."); err != nil {
		t.Fatal(err)
	}
	check("comment retried", store, fj, []string{comment}, "closed", true, "GET issues/5/dependencies", "GET issues/5/comments", "POST issues/5/comments", "PATCH issues/5")

	// (e) Forgejo refuses the comment: the issue closes without it
	store, fj, f = rig("POST issues/5/comments")
	fj.failStatus = http.StatusUnprocessableEntity
	if err := closeIssueAsFactory(ctx, store, f, card, comment); err != nil {
		t.Fatalf("a refused comment: %v, want the close", err)
	}
	check("comment refused", store, fj, nil, "closed", true, "GET issues/5/dependencies", "POST issues/5/comments", "PATCH issues/5")

	// (f) a record from before the comment was kept has none to post
	store, fj, f = rig("")
	store.InsertIntakeEvent(ctx, IntakeEvent{TaskID: "t-a", Kind: IntakeFactoryClosed, Author: "factoryd", CommentID: 5})
	if err := closeIssueAsFactory(ctx, store, f, card, comment); err != nil {
		t.Fatal(err)
	}
	check("record without a comment", store, fj, nil, "closed", true, "GET issues/5/dependencies", "PATCH issues/5")

	// the record fails: nothing is posted or closed
	store, fj, f = rig("")
	store.failIntakeEvent = errors.New("db down")
	if err := closeIssueAsFactory(ctx, store, f, card, comment); err == nil {
		t.Fatal("a failed record returned no error")
	}
	check("record failed", store, fj, nil, "open", false, "GET issues/5/dependencies")
}

// A repository with issue dependencies switched off answers their read
// 404: the issue has none, and the close goes on.
func TestCloseIssueAsFactoryWithDependenciesOff(t *testing.T) {
	fj := &planForgejo{issues: map[int64]*planIssue{5: {state: "open"}}, failCall: "GET issues/5/dependencies", failStatus: http.StatusNotFound}
	f := &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	store := newFakeStore()
	if err := closeIssueAsFactory(context.Background(), store, f, Task{ID: "t-a", Repository: "linkshort/linkshort", IssueNumber: 5}, ""); err != nil {
		t.Fatal(err)
	}
	if fj.issues[5].state != "closed" || !store.confirmedCloses[[2]any{"t-a", int64(5)}] {
		t.Fatalf("#5 %s, confirmed %t; want closed and confirmed", fj.issues[5].state, store.confirmedCloses[[2]any{"t-a", int64(5)}])
	}
}

// A dependency on an open issue of another repository is dropped in that
// repository's name: the DELETE names the dependency's owner and
// repository, not the card's.
func TestCloseIssueAsFactoryDropsADependencyOfAnotherRepository(t *testing.T) {
	var deleted []string
	srv := httptest.NewServer(firstPage(func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/linkshort/linkshort/"); {
		case r.Method == "GET" && p == "issues/5/dependencies":
			io.WriteString(w, `[{"number":3,"state":"open","repository":{"owner":"sf","name":"infra","full_name":"sf/infra"}},`+
				`{"number":7,"state":"closed","repository":{"owner":"linkshort","name":"linkshort","full_name":"linkshort/linkshort"}}]`)
		case r.Method == "DELETE" && p == "issues/5/dependencies":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			deleted = append(deleted, fmt.Sprintf("%v/%v#%v", body["owner"], body["repo"], body["index"]))
			io.WriteString(w, `{}`)
		case r.Method == "POST" && p == "issues/5/comments":
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":1}`)
		case r.Method == "PATCH" && p == "issues/5":
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f := &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	if err := closeIssueAsFactory(context.Background(), newFakeStore(), f, Task{ID: "t-a", Repository: "linkshort/linkshort", IssueNumber: 5}, ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(deleted, []string{"sf/infra#3"}) {
		t.Fatalf("deleted %q, want the dependency on sf/infra#3 alone", deleted)
	}
}

// An ending card waits on nothing: closeIssueAsFactory drops the issue's
// dependencies on open issues, which Forgejo's close refuses while one
// stands (412), and keeps those on closed issues as history.
func TestCloseIssueAsFactoryDropsOpenDependencies(t *testing.T) {
	fj := &planForgejo{issues: map[int64]*planIssue{5: {state: "open", deps: []int64{6, 7}}, 6: {state: "open"}, 7: {state: "closed"}}}
	f := &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	store := newFakeStore()
	if err := closeIssueAsFactory(context.Background(), store, f, Task{ID: "t-a", Repository: "linkshort/linkshort", IssueNumber: 5}, ""); err != nil {
		t.Fatal(err)
	}
	var on5 []string
	for _, c := range fj.comments {
		if c.issue == 5 {
			on5 = append(on5, c.body)
		}
	}
	if want := []string{"GET issues/5/dependencies", "DELETE issues/5/dependencies 6", "POST issues/5/comments", "PATCH issues/5"}; !slices.Equal(fj.calls, want) ||
		!slices.Equal(fj.issues[5].deps, []int64{7}) || fj.issues[5].state != "closed" || !store.confirmedCloses[[2]any{"t-a", int64(5)}] ||
		!slices.Equal(on5, []string{"It no longer waits on #6."}) {
		t.Fatalf("calls %q, #5 on %v and %s, comments %q; want %q, #5 on #7 alone and closed, the close confirmed, the comment %q", fj.calls, fj.issues[5].deps, fj.issues[5].state, on5,
			want, "It no longer waits on #6.")
	}
}

// A failed removal refuses the factory close before a record, a comment or
// the close, with Forgejo's reason in the error.
func TestCloseIssueAsFactoryRefusedWhenARemovalFails(t *testing.T) {
	fj := &planForgejo{issues: map[int64]*planIssue{5: {state: "open", deps: []int64{6}}, 6: {state: "open"}}, failCall: "DELETE issues/5/dependencies", failStatus: http.StatusInternalServerError}
	f := &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	store := newFakeStore()
	err := closeIssueAsFactory(t.Context(), store, f, Task{ID: "t-a", Repository: "linkshort/linkshort", IssueNumber: 5}, "x")
	if err == nil || fj.issues[5].state != "open" || len(fj.comments) != 0 || len(store.intakeEvents) != 0 {
		t.Fatalf("err = %v, #5 %s, comments %d, rows %d; want the refusal and nothing written", err, fj.issues[5].state, len(fj.comments), len(store.intakeEvents))
	}
	var dr *DependencyRefusal
	if !errors.As(err, &dr) || dr.Dep.Number != 6 || !strings.Contains(err.Error(), "remove its dependency on linkshort/linkshort#6") || !strings.Contains(err.Error(), "forgejo down") {
		t.Fatalf("err = %v, want the refusal to name #6 and carry Forgejo's reason", err)
	}
}

// An agent's recommendation names none of the factory's machinery where
// the escalate tool files it: a name refuses the ask and is named.
func TestAnEscalationsRecommendationNamesNoMachinery(t *testing.T) {
	a := AgentAsk{Kind: AskEscalation, Question: "Which store keeps the snapshots?", Reason: "Both stores fit.", Recommendation: "Keep them in S3, as factory-chat found."}
	if err := a.validate(); err == nil || !strings.Contains(err.Error(), `recommendation: The text holds "factory-chat", a name of the factory's own machinery. Say what it means for the reader.`) {
		t.Errorf("a recommendation with a decider's name = %v, want the fault named", err)
	}
	a.Recommendation = "Keep them in S3."
	if err := a.validate(); err != nil {
		t.Errorf("a plain recommendation = %v", err)
	}
}

// An information request passes the brief door as an ask: two questions
// are refused with the fault and the fix, one question reaches the session.
func TestRequestInfoRefusesTwoQuestions(t *testing.T) {
	task := Task{ID: "t-a", Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: "sf/ai-software-factory-code", IssueNumber: 5}
	r, _, _, _ := soloRig(t, task)
	r.supervisor = testSupervisorModel(labelByText(t, map[string]bool{"What broke? Where?": true}))
	store := newFakeStore()
	store.CreateTask(t.Context(), task)
	post := func(question string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		body := fmt.Sprintf(`{"task_id":"t-a","kind":"info_request","question":%q,"tried":"the steps","needs":"the version"}`, question)
		EscalationHandler(store, r).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(body)))
		return rec
	}
	rec := post("What broke? Where?")
	if rec.Code != http.StatusBadRequest || rec.Header().Get(gateway.HeaderDecision) != gateway.RefusedBrief ||
		!strings.Contains(rec.Body.String(), "An ask is one question or one instruction.") {
		t.Fatalf("two questions = %d %q (%s), want the door's refusal naming the fault and the fix", rec.Code, rec.Body, rec.Header().Get(gateway.HeaderDecision))
	}
	if rec := post("Which browser?"); rec.Code == http.StatusBadRequest {
		t.Fatalf("one question = %d %s, want it past the door", rec.Code, rec.Body)
	}
}

// An escalation's facts stay typed from the call to the card's face. The case keeps
// the question, the why, the recommendation and the picked choice as fields, and no
// line of prose carries them.
func TestAnEscalationsFactsStayTypedToTheFace(t *testing.T) {
	card := Task{ID: "t1", Kind: "agent", Status: "waiting-human", Repository: "sf/repo", IssueNumber: 4, Track: "direct"}
	ask := AgentAsk{Kind: AskEscalation, Question: "Which license does the new package take?",
		Reason:         "The issue names no license, and the package cannot ship without one.",
		Recommendation: "Apache-2.0, as every other package of the repository uses it.",
		Choices:        []string{"MIT", "Apache-2.0"}, Choice: 2}
	in := TripInput{TaskID: "t1", Reason: ask.reason() + "\n\nDetector: agent_escalation (the agent escalated)\nProgress: none", Choices: ask.Choices, Kind: CaseAgentEscalate,
		Asked: ask.facts()}
	room := CaseFacts{Attempts: 1, SessionCap: 3, AgentTimeS: 600, AgentTimeCapS: 7200, SessionLeastS: 300, BudgetEUR: 2, LeftEUR: 1.5, FloorEUR: 0.3}
	c, err := TripCase(card, room, in, func(s string) string { return s })
	if err != nil || c.Kind != CaseAgentEscalate {
		t.Fatalf("case %s, %v; want %s", c.Kind, err, CaseAgentEscalate)
	}
	c = roundTripCase(t, c)
	got, ok := askedOf(c)
	if want := (AskFacts{Question: ask.Question, Why: ask.Reason, Recommendation: ask.Recommendation, Choice: 2}); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("the case's facts %+v (%v), want %+v", got, ok, want)
	}
	if c.StateKey != caseStateKey(CaseAgentEscalate, ask.Question, "") {
		t.Errorf("state key %q, want the typed question's", c.StateKey)
	}
	face := FaceOf(c, Facts{CaseFacts: FactsOf(c), Card: card, Case: c})
	if face.Ask != ask.Question || face.Why != "The agent stopped because it needs a decision only a human can make." || face.Story.Reason != "The agent's reason: "+ask.Reason {
		t.Errorf("ask %q, why %q, reason %q; want the agent's question as typed, the kind's why line and the reason whole", face.Ask, face.Why, face.Story.Reason)
	}
	if face.Suggested != "say:Apache-2.0" || face.SuggestedBy != "the agent" || face.Grounds != ask.Recommendation {
		t.Errorf("suggested %q by %q on %q; want Apache-2.0 by the agent on its recommendation", face.Suggested, face.SuggestedBy, face.Grounds)
	}
	if q := caseQuestion(c); q != ask.Question {
		t.Errorf("the case's question %q, want %q", q, ask.Question)
	}
}

// A case stored before the typed facts shows its stored stop as it stands:
// its question line whole in the story, the kind's own ask and why, and no
// suggestion, for no code reads a pick or a why out of its prose.
func TestAnEscalationStoredBeforeItsFactsShowsItsStopAsItStands(t *testing.T) {
	card := Task{ID: "t1", Kind: "agent", Status: "waiting-human", Repository: "sf/repo", IssueNumber: 4, Track: "direct"}
	stored := AgentAsks + "Which license?\nChoice: 2 (Apache-2.0)\nWhy: none named\nRecommendation: MIT"
	c := Case{TaskID: "t1", Kind: CaseAgentEscalate, Status: CaseOpen,
		Facts: map[string]any{"source": "agent", "reason": stored, "face": stored, "choices": []any{"MIT", "Apache-2.0"}}}
	face := FaceOf(c, Facts{CaseFacts: FactsOf(c), Card: card, Case: c})
	if face.Ask != "The agent asked a question it cannot answer alone. How should it go on?" ||
		face.Why != "The agent stopped because it needs a decision only a human can make." {
		t.Errorf("ask %q, why %q; want the kind's own", face.Ask, face.Why)
	}
	if want := "The agent asks: Which license? Choice: 2 (Apache-2.0) Why: none named Recommendation: MIT."; face.Story.Happened != want {
		t.Errorf("story %q, want the stored stop whole %q", face.Story.Happened, want)
	}
	if face.Suggested != "" || face.Grounds != "" {
		t.Errorf("suggested %q on %q, want none", face.Suggested, face.Grounds)
	}
}

// The door checks an escalation's question and needs as the fields of an ask. On
// the last try the words pass as written, and only the field that still broke a
// rule is named and marked in the story.
func TestAnEscalationsDoorNamesTheFieldItPassedUnchecked(t *testing.T) {
	task := Task{ID: "t-why", Repository: "sf/ai-software-factory-code", Kind: "agent", Status: "running", Track: policy.TrackDirect, IssueNumber: 5}
	r, _, _, _ := soloRig(t, task)
	r.supervisor = testSupervisorModel(labelByText(t, map[string]bool{"Fund it? Park it?": true}))
	admit := func(id string, ask AgentAsk, refused string) []string {
		t.Helper()
		task.ID = id
		for try := 1; try < BriefTries; try++ {
			var no *BriefRefusal
			unchecked, err := r.AdmitAsk(t.Context(), task, ask)
			if !errors.As(err, &no) || len(unchecked) != 0 || !slices.Contains(no.Lines, refused) {
				t.Fatalf("task %s, try %d = (%v, %v), want the field refused naming %q", id, try, unchecked, err, refused)
			}
		}
		unchecked, err := r.AdmitAsk(t.Context(), task, ask)
		if err != nil {
			t.Fatalf("task %s, the last try = %v, want it passed", id, err)
		}
		return unchecked
	}
	faceOf := func(kind CaseKind, ask AgentAsk) AskFace {
		c := roundTripCase(t, Case{Kind: kind, Facts: map[string]any{FactAsked: *ask.facts()}})
		return FaceOf(c, Facts{Card: task, Case: c})
	}
	two := AgentAsk{Kind: AskEscalation, Question: "Fund it? Park it?", Reason: "The issue names none.", Recommendation: "Apache-2.0."}
	if unchecked := admit("t-two", two, "An ask is one question or one instruction."); !slices.Equal(unchecked, []string{"question"}) {
		t.Fatalf("a question of two asks passed %v, want the question alone", unchecked)
	}
	two.Unchecked = []string{"question"}
	if face := faceOf(CaseAgentEscalate, two); face.Ask != "The agent asked a question it cannot answer alone. How should it go on?" ||
		face.Story.Happened != "The agent asks, unchecked: Fund it? Park it?" ||
		face.Why != "The agent stopped because it needs a decision only a human can make." || face.Story.Reason != "The agent's reason: The issue names none." {
		t.Fatalf("ask %q, happened %q, why %q, reason %q: want the kind's ask, the question whole and marked unchecked in the story, the kind's why line and the reason whole",
			face.Ask, face.Story.Happened, face.Why, face.Story.Reason)
	}
	// An escalation's reason is its story: the door reads it for nothing,
	// so three lines pass on the first try with no field unchecked, and
	// the face shows them whole with their line breaks.
	story := AgentAsk{Kind: AskEscalation, Question: "Should the export keep the saved reports' column order, although the plan names the new one?",
		Reason:         "The task asks for the export columns in the order name, date, amount.\n3 saved customer reports read the old order by position and would show wrong values.\nThe rest of the task is done and its tests pass.",
		Recommendation: "Keep the new order and write a migration for the 3 reports."}
	task.ID = "t-story"
	if unchecked, err := r.AdmitAsk(t.Context(), task, story); err != nil || len(unchecked) != 0 {
		t.Fatalf("a story of three lines = (%v, %v), want it passed on the first try with no field unchecked", unchecked, err)
	}
	if face := faceOf(CaseAgentEscalate, story); face.Ask != story.Question || face.Story.Reason != "The agent's reason: "+story.Reason {
		t.Fatalf("ask %q, reason %q: want the question unmarked and the story whole, its line breaks kept", face.Ask, face.Story.Reason)
	}
	needs := AgentAsk{Kind: AskInfo, Question: "Which license does the new package take?", Tried: "I read the README and ran go list -m all.", Needs: "The license. Its year too."}
	if unchecked := admit("t-needs", needs, "The why line gives the reason in one sentence: who needs this, or which problem it removes."); !slices.Equal(unchecked, []string{"needs"}) {
		t.Fatalf("needs of two sentences passed %v, want needs alone", unchecked)
	}
	needs.Unchecked = []string{"needs"}
	if face := faceOf(CaseAgentRequestInfo, needs); face.Ask != needs.Question || face.Story.Reason != "The agent's reason, unchecked: The license. Its year too." ||
		face.Story.View != "The agent's view: I read the README and ran go list -m all." {
		t.Fatalf("ask %q, reason %q, view %q: want needs marked unchecked, the question unmarked and what it tried whole", face.Ask, face.Story.Reason, face.Story.View)
	}
	both := AgentAsk{Kind: AskInfo, Question: "Fund it? Park it?", Tried: "read the README", Needs: "A. B."}
	if unchecked := admit("t-both", both, "An ask is one question or one instruction."); !slices.Equal(unchecked, []string{"question", "needs"}) {
		t.Fatalf("a broken question and needs passed %v, want both fields", unchecked)
	}
}

// roundTripCase is c as the store gives it back: its facts through JSON.
func roundTripCase(t *testing.T, c Case) Case {
	t.Helper()
	b, err := json.Marshal(c.Facts)
	if err != nil {
		t.Fatal(err)
	}
	c.Facts = nil
	if err := json.Unmarshal(b, &c.Facts); err != nil {
		t.Fatal(err)
	}
	return c
}

// labelByText is a gateway whose chat model answers the several-asks check
// true to the texts of several and false to every other, and returns its URL.
func labelByText(t *testing.T, several map[string]bool) string {
	t.Helper()
	ll := &fakeLiteLLM{answer: func(user string) string {
		var in struct{ State struct{ Text string } }
		json.Unmarshal([]byte(user), &in)
		return fmt.Sprintf(`{"several":%t}`, several[in.State.Text])
	}}
	return ll.srv(t).URL
}
