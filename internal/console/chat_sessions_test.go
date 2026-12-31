package console

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// sessionsTimeline is t-r's timeline with two sessions: s1 on
// small, nudged, tripped, messaged and checked in, which ended
// without a push, and s2 on big, which pushed abc123.
const sessionsTimeline = `{"step":"session_start","time":"2026-10-11T10:00:00Z","session":"s1","parent":"","model":"small","attempt":1,"start_ref":"0a1b2c3"}
{"step":"nudge","time":"2026-10-11T10:04:00Z","session":"s1","tool":"read","count":3}
{"step":"supervisor","time":"2026-10-11T10:05:00Z","session":"s1","detector":"repetition","trip":"read a.go 3 times","digest":"","decision":"guide","guidance":"change approach","reason":"","called":true}
{"step":"message","time":"2026-10-11T10:05:01Z","session":"s1"}
{"step":"message","time":"2026-10-11T10:06:00Z","session":"s1","from":"sebastian"}
{"step":"checkin","time":"2026-10-11T10:07:00Z","session":"s1","detector":"no_write","trip":"no write in 8 min","digest":"","decision":"redirect","guidance":"run the failing acceptance test","reason":"","called":true}
{"step":"session_end","time":"2026-10-11T10:12:30Z","session":"s1","parent":"","model":"small","attempt":1,"outcome":"no_push","summary":"stopped without a push","started":"2026-10-11T10:00:00Z"}
{"step":"session_start","time":"2026-10-11T10:13:00Z","session":"s2","parent":"s1","model":"big","attempt":2,"start_ref":"0a1b2c3"}
{"step":"session_end","time":"2026-10-11T10:40:00Z","session":"s2","parent":"s1","model":"big","attempt":2,"outcome":"pushed","summary":"added the p95","started":"2026-10-11T10:13:00Z","commit":"abc123"}
`

// s1Transcript and s2Transcript are the two sessions' transcripts as the
// session recorder writes them.
const (
	s1Transcript = `{"time":"2026-10-11T10:00:05Z","kind":"model_call","detail":{"reason":"tool-calls","tokens":{"total":1500,"input":400,"output":100,"reasoning":0,"cache":{"read":1000,"write":0}},"cost":0,"text":"reading"}}
{"time":"2026-10-11T10:00:10Z","kind":"tool_call","detail":{"tool":"read","status":"completed","args":{"path":"a.go"},"args_sha256":"aa","duration_ms":120}}
{"time":"2026-10-11T10:01:00Z","kind":"tool_call","detail":{"tool":"edit","status":"completed","args":{"path":"a.go"},"args_sha256":"bb","duration_ms":40}}
{"time":"2026-10-11T10:01:01Z","kind":"file_change","detail":{"path":"a.go","sha256":"cc","tool":"edit","bytes":300}}
{"time":"2026-10-11T10:02:00Z","kind":"command","detail":{"command":"go test ./...","status":"completed","exit":1,"output":"FAIL: want 3","duration_ms":2300,"bytes":12}}
{"time":"2026-10-11T10:03:00Z","kind":"checkpoint","detail":{"diff":{"files":1,"insertions":10,"deletions":2},"patch":"diff --git a/a.go b/a.go"}}
`
	s2Transcript = `{"time":"2026-10-11T10:13:30Z","kind":"model_call","detail":{"reason":"tool-calls","tokens":{"total":4200,"input":4000,"output":200,"reasoning":0},"cost":0,"text":"fixing the mean to the p95"}}
{"time":"2026-10-11T10:20:00Z","kind":"file_change","detail":{"path":"stats.go","sha256":"dd","tool":"write","bytes":900}}
{"time":"2026-10-11T10:30:00Z","kind":"command","detail":{"command":"go test ./...","status":"completed","exit":0,"output":"ok","duration_ms":800,"bytes":2}}
{"time":"2026-10-11T10:39:00Z","kind":"checkpoint","detail":{"diff":{"files":2,"insertions":40,"deletions":8},"patch":"diff --git a/stats.go b/stats.go"}}
`
)

// trCalls are t-r's model calls in the ledger: three of s1 on
// small, one after s1's end and before s2's start, two of s2 on
// big.
var trCalls = []policy.ModelCall{
	{Ref: "small", At: time.Date(2026, 10, 11, 10, 0, 5, 0, time.UTC), EUR: 0.0008, Usage: policy.Usage{PromptTokens: 40000, CachedTokens: 36000}},
	{Ref: "small", At: time.Date(2026, 10, 11, 10, 2, 0, 0, time.UTC), EUR: 0.0010, Usage: policy.Usage{PromptTokens: 52000, CachedTokens: 50000}},
	{Ref: "small", At: time.Date(2026, 10, 11, 10, 5, 0, 0, time.UTC), EUR: 0.0009, Usage: policy.Usage{PromptTokens: 46651, CachedTokens: 44000}},
	{Ref: "small", At: time.Date(2026, 10, 11, 10, 12, 45, 0, time.UTC), EUR: 0.0045, Usage: policy.Usage{PromptTokens: 30000}},
	{Ref: "big", At: time.Date(2026, 10, 11, 10, 13, 30, 0, time.UTC), EUR: 0.0180, Usage: policy.Usage{PromptTokens: 70000, CachedTokens: 66000}},
	{Ref: "big", At: time.Date(2026, 10, 11, 10, 30, 0, 0, time.UTC), EUR: 0.0240, Usage: policy.Usage{PromptTokens: 111723, CachedTokens: 105000}},
}

// s2Cost is s2's two calls: prompt tokens 70,000 and 111,723, the lower
// of the middle two the median; 171,000 of 181,723 cached (94.1%); 0.042
// EUR over two calls.
const s2Cost = "cost: big, 2 calls, prompt tokens per call median 70,000 max 111,723, 94% cached, 0.0210 EUR per call\n"

// newSessionsRig is the chat rig with t-r #11's two sessions and their
// transcripts.
func newSessionsRig(t *testing.T) (*rig, *chatGateway) {
	r, _, g := newChatRig(t)
	r.objects["sessions/t-r/timeline.jsonl"] = []byte(sessionsTimeline)
	r.objects["sessions/t-r/s1.jsonl"] = []byte(s1Transcript)
	r.objects["sessions/t-r/s2.jsonl"] = []byte(s2Transcript)
	return r, g
}

const ()

// A prover's transcripts hold the plan's blind proofs: every read that
// would open one is refused unread and says why; the session read keeps
// its timeline lines, which carry factoryd's words alone.
func TestChatSessionReadsRefuseAProver(t *testing.T) {
	r, g := newSessionsRig(t)
	r.cards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Track: policy.TrackPlan, Process: "spec", Repository: "sf/code", IssueNumber: 90}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-prove", Kind: "agent", Status: "running",
			Source: kernel.SourceProver, Parent: "t-plan", Track: policy.TrackDirect, Repository: "sf/code"}})
	r.objects["sessions/t-prove/timeline.jsonl"] = []byte(sessionsTimeline)
	r.objects["sessions/t-prove/s1.jsonl"] = []byte(strings.ReplaceAll(s1Transcript, "a.go", "proofs/key_log/key_log_test.go"))
	r.objects["sessions/t-prove/s2.jsonl"] = []byte(strings.ReplaceAll(s2Transcript, "stats.go", "proofs/key_log/key_log_test.go"))
	const why = "Task t-prove is plan t-plan's prover: its sessions hold the plan's blind proofs, which no read outside the prover shows."
	status, msg := refused(t, r, "session_steps", toolInput{TaskID: "t-prove"})
	equal(t, "the steps of a prover", []any{status, msg}, []any{http.StatusForbidden, why})
	got := reads(t, r, g, "session", `{"task_id":"t-prove"}`, "session_search", `{"task_id":"t-prove","query":"key_log"}`)
	if !strings.HasSuffix(got[0], "\n"+why) || !strings.HasPrefix(got[1], `no hit for "key_log"`) || !strings.Contains(got[1], why) {
		t.Fatalf("the reads = %q, want each to end on the refusal", got)
	}
	for _, text := range got {
		if strings.Contains(text, "key_log_test.go") || strings.Contains(text, "files changed") {
			t.Fatalf("a read holds the transcript: %q", text)
		}
	}
}

// A planner session that starts after factoryd refused a hand-in, a
// plan_refused row between the sessions, started for factoryd's findings;
// the same row before the previous session's end is not why.
func TestAPlannerSessionAfterARefusedHandInStartedForTheFindings(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 22, 9, m, 0, 0, time.UTC) }
	all := []sessionRef{{N: 1, Started: at(0), Ended: at(10), Outcome: "no_push"}, {N: 2, Started: at(20)}}
	for _, c := range []struct {
		refused time.Time
		want    string
	}{
		{at(15), "factoryd's findings on the plan"},
		{at(5), "the previous session ended without a push"},
	} {
		events := []kernel.Event{{Kind: kernel.EventPlanRefused, At: c.refused, Detail: map[string]any{"step": "planner-cards", "findings": []string{"plan: card export: brief empty"}}}}
		if got := startedBecause(all, all[1], nil, events); got != c.want {
			t.Errorf("refused at %s: %q, want %q", c.refused.Format("15:04"), got, c.want)
		}
	}
}

// A card's check-ins, booked on the project's chat for it, are a cost line
// of their own beside its own calls: big's one call at 1,000 prompt tokens,
// half cached, 0.02 EUR; the two check-ins at 3,000 and 5,000, 2,000 of
// 8,000 cached (25%), 0.04 + 0.06 = 0.10 EUR over two calls. A building
// run's EUR is its card's own account: the run of 10:00 holds big's 0.02.
func TestACardsCheckinsAreACostLineOfTheirOwn(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 5, 0, 0, time.UTC)
	calls := []policy.ModelCall{
		{Ref: "big", At: at, EUR: 0.02, Usage: policy.Usage{PromptTokens: 1000, CachedTokens: 500}},
		{Ref: "checkin/big", At: at, EUR: 0.04, BookedOn: "t-chat-x", Usage: policy.Usage{PromptTokens: 3000}},
		{Ref: "checkin/big", At: at.Add(time.Minute), EUR: 0.06, BookedOn: "t-chat-x", Usage: policy.Usage{PromptTokens: 5000, CachedTokens: 2000}},
	}
	want := []string{"cost: big, 1 call, prompt tokens per call median 1,000 max 1,000, 50% cached, 0.0200 EUR per call",
		"cost: checkin/big, booked on t-chat-x, 2 calls, prompt tokens per call median 3,000 max 5,000, 25% cached, 0.0500 EUR per call"}
	if got := costLines(calls); !slices.Equal(got, want) {
		t.Errorf("costLines = %q, want %q", got, want)
	}
	steps := []map[string]any{{"step": "session_start", "time": "2026-12-22T10:00:00Z", "attempt": 1.0, "model": "big"}}
	runs := runsOf(kernel.Task{ID: "t1"}, nil, steps, calls, at.Add(time.Hour))
	if len(runs) != 1 || runs[0].Kind != "building" || runs[0].EUR != 0.02 {
		t.Errorf("runs = %+v, want one building run at its own 0.02 EUR", runs)
	}
}

// What a gate found for an agent stands on the card's life, on the run it
// ended. It says so too when no session follows. A session's own findings and
// those that went to the card are no such line.
func TestWhatAGateFoundStandsOnTheCardsLife(t *testing.T) {
	step := func(clock, name string, more map[string]any) map[string]any {
		more["step"], more["time"] = name, "2026-12-31T10:"+clock+"Z"
		return more
	}
	steps := []map[string]any{
		step("00:00", "session_start", map[string]any{"attempt": 1.0, "model": "big"}),
		step("05:12", "session_end", map[string]any{"attempt": 1.0, "model": "big", "outcome": "pushed"}),
		step("05:13", "stage_findings", map[string]any{"stage": "review", "to": "card", "findings": []any{"the README lacks a link"}}),
		step("05:14", "stage_findings", map[string]any{"stage": "policy", "to": "agent", "findings": []any{"x_test.go:3 removes TestGone", "x_test.go:9 removes TestOld"}}),
		step("05:15", "stage_findings", map[string]any{"stage": "session", "to": "agent", "findings": []any{"no push"}}),
		step("05:20", "session_start", map[string]any{"attempt": 2.0, "model": "big"}),
	}
	runs := runsOf(kernel.Task{ID: "t1"}, nil, steps, nil, time.Date(2026, 12, 31, 10, 16, 0, 0, time.UTC))
	want := []string{"attempt 1, big, pushed", "the stage policy found: x_test.go:3 removes TestGone (and 1 more)"}
	if len(runs) != 2 || !slices.Equal(runs[0].Notes, want) || len(runs[1].Notes) != 0 {
		t.Fatalf("runs = %+v, want the first with the notes %q and the second with none", runs, want)
	}
	if last := runsOf(kernel.Task{ID: "t1"}, nil, steps[:4], nil, time.Date(2026, 12, 31, 10, 16, 0, 0, time.UTC)); len(last) != 1 || !slices.Equal(last[0].Notes, want) {
		t.Fatalf("with no session after them the runs = %+v, want the notes %q", last, want)
	}
}
