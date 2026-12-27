//go:build unix

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// testMessageHash is sha256("session-secret"), hex.
const testMessageHash = "135fa7d67146ca540f17e51e101d45de5b1edde8ea8a13f9c7b93b71aa21f8a4"

// A session never starts without what its guards need: a positive step cap,
// the message bearer's hash, the egress probe's targets, a push URL for a
// coding session and well-formed push rules. The bearer's hash is gone from
// the environment opencode inherits.
func TestLoadEnvRefusesWhatAGuardNeeds(t *testing.T) {
	setRequiredEnv(t)
	e, err := loadEnv()
	if err != nil || e.steps != 200 || e.messageHash != mustHash(t, testMessageHash) {
		t.Fatalf("loadEnv = steps %d, hash %x, %v", e.steps, e.messageHash, err)
	}
	if _, set := os.LookupEnv("MESSAGE_TOKEN_SHA256"); set {
		t.Error("MESSAGE_TOKEN_SHA256 left in the environment opencode inherits")
	}
	for _, tc := range []struct{ name, value string }{
		{"STEPS", ""}, {"STEPS", "0"}, {"STEPS", "-3"}, {"STEPS", "many"},
		{"MESSAGE_TOKEN_SHA256", ""}, {"MESSAGE_TOKEN_SHA256", "abc"}, {"MESSAGE_TOKEN_SHA256", strings.Repeat("z", 64)},
		{"EGRESS_CANARY", ""}, {"EGRESS_CANARY", "192.0.2.7:443"}, {"EGRESS_CANARY", "example.com"},
		{"EGRESS_DIRECT_IP", "one.one.one.one:443"}, {"EGRESS_DIRECT_IP", "192.0.2.7"},
		{"PUSH_URL", ""},
		{"MIGRATION_GLOBS", "db/migrations/*.sql"}, {"PIN_FILES", `["go.mod"`},
	} {
		setRequiredEnv(t)
		t.Setenv(tc.name, tc.value)
		if _, err := loadEnv(); err == nil {
			t.Errorf("%s=%q: loadEnv started the session", tc.name, tc.value)
		}
	}
}

func mustHash(t *testing.T, hexed string) [32]byte {
	t.Helper()
	h, err := parseHash(hexed)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestMessageEndpoint(t *testing.T) {
	var sent []string
	var answer error
	h := messageHandler(mustHash(t, testMessageHash), newPushGate(), func(ctx context.Context, p prompts.Prompt, model string) error {
		if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > harness.MessageTimeout {
			t.Errorf("hand-over deadline %v (set %v), want within %s", time.Until(dl), ok, harness.MessageTimeout)
		}
		sent = append(sent, p.Step()+": "+p.Facts())
		return answer
	}, newCheckinServe(t.TempDir(), nolog), nil, nil)
	post := func(auth, body string) int {
		req := httptest.NewRequest(http.MethodPost, "/message", strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	const body = `{"step":"nudge","text":"change approach"}`
	for name, auth := range map[string]string{"no bearer": "", "wrong bearer": "Bearer session-secreT", "basic": "Basic session-secret", "the hash itself": "Bearer " + testMessageHash} {
		if code := post(auth, body); code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, code)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("refused requests reached the harness: %q", sent)
	}
	if code := post("Bearer session-secret", `{"step":"nudge","text":"  "}`); code != http.StatusBadRequest {
		t.Errorf("empty text: status %d, want 400", code)
	}
	if code := post("Bearer session-secret", `{"step":"coding-plan","text":"change approach"}`); code != http.StatusBadRequest {
		t.Errorf("a step with no profile: status %d, want 400", code)
	}
	if code := post("Bearer session-secret", body); code != http.StatusNoContent || len(sent) != 1 || sent[0] != "nudge: change approach" {
		t.Fatalf("status %d, sent %q", code, sent)
	}
	for err, want := range map[error]int{harness.ErrNotSupported: http.StatusNotImplemented, harness.ErrNotRunning: http.StatusConflict, errors.New("boom"): http.StatusBadGateway} {
		answer = err
		if code := post("Bearer session-secret", body); code != want {
			t.Errorf("%v: status %d, want %d", err, code, want)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/message", nil)
	req.Header.Set("Authorization", "Bearer session-secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405", rec.Code)
	}
}

// The push token reaches the worker only on POST /push with the session's bearer, after
// killOthers returned and the commit is made. The endpoint takes one token and answers 409
// before the ask, while the agent is killed and after the token was taken.
func TestPushTokenOnlyAfterTheAgentIsGone(t *testing.T) {
	dir, e, base, mainHead, fork := changedSession(t)
	gate := newPushGate()
	h := messageHandler(mustHash(t, testMessageHash), gate, func(context.Context, prompts.Prompt, string) error { return nil }, newCheckinServe(t.TempDir(), nolog), nil, nil)
	post := func(auth, body string) int {
		req := httptest.NewRequest(http.MethodPost, "/push", strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	const bearer, tokW = "Bearer session-secret", `{"token":"tok-w"}`
	codes := []int{post(bearer, tokW)}
	var request, got string
	commit, err := commitAndPush(t.Context(), dir, e, base, mainHead, func() error {
		codes = append(codes, post(bearer, tokW))
		return nil
	}, func(commit string) (pushCred, error) {
		tok, err := gate.ask(t.Context(), commit, time.Second, writerFunc(func(p []byte) (int, error) {
			// factoryd reads the request and answers it
			request = string(p)
			codes = append(codes, post("Bearer session-secreT", tokW), post(bearer, `{"token":""}`), post(bearer, tokW), post(bearer, `{"token":"tok-x"}`))
			return len(p), nil
		}))
		got = tok.token
		return tok, err
	})
	codes = append(codes, post(bearer, tokW))
	if err != nil {
		t.Fatal(err)
	}
	// before, during the kill, wrong bearer, no token, the one token, a second token, after
	if want := []int{409, 409, 401, 400, 204, 409, 409}; !slices.Equal(codes, want) {
		t.Fatalf("POST /push answered %v, want %v", codes, want)
	}
	if got != "tok-w" {
		t.Fatalf("the push got token %q, want tok-w", got)
	}
	if want := `{"type":"push","push":{"commit":"` + commit + `","own":1}}` + "\n"; request != want {
		t.Fatalf("push request = %q, want %q", request, want)
	}
	if out, _ := exec.Command("git", "-C", fork, "rev-parse", "refs/heads/factory/t1").Output(); strings.TrimSpace(string(out)) != commit {
		t.Fatalf("fork branch = %q, want the pushed commit %s", out, commit)
	}
}

// Every route the session's port serves answers 401 to a request without the bearer.
func TestEveryRouteRefusesARequestWithoutTheBearer(t *testing.T) {
	h := messageHandler(mustHash(t, testMessageHash), newPushGate(), func(context.Context, prompts.Prompt, string) error { return nil },
		newCheckinServe(t.TempDir(), nolog), newWipServe(workerEnv{}, t.TempDir(), "", "", nolog), &endGate{})
	for _, route := range []string{"/message", "/push", "/tool", "/image", "/file", "/size", "/brief", "/brief/due", "/records", "/wip", "/end"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, route, strings.NewReader("{}")))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s without a bearer: status %d, want 401", route, rec.Code)
		}
	}
}

// factoryd's POST /end stops a report session's run with the summary it sent: an end before the
// run armed the gate cancels at its arming, the first end's summary stands, and a body with no
// summary is refused.
func TestAnEndStopsTheReportRunWithFactorydsSummary(t *testing.T) {
	end := &endGate{}
	h := messageHandler(mustHash(t, testMessageHash), newPushGate(), func(context.Context, prompts.Prompt, string) error { return nil },
		newCheckinServe(t.TempDir(), nolog), nil, end)
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/end", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer session-secret")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post(`{"summary":" "}`); code != http.StatusBadRequest {
		t.Fatalf("a blank summary = %d, want 400", code)
	}
	if code := post(`{"summary":"file_spec stored"}`); code != http.StatusNoContent {
		t.Fatalf("end = %d, want 204", code)
	}
	if code := post(`{"summary":"a second"}`); code != http.StatusNoContent || end.ended() != "file_spec stored" {
		t.Fatalf("second end = %d, summary %q; want the first's", code, end.ended())
	}
	ctx, cancel := context.WithCancel(context.Background())
	end.arm(cancel)
	if ctx.Err() == nil {
		t.Fatal("an end before the arming did not cancel the run")
	}
	coding := messageHandler(mustHash(t, testMessageHash), newPushGate(), func(context.Context, prompts.Prompt, string) error { return nil },
		newCheckinServe(t.TempDir(), nolog), nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/end", strings.NewReader(`{"summary":"x"}`))
	req.Header.Set("Authorization", "Bearer session-secret")
	rec := httptest.NewRecorder()
	coding.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("a coding session's end = %d, want 404", rec.Code)
	}
}

// A run factoryd ended records the end it sent: the cancel's finished event,
// "opencode serve: context canceled", reaches the record as a success with
// factoryd's summary, other events pass as they are, and a run a stop cut,
// or one no end reached, keeps its own finished event.
func TestAnEndedRunRecordsFactorydsSummary(t *testing.T) {
	cancelled := harness.Event{Kind: harness.EventFinished, Detail: map[string]any{"success": false, "summary": "opencode serve: context canceled"}}
	run := func(end *endGate, stopped bool) []harness.Event {
		var got []harness.Event
		emit := end.finished(func(ev harness.Event) { got = append(got, ev) }, func() bool { return stopped })
		emit(harness.Event{Kind: harness.EventToolCall, Detail: map[string]any{"tool": "file_spec"}})
		emit(cancelled)
		return got
	}
	ended := &endGate{}
	ended.take("file_spec stored the plan as revision 2")
	got := run(ended, false)
	if len(got) != 2 || got[0].Detail["tool"] != "file_spec" || got[1].Detail["success"] != true || got[1].Detail["summary"] != "file_spec stored the plan as revision 2" {
		t.Fatalf("the ended run's events = %+v", got)
	}
	if res := ended.result(harness.Result{Summary: "opencode serve: context canceled"}, false); !res.Success || res.Summary != "file_spec stored the plan as revision 2" {
		t.Fatalf("the ended run's result = %+v", res)
	}
	for name, got := range map[string][]harness.Event{"stopped": run(ended, true), "not ended": run(&endGate{}, false)} {
		if got[1].Detail["success"] != false || got[1].Detail["summary"] != "opencode serve: context canceled" {
			t.Fatalf("%s: the finished event = %+v, want the run's own", name, got[1].Detail)
		}
	}
}
