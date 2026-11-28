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
}

func (f *fakeDigester) Window(context.Context, string, string) (int, error) {
	return cmp.Or(f.window, 100_000), nil
}

func (f *fakeDigester) Digest(_ context.Context, taskID, thread, ask, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, taskID+"|"+thread+"|"+ask+"|"+text)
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
	if len(e.workerIn) != 1 || e.workerIn[0] != `/file Bearer msg-tok {"path":"docs/plan.md"}` {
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
		{`{"task_id":"t-1","path":"docs/huge.md"}`, http.StatusRequestEntityTooLarge,
			"digest: docs/huge.md is over 16 MiB: read a part with grep"},
		{`{"task_id":"t-1","path":"docs/big.md"}`, http.StatusRequestEntityTooLarge,
			"digest: docs/big.md is over 16 MiB: read a part with grep"},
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

const longDigestLines = 1200

// longDigestFile is 1200 lines of exactly 100 bytes each, 30,000 tokens, with
// a fact on line 1 and another among the last 50.
func longDigestFile() string {
	var b strings.Builder
	for i := 1; i <= longDigestLines; i++ {
		line := fmt.Sprintf("line %d", i)
		switch i {
		case 1:
			line = "FACT-first " + line
		case 1190:
			line = "FACT-last " + line
		}
		fmt.Fprintf(&b, "%-99s\n", line)
	}
	return b.String()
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

// With a window of 10,000 tokens, an ask of 100 tokens and a digest capped at
// 2,048, a part is 10,000 - 200 margin - 100 - 2,048 = 7,652 tokens, 30,608
// bytes, 306 lines of 100 bytes. A file of 30,000 tokens (120,000 bytes) is
// 306 + 306 + 306 + 282 lines: 4 parts, each one small call. The second call
// holds the first digest and the lines after the first part's last, and a
// fact of the last 50 lines is in the answer.
func TestDigestReadsALongFileInParts(t *testing.T) {
	e := newLookEnv(t)
	d := &fakeDigester{window: 10_000, reply: factsIn}
	ask := strings.Repeat("a", 399) + "?"
	code, body := e.digest(t, d, `{"task_id":"t-1","path":"docs/long.md","ask":"`+ask+`"}`)
	if code != http.StatusOK || body != `{"calls":4,"text":"docs/long.md: facts: FACT-first FACT-last"}` {
		t.Fatalf("digest = %d %s", code, body)
	}
	lines := strings.SplitAfter(longDigestFile(), "\n")
	part := func(from, to int) string { return strings.Join(lines[from:to], "") }
	want := []string{
		"t-1||" + ask + "|" + part(0, 306),
		"t-1||" + ask + "|The digest so far:\nfacts: FACT-first\n\nThe next lines:\n" + part(306, 612),
		"t-1||" + ask + "|The digest so far:\nfacts: FACT-first\n\nThe next lines:\n" + part(612, 918),
		"t-1||" + ask + "|The digest so far:\nfacts: FACT-first\n\nThe next lines:\n" + part(918, 1200),
	}
	if len(d.calls) != 4 {
		t.Fatalf("%d calls, want 4", len(d.calls))
	}
	for i := range want {
		if d.calls[i] != want[i] {
			t.Errorf("call %d = %.120q, want %.120q", i+1, d.calls[i], want[i])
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
