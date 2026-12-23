package digest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A digest reads the workspace file, here 90,000 bytes, from the running session's pod and hands the ask and the text
// to one small call on the card's own task, with no chat thread. The answer comes back labelled with
// the path, the window comes from the gateway on the card's account, and no ask asks for a summary.
func TestADigestReadsAWorkspaceFileFromThePodAndAsksTheSmallModelOnce(t *testing.T) {
	e := newU4Env(t)
	m := e.model(100_000, "The store card, then the page card.")
	code, body := e.digest(m, e.in(cardID, "docs/long.md", "which cards, in which order?"))
	if code != http.StatusOK || body != `{"calls":1,"text":"A small model's answer to the ask about docs/long.md, not its text: The store card, then the page card."}` {
		t.Fatalf("digest = %d %s", code, body)
	}
	wantWorker := []string{`/size Bearer msg-tok {"path":"docs/long.md"}`, `/file Bearer msg-tok {"path":"docs/long.md"}`}
	if got := strings.Join(e.workerIn, "\n"); got != strings.Join(wantWorker, "\n") {
		t.Fatalf("worker saw\n%s\nwant\n%s", got, strings.Join(wantWorker, "\n"))
	}
	if want := "/v1/window/small Bearer gw-token " + cardID; len(e.windowSeen) != 1 || e.windowSeen[0] != want {
		t.Fatalf("gateway saw %q, want %q", e.windowSeen, want)
	}
	if code, _ := e.digest(m, e.in(cardID, "docs/long.md", "")); code != http.StatusOK {
		t.Fatalf("no ask = %d", code)
	}
	want := []string{cardID + "||which cards, in which order?|" + stepLong(), cardID + "||Summarise this file.|" + stepLong()}
	if strings.Join(m.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("model calls = %q, want %q", m.calls, want)
	}
	line, _ := e.store.Object("sessions/" + cardID + "/timeline.jsonl")
	if !strings.Contains(string(line), `"step":"digest"`) || !strings.Contains(string(line), `"path":"docs/long.md"`) || !strings.Contains(string(line), `"calls":1`) {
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
	if code != http.StatusOK || body != `{"calls":6,"text":"A small model's answer to the ask about docs/long.md, not its text: facts: FACT-first FACT-last"}` {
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
	e.files["docs/mid.md"] = stepLong()[:33_000]
	m := e.model(20_944, "x")
	m.err = &policy.Refusal{Decision: "refused_context", Reason: "the prompt is past the model's context window"}
	// the model refuses every call that holds the file's last line, line 330
	m.refuses = func(text string) bool { return strings.Contains(text, "line 330 ") }
	ask := strings.Repeat("a", 299) + "?"
	// the part is (20,944 - 20,944/50 - 100 - 16,384) x 3 = (20,944 - 418 - 100 - 16,384) x 3 = 12,126
	// bytes. Each refusal of the last line halves it, to 6,063, 3,031 and 1,515, and half of that is
	// below 1,024. The parts the halvings add to the 33,000 bytes stay within the 8 that fit.
	want := "digest: the small model refuses even a part of 1515 bytes of docs/mid.md as past its window: read it with grep"
	if code, body := e.digest(m, e.in(cardID, "docs/mid.md", ask)); code != http.StatusConflict || body != want {
		t.Fatalf("digest = %d %q, want %d %q", code, body, http.StatusConflict, want)
	}
	if last := m.calls[len(m.calls)-1]; !m.refuses(last) {
		t.Fatalf("the last call %q, want the refused last line", last)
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

// A file no longer than a digest's answer may be, 8,192 tokens of 4 bytes, comes back whole with
// no model call: the 41-byte plan and a file of exactly 32,768 bytes. One byte more is one call.
func TestADigestOfAFileNoLongerThanItsAnswerIsTheFileWhole(t *testing.T) {
	e := newU4Env(t)
	e.files["docs/edge.md"] = strings.Repeat("x\n", 16384)
	e.files["docs/over.md"] = strings.Repeat("x\n", 16384) + "y"
	m := e.model(100_000, "an x a line, then a y.")
	code, body := e.digest(m, e.in(cardID, "docs/plan.md", "which cards?"))
	if want := `{"calls":0,"text":"docs/plan.md is 41 bytes, short enough to read whole, so here it is in place of a digest of your ask:\nPlan\nStore card first, page card second.\n"}`; code != http.StatusOK || body != want {
		t.Fatalf("digest = %d %s\nwant %s", code, body, want)
	}
	if code, body := e.digest(m, e.in(cardID, "docs/edge.md", "")); code != http.StatusOK || !strings.HasPrefix(body, `{"calls":0,"text":"docs/edge.md is 32768 bytes,`) {
		t.Fatalf("digest = %d %.80s", code, body)
	}
	if len(m.calls) != 0 {
		t.Fatalf("model calls = %q, want none", m.calls)
	}
	if code, body := e.digest(m, e.in(cardID, "docs/over.md", "")); code != http.StatusOK || body != `{"calls":1,"text":"A small model's answer to the ask about docs/over.md, not its text: an x a line, then a y."}` {
		t.Fatalf("digest = %d %s", code, body)
	}
	line, _ := e.store.Object("sessions/" + cardID + "/timeline.jsonl")
	if !strings.Contains(string(line), `"calls":0`) || !strings.Contains(string(line), `"path":"docs/plan.md"`) {
		t.Fatalf("timeline = %s, want the plan's digest step with 0 calls", line)
	}
}
