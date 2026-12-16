package digest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A digest reads the workspace file from the running session's pod and hands the ask and the text
// to one small call on the card's own task, with no chat thread. The answer comes back labelled with
// the path, the window comes from the gateway on the card's account, and no ask asks for a summary.
func TestADigestReadsAWorkspaceFileFromThePodAndAsksTheSmallModelOnce(t *testing.T) {
	e := newU4Env(t)
	m := e.model(100_000, "The store card, then the page card.")
	code, body := e.digest(m, e.in(cardID, "docs/plan.md", "which cards, in which order?"))
	if code != http.StatusOK || body != `{"calls":1,"text":"docs/plan.md: The store card, then the page card."}` {
		t.Fatalf("digest = %d %s", code, body)
	}
	wantWorker := []string{`/size Bearer msg-tok {"path":"docs/plan.md"}`, `/file Bearer msg-tok {"path":"docs/plan.md"}`}
	if got := strings.Join(e.workerIn, "\n"); got != strings.Join(wantWorker, "\n") {
		t.Fatalf("worker saw\n%s\nwant\n%s", got, strings.Join(wantWorker, "\n"))
	}
	if want := "/v1/window/small Bearer gw-token " + cardID; len(e.windowSeen) != 1 || e.windowSeen[0] != want {
		t.Fatalf("gateway saw %q, want %q", e.windowSeen, want)
	}
	if code, _ := e.digest(m, e.in(cardID, "docs/plan.md", "")); code != http.StatusOK {
		t.Fatalf("no ask = %d", code)
	}
	want := []string{cardID + "||which cards, in which order?|" + stepPlanText, cardID + "||Summarise this file.|" + stepPlanText}
	if strings.Join(m.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("model calls = %q, want %q", m.calls, want)
	}
	line, _ := e.store.Object("sessions/" + cardID + "/timeline.jsonl")
	if !strings.Contains(string(line), `"step":"digest"`) || !strings.Contains(string(line), `"path":"docs/plan.md"`) || !strings.Contains(string(line), `"calls":1`) {
		t.Fatalf("timeline = %s, want the digest step with the path and 1 call", line)
	}
}

// A file longer than the window is read in parts, each cut after a newline in its second half, one
// small call per part. Each call after the first holds the digest so far and the next lines. A fact
// in the file's last lines is in the answer, and the timeline counts the calls.
func TestADigestReadsALongFileInPartsAndKeepsTheFactsOfAllOfThem(t *testing.T) {
	e := newU4Env(t)
	m := e.model(22_538, "")
	m.reply = stepFacts
	ask := strings.Repeat("a", 299) + "?"
	code, body := e.digest(m, e.in(cardID, "docs/long.md", ask))
	if code != http.StatusOK || body != `{"calls":6,"text":"docs/long.md: facts: FACT-first FACT-last"}` {
		t.Fatalf("digest = %d %s", code, body)
	}
	lines := strings.SplitAfter(stepLong(), "\n")
	part := func(from, to int) string { return strings.Join(lines[from:to], "") }
	const so = "The digest so far:\nfacts: FACT-first\n\nThe next lines:\n"
	want := []string{
		cardID + "||" + ask + "|" + part(0, 168),
		cardID + "||" + ask + "|" + so + part(168, 336),
		cardID + "||" + ask + "|" + so + part(336, 504),
		cardID + "||" + ask + "|" + so + part(504, 672),
		cardID + "||" + ask + "|" + so + part(672, 840),
		cardID + "||" + ask + "|" + so + part(840, 900),
	}
	if len(m.calls) != len(want) {
		t.Fatalf("%d calls, want %d", len(m.calls), len(want))
	}
	for i := range want {
		if m.calls[i] != want[i] {
			t.Errorf("call %d = %.120q, want %.120q", i+1, m.calls[i], want[i])
		}
	}
	line, _ := e.store.Object("sessions/" + cardID + "/timeline.jsonl")
	if !strings.Contains(string(line), `"step":"digest"`) || !strings.Contains(string(line), `"calls":6`) || !strings.Contains(string(line), `"path":"docs/long.md"`) {
		t.Fatalf("timeline = %s, want one digest step with the path and 6 calls", line)
	}
}

// A part the model keeps refusing is halved down to 1,024 bytes, and the refusal that stays is
// one sentence that names the part and the way out.
func TestADigestGivesUpOnAPartTheModelRefusesAtItsSmallest(t *testing.T) {
	e := newU4Env(t)
	m := e.model(22_538, "x")
	m.err = &policy.Refusal{Decision: "refused_context", Reason: "the prompt is past the model's context window"}
	ask := strings.Repeat("a", 299) + "?"
	// the part is 16,812 bytes and each refusal halves it: 8,406, 4,203, 2,101, 1,050; half of that is below 1,024
	want := "digest: the small model refuses even a part of 1050 bytes of docs/plan.md as past its window: read it with grep"
	if code, body := e.digest(m, e.in(cardID, "docs/plan.md", ask)); code != http.StatusConflict || body != want {
		t.Fatalf("digest = %d %q, want %d %q", code, body, http.StatusConflict, want)
	}
}

// A file that is empty or no UTF-8 text is refused with the way out, and no model is called.
func TestADigestRefusesAFileThatIsEmptyOrNoText(t *testing.T) {
	e := newU4Env(t)
	m := e.model(100_000, "x")
	for path, want := range map[string]struct {
		code int
		body string
	}{
		"docs/empty.md": {http.StatusBadRequest, "docs/empty.md is empty: there is nothing to digest"},
		"docs/logo.png": {http.StatusUnsupportedMediaType, "digest: docs/logo.png is not UTF-8 text: name a text file"},
	} {
		if code, body := e.digest(m, e.in(cardID, path, "what is it?")); code != want.code || body != want.body {
			t.Errorf("%s = %d %q, want %d %q", path, code, body, want.code, want.body)
		}
	}
	if len(m.calls) != 0 {
		t.Fatalf("model calls = %q, want none", m.calls)
	}
}
