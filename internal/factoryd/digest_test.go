package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type fakeDigester struct {
	mu     sync.Mutex
	calls  []string
	answer string
	err    error
	window int
	// reply, when set, answers each call from its text, the way a model reads it
	reply func(text string) string
	// refuseOnce answers the first call with the gateway's refusal of a prompt past the window
	refuseOnce bool
	// block holds each call until its context ends
	block bool
}

func (f *fakeDigester) Window(context.Context, string, string) (int, error) {
	return cmp.Or(f.window, 100_000), nil
}

func (f *fakeDigester) Digest(ctx context.Context, taskID, thread, ask, text string) (string, error) {
	if f.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, taskID+"|"+thread+"|"+ask+"|"+text)
	if f.refuseOnce {
		f.refuseOnce = false
		return "", &policy.Refusal{Decision: gateway.RefusedContext, Reason: "the prompt is past the model's context window"}
	}
	if f.reply != nil {
		return f.reply(text), f.err
	}
	return f.answer, f.err
}

func (e *lookEnv) digest(t *testing.T, d Digester, body string) (int, string) {
	t.Helper()
	rr := httptest.NewRecorder()
	e.runner.DigestHandler(d)(rr, httptest.NewRequest(http.MethodPost, "/internal/digest", strings.NewReader(body)))
	return rr.Code, strings.TrimSpace(rr.Body.String())
}

// A digest reads the workspace file from the running session's pod with
// the session's message bearer and hands the ask and the text to one
// Small call on the card's own task, no chat thread; the answer comes
// back labelled with the path. No ask asks for a summary.
func TestDigestOfAWorkspaceFile(t *testing.T) {
	e := newLookEnv(t)
	d := &fakeDigester{answer: "The store card, then the page card."}
	code, body := e.digest(t, d, `{"task_id":"t-1","path":"docs/plan.md","ask":"which cards, in which order?"}`)
	if code != http.StatusOK || body != `{"calls":1,"text":"docs/plan.md: The store card, then the page card."}` {
		t.Fatalf("digest = %d %s", code, body)
	}
	if len(e.workerIn) != 2 || e.workerIn[0] != `/size Bearer msg-tok {"path":"docs/plan.md"}` || e.workerIn[1] != `/file Bearer msg-tok {"path":"docs/plan.md"}` {
		t.Fatalf("worker = %v", e.workerIn)
	}
	if code, _ := e.digest(t, d, `{"task_id":"t-1","path":"docs/plan.md"}`); code != http.StatusOK {
		t.Fatalf("no ask = %d", code)
	}
	want := []string{"t-1||which cards, in which order?|" + planText, "t-1||Summarise this file.|" + planText}
	if strings.Join(d.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("digest calls = %q, want %q", d.calls, want)
	}
}

// Every refusal is one sentence naming the state and what to do: the
// worker's own passed on with its status, a worker that sends more than
// the cap refused as the worker would, a refused or failed or empty call
// named, and nothing asked of the model without the file's text.
func TestDigestRefusals(t *testing.T) {
	e := newLookEnv(t)
	d := &fakeDigester{answer: "an answer"}
	for _, tc := range []struct {
		in     string
		status int
		want   string
	}{
		{`{"task_id":"t-1"}`, http.StatusBadRequest, "task_id and path are required"},
		{`{"task_id":"t-9","path":"docs/plan.md"}`, http.StatusNotFound, "no task t-9"},
		{`{"task_id":"t-2","path":"docs/plan.md"}`, http.StatusConflict, "task t-2 runs no session now: a workspace file is read from the running session's sandbox"},
		{`{"task_id":"t-1","path":"docs/none.md"}`, http.StatusNotFound, "no file docs/none.md in the workspace"},
		{`{"task_id":"t-1","path":"/etc/hostname"}`, http.StatusForbidden, "/etc/hostname is outside the workspace"},
		{`{"task_id":"t-1","path":"old.png"}`, http.StatusConflict, "task t-1's session runs a worker without the workspace read: its next session has it"},
		{`{"task_id":"t-1","path":"docs/big.md"}`, http.StatusRequestEntityTooLarge,
			"digest: docs/big.md needs at least 355 parts, at most 19 fit one call: ask about a part of it, found with grep"},
	} {
		if code, body := e.digest(t, d, tc.in); code != tc.status || body != tc.want {
			t.Errorf("%s = %d %q, want %d %q", tc.in, code, body, tc.status, tc.want)
		}
	}
	if len(d.calls) != 0 {
		t.Fatalf("digest calls = %q, want none", d.calls)
	}

	ok := `{"task_id":"t-1","path":"docs/plan.md","ask":"the cards"}`
	d.err = &policy.Refusal{Decision: "refused_budget", Reason: "task t-1 has 0.000100 EUR left"}
	if code, body := e.digest(t, d, ok); code != http.StatusConflict || body != "the digest of docs/plan.md was refused (refused_budget): task t-1 has 0.000100 EUR left" {
		t.Fatalf("refused = %d %q", code, body)
	}
	d.err = errors.New("stream ended before [DONE]")
	if code, body := e.digest(t, d, ok); code != http.StatusBadGateway || body != "the small model did not answer on docs/plan.md: ask again shortly" {
		t.Fatalf("failed = %d %q", code, body)
	}
	d.err, d.answer = nil, " \n"
	if code, body := e.digest(t, d, ok); code != http.StatusBadGateway || body != "the small model answered nothing on docs/plan.md: ask again, or read the part you need" {
		t.Fatalf("empty = %d %q", code, body)
	}
}

const longDigestLines = 900

// longDigestFile is 900 lines of exactly 100 bytes each, 90,000 bytes or
// 30,000 tokens at 3 bytes, with a fact on line 1 and another among the last 50.
func longDigestFile() string {
	var b strings.Builder
	for i := 1; i <= longDigestLines; i++ {
		line := fmt.Sprintf("line %d", i)
		switch i {
		case 1:
			line = "FACT-first " + line
		case 890:
			line = "FACT-last " + line
		}
		fmt.Fprintf(&b, "%-99s\n", line)
	}
	return b.String()
}

// wideDigestFile is 20 lines of 8,600 bytes each, 172,000 bytes.
func wideDigestFile() string {
	return strings.Repeat(strings.Repeat("w", 8_599)+"\n", 20)
}

// factsIn is the stub model: it answers the FACT words its input holds, the
// digest so far among them, each once.
func factsIn(text string) string {
	var facts []string
	for _, w := range strings.Fields(text) {
		if strings.HasPrefix(w, "FACT-") && !slices.Contains(facts, w) {
			facts = append(facts, w)
		}
	}
	return "facts: " + strings.Join(facts, " ")
}

// With a window of 10,000 tokens, an ask of 300 bytes (100 tokens at 3 bytes)
// and a digest capped at 2,048, a part is 10,000 - 200 margin - 100 - 2,048
// for the digest so far - 2,048 for the answer = 5,604 tokens, 16,812 bytes,
// cut after a newline in its second half: 168 lines of 100 bytes. A file of
// 900 lines is 5 parts of 168 and one of 60: 6 parts, each one small call.
// The second call holds the first digest and the lines after the first
// part's last, and a fact of the last 50 lines is in the answer.
func TestDigestReadsALongFileInParts(t *testing.T) {
	e := newLookEnv(t)
	e.runner.timeline = &Timeline{Objects: &fakeObjectStore{}}
	d := &fakeDigester{window: 10_000, reply: factsIn}
	ask := strings.Repeat("a", 299) + "?"
	code, body := e.digest(t, d, `{"task_id":"t-1","path":"docs/long.md","ask":"`+ask+`"}`)
	if code != http.StatusOK || body != `{"calls":6,"text":"docs/long.md: facts: FACT-first FACT-last"}` {
		t.Fatalf("digest = %d %s", code, body)
	}
	lines := strings.SplitAfter(longDigestFile(), "\n")
	part := func(from, to int) string { return strings.Join(lines[from:to], "") }
	const so = "The digest so far:\nfacts: FACT-first\n\nThe next lines:\n"
	want := []string{
		"t-1||" + ask + "|" + part(0, 168),
		"t-1||" + ask + "|" + so + part(168, 336),
		"t-1||" + ask + "|" + so + part(336, 504),
		"t-1||" + ask + "|" + so + part(504, 672),
		"t-1||" + ask + "|" + so + part(672, 840),
		"t-1||" + ask + "|" + so + part(840, 900),
	}
	if len(d.calls) != 6 {
		t.Fatalf("%d calls, want 6", len(d.calls))
	}
	for i := range want {
		if d.calls[i] != want[i] {
			t.Errorf("call %d = %.120q, want %.120q", i+1, d.calls[i], want[i])
		}
	}
	puts := e.runner.timeline.Objects.(*fakeObjectStore).puts
	if len(puts) != 1 || !strings.Contains(string(puts[0].body), `"step":"digest"`) || !strings.Contains(string(puts[0].body), `"calls":6`) || !strings.Contains(string(puts[0].body), `"path":"docs/long.md"`) {
		t.Fatalf("timeline = %+v, want one digest step with the path and 6 calls", puts)
	}
}

// A part the model refuses as past its window is halved and read again: the
// first call of 168 lines is refused once, then each part is 8,406 bytes cut
// after a newline in its second half, 84 lines, so 900 lines are 10 parts of
// 84 and one of 60: 11 calls that answer, 12 asked.
func TestDigestHalvesAPartTheModelRefusesAsTooLong(t *testing.T) {
	e := newLookEnv(t)
	d := &fakeDigester{window: 10_000, reply: factsIn, refuseOnce: true}
	code, body := e.digest(t, d, `{"task_id":"t-1","path":"docs/long.md","ask":"`+strings.Repeat("a", 299)+`?"}`)
	if code != http.StatusOK || body != `{"calls":11,"text":"docs/long.md: facts: FACT-first FACT-last"}` || len(d.calls) != 12 {
		t.Fatalf("digest = %d %s after %d asks", code, body, len(d.calls))
	}
	lines := strings.SplitAfter(longDigestFile(), "\n")
	if want := strings.Join(lines[:168], ""); !strings.HasSuffix(d.calls[0], "|"+want) {
		t.Errorf("the first ask is not the 168 lines")
	}
	if want := strings.Join(lines[:84], ""); !strings.HasSuffix(d.calls[1], "|"+want) {
		t.Errorf("the second ask is not the first 84 lines")
	}
}

// The reads and the parts share one time budget that starts before the first
// read: a call that outlasts it, in a part or in a read, answers the budget's
// refusal naming the action, never the deadline.
func TestDigestRefusesWhenItsBudgetRunsOut(t *testing.T) {
	for name, tc := range map[string]struct {
		budget time.Duration
		block  bool
		want   string
	}{
		"in a part":   {time.Second, true, "digest: docs/plan.md ran past its 1 s: ask about a part of it, found with grep"},
		"in the read": {time.Nanosecond, false, "digest: docs/plan.md ran past its 0 s before it was read: ask about a part of it, found with grep"},
	} {
		e := newLookEnv(t)
		d := &fakeDigester{block: tc.block, answer: "x"}
		rr := httptest.NewRecorder()
		e.runner.serveDigest(rr, httptest.NewRequest(http.MethodPost, "/internal/digest", strings.NewReader(`{"task_id":"t-1","path":"docs/plan.md"}`)), d, tc.budget)
		if got := strings.TrimSpace(rr.Body.String()); rr.Code != http.StatusRequestTimeout || got != tc.want {
			t.Errorf("%s: %d %q, want %q", name, rr.Code, got, tc.want)
		}
	}
}

// A window of 0 and a window with no room for the ask and the answer are
// refused apart, each with an action that helps.
func TestDigestRefusesAWindowThatCannotSizeAPart(t *testing.T) {
	e := newLookEnv(t)
	for _, tc := range []struct {
		window int
		code   int
		want   string
	}{
		{-1, http.StatusBadGateway, "digest: the gateway reports no window for the small model, so docs/plan.md cannot be sized: read it with grep"},
		{2000, http.StatusConflict, "digest: the small model's window of 2000 tokens leaves no room for your ask and its answer: shorten the ask, or read docs/plan.md with grep"},
	} {
		d := &fakeDigester{window: tc.window}
		if code, body := e.digest(t, d, `{"task_id":"t-1","path":"docs/plan.md"}`); code != tc.code || body != tc.want || len(d.calls) != 0 {
			t.Errorf("window %d: %d %q, want %d %q with no call", tc.window, code, body, tc.code, tc.want)
		}
	}
}

// The parts are counted as cutPart cuts them, before the first call and
// after a halving. With the 7 tokens of the default ask, a window of 10,000
// makes a part of 10,000 - 200 - 7 - 4,096 = 5,697 tokens, 17,091 bytes, which
// the 172,000 bytes of docs/wide.md would fill 11 times; but each line ends
// past half a part (8,545 bytes), so each part is one line: 20 parts, refused
// before a call. A window of 11,000 makes a part of 11,000 - 220 - 7 - 4,096 =
// 6,677 tokens, 20,031 bytes: two lines, 10 parts. The first is refused as
// past the window, and at 10,015 bytes a part is one line: 0 calls answered
// and 20 parts to go, refused after the one call asked.
func TestDigestCountsThePartsItCuts(t *testing.T) {
	e := newLookEnv(t)
	const want = "digest: docs/wide.md needs at least 20 parts, at most 19 fit one call: ask about a part of it, found with grep"
	for _, tc := range []struct {
		window, asked int
	}{{10_000, 0}, {11_000, 1}} {
		d := &fakeDigester{window: tc.window, answer: "x", refuseOnce: true}
		code, body := e.digest(t, d, `{"task_id":"t-1","path":"docs/wide.md"}`)
		if code != http.StatusRequestEntityTooLarge || body != want || len(d.calls) != tc.asked {
			t.Errorf("window %d: %d %q after %d calls, want %d %q after %d", tc.window, code, body, len(d.calls), http.StatusRequestEntityTooLarge, want, tc.asked)
		}
	}
}

// A file that fits one call is read in one.
func TestDigestReadsAShortFileInOneCall(t *testing.T) {
	e := newLookEnv(t)
	d := &fakeDigester{answer: "short", window: 10_000}
	code, body := e.digest(t, d, `{"task_id":"t-1","path":"docs/plan.md"}`)
	if code != http.StatusOK || body != `{"calls":1,"text":"docs/plan.md: short"}` || len(d.calls) != 1 {
		t.Fatalf("digest = %d %s, calls %d", code, body, len(d.calls))
	}
}

// A part with no rune start in its bound is cut at the bound: 4,096 bytes of
// continuation bytes are 4 parts of 1,024.
func TestDigestCutsAPartWithNoRuneStartAtItsBound(t *testing.T) {
	if got := partsOf(strings.Repeat("\x80", 4096), 1024); got != 4 {
		t.Fatalf("partsOf = %d, want 4", got)
	}
}
