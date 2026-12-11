package digest_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// Every refusal is one sentence naming the state and what to do. It covers the request, the task,
// the worker's own refusals and the sizes a file may have.
func TestADigestRefusesInOneSentenceThatNamesWhatToDo(t *testing.T) {
	e := newU4Env(t)
	m := e.model(100_000, "an answer")
	for _, tc := range []struct {
		name, in string
		status   int
		want     string
	}{
		{"no path", `{"task_id":"t1410"}`, http.StatusBadRequest, "task_id and path are required"},
		{"no task id", `{"path":"docs/plan.md"}`, http.StatusBadRequest, "task_id and path are required"},
		{"a body that is no JSON", `[`, http.StatusBadRequest, "body: "},
		{"an unknown task", e.in("t9999", "docs/plan.md", ""), http.StatusNotFound, "no task t9999"},
		{"a finished task", e.in("t1412", "docs/plan.md", ""), http.StatusConflict, "task t1412 is done"},
		{"a task with no session", e.in("t1411", "docs/plan.md", ""), http.StatusConflict, "task t1411 runs no session now: a workspace file is read from the running session's sandbox"},
		{"a file the workspace lacks", e.in(cardID, "docs/none.md", ""), http.StatusNotFound, "no file docs/none.md in the workspace"},
		{"a path outside the workspace", e.in(cardID, "/etc/hostname", ""), http.StatusForbidden, "/etc/hostname is outside the workspace"},
		{"a worker without the read", e.in(cardID, "old.png", ""), http.StatusConflict, "task t1410's session runs a worker without the workspace read: its next session has it"},
		{"a file of 100 MB", e.in(cardID, "docs/big.md", ""), http.StatusRequestEntityTooLarge,
			"digest: docs/big.md needs at least 409 parts, at most 19 fit one call: ask about a part of it, found with grep"},
		{"a size that is no number", e.in(cardID, "docs/odd.md", ""), http.StatusBadGateway, "the session's sandbox did not answer the size of docs/odd.md: try again shortly"},
		{"a file that grew past its size", e.in(cardID, "docs/grown.md", ""), http.StatusRequestEntityTooLarge, "digest: docs/grown.md grew while it was read: ask again"},
	} {
		code, body := e.digest(m, tc.in)
		if code != tc.status || !strings.HasPrefix(body, tc.want) || (tc.want != "body: " && body != tc.want) {
			t.Errorf("%s: %d %q, want %d %q", tc.name, code, body, tc.status, tc.want)
		}
	}
	if len(m.calls) != 0 {
		t.Fatalf("model calls = %q, want none", m.calls)
	}
}

// A pod with no address and a worker that fails are the sandbox not answering: one sentence that
// says to try again.
func TestADigestAnswersASandboxThatDoesNotAnswerAsTryAgainShortly(t *testing.T) {
	e := newU4Env(t)
	m := e.model(100_000, "x")
	want := "the session's sandbox did not answer the read of docs/plan.md: try again shortly"
	e.mu.Lock()
	e.workerStatus = http.StatusInternalServerError
	e.mu.Unlock()
	if code, body := e.digest(m, e.in(cardID, "docs/plan.md", "")); code != http.StatusBadGateway || body != want {
		t.Fatalf("worker down = %d %q, want %d %q", code, body, http.StatusBadGateway, want)
	}
	e.kube.Put("/api/v1/namespaces/"+stepNs+"/pods/"+stepPod, `{"status":{"phase":"Pending"}}`)
	if code, body := e.digest(m, e.in(cardID, "docs/plan.md", "")); code != http.StatusBadGateway || body != want {
		t.Fatalf("pod with no address = %d %q, want %d %q", code, body, http.StatusBadGateway, want)
	}
	if len(m.calls) != 0 {
		t.Fatalf("model calls = %q, want none", m.calls)
	}
}

// A call the gateway refused, a call that failed and a call that answered nothing each get their
// own sentence.
func TestADigestAnswersARefusedFailedOrEmptyCallInOneSentence(t *testing.T) {
	e := newU4Env(t)
	m := e.model(100_000, "an answer")
	ok := e.in(cardID, "docs/plan.md", "the cards")
	for _, tc := range []struct {
		name   string
		err    error
		status int
		want   string
	}{
		{"refused", &policy.Refusal{Decision: "refused_budget", Reason: "task t1410 has 0.000100 EUR left"}, http.StatusConflict,
			"the digest of docs/plan.md was refused (refused_budget): task t1410 has 0.000100 EUR left"},
		{"failed", errors.New("stream ended before [DONE]"), http.StatusBadGateway, "the small model did not answer on docs/plan.md: ask again shortly"},
		{"empty", factoryd.ErrAnsweredNothing, http.StatusBadGateway, "the small model answered nothing on docs/plan.md: ask again, or read the part you need"},
	} {
		m.err = tc.err
		if code, body := e.digest(m, ok); code != tc.status || body != tc.want {
			t.Errorf("%s = %d %q, want %d %q", tc.name, code, body, tc.status, tc.want)
		}
	}
}

// A call refused inside a provider freeze adds when the class thaws, what the session does meanwhile
// and the answer that ends the freeze sooner.
func TestADigestAnswersACallRefusedInAFreezeWithWhatEndsIt(t *testing.T) {
	e := newU4Env(t)
	m := e.model(100_000, "x")
	m.err = &policy.Refusal{Decision: "refused_provider_limit", Reason: "the provider's limit is reached.", Until: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	want := "the digest of docs/plan.md was refused (refused_provider_limit): the provider's limit is reached. The class is frozen until 2026-12-11T09:00:00Z" +
		": go on without it, as the card resumes by itself at the reset. An approver ends the freeze sooner with the answer \"Retry now\"" +
		" on the class's freeze card, or with a retry of a frozen card in the chat."
	if code, body := e.digest(m, e.in(cardID, "docs/plan.md", "")); code != http.StatusConflict || body != want {
		t.Fatalf("digest = %d %q, want %d %q", code, body, http.StatusConflict, want)
	}
}

// A gateway that cannot serve the window, one that serves none and one whose window leaves no room
// for the ask and the answer are refused apart, each with an action that helps, and no call is made.
func TestADigestRefusesAWindowThatCannotSizeAPart(t *testing.T) {
	e := newU4Env(t)
	in := e.in(cardID, "docs/plan.md", "")
	for _, tc := range []struct {
		name         string
		window, http int
		code         int
		want         string
	}{
		{"a gateway that fails", 0, http.StatusInternalServerError, http.StatusBadGateway, "digest: the small model's window could not be read for docs/plan.md: ask again shortly"},
		{"no window", -1, 0, http.StatusBadGateway, "digest: the gateway reports no window for the small model, so docs/plan.md cannot be sized: read it with grep"},
		{"a window of zero", 0, 0, http.StatusBadGateway, "digest: the gateway reports no window for the small model, so docs/plan.md cannot be sized: read it with grep"},
		{"a window too small", 2000, 0, http.StatusConflict, "digest: the small model's window of 2000 tokens leaves no room for your ask and its answer: shorten the ask, or read docs/plan.md with grep"},
	} {
		m := e.model(tc.window, "x")
		e.mu.Lock()
		e.windowStatus = tc.http
		e.mu.Unlock()
		if code, body := e.digest(m, in); code != tc.code || body != tc.want || len(m.calls) != 0 {
			t.Errorf("%s: %d %q, want %d %q with no call", tc.name, code, body, tc.code, tc.want)
		}
	}
	if len(e.workerIn) != 0 {
		t.Fatalf("worker saw %q, want no read", e.workerIn)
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

// A part the model refuses as past its window is halved and read again. Each halved part is cut
// after a newline in its second half, and the refused call counts as asked, not answered.
func TestADigestHalvesAPartTheModelRefusesAsTooLong(t *testing.T) {
	e := newU4Env(t)
	m := e.model(22_538, "")
	m.reply, m.refuseOnce = stepFacts, true
	code, body := e.digest(m, e.in(cardID, "docs/long.md", strings.Repeat("a", 299)+"?"))
	if code != http.StatusOK || body != `{"calls":11,"text":"docs/long.md: facts: FACT-first FACT-last"}` || len(m.calls) != 12 {
		t.Fatalf("digest = %d %s after %d asks", code, body, len(m.calls))
	}
	lines := strings.SplitAfter(stepLong(), "\n")
	if want := strings.Join(lines[:168], ""); !strings.HasSuffix(m.calls[0], "|"+want) {
		t.Errorf("the first ask is not the 168 lines")
	}
	if want := strings.Join(lines[:84], ""); !strings.HasSuffix(m.calls[1], "|"+want) {
		t.Errorf("the second ask is not the first 84 lines")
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

// The parts are counted as the cut makes them, before the first call and after a halving. A file
// whose parts each shrink to one line is refused before a call. A larger window makes longer parts.
// After a refusal and a halving, the remaining parts are refused after one call.
func TestADigestCountsThePartsItCutsBeforeItAsksAndAfterAHalving(t *testing.T) {
	const want = "digest: docs/wide.md needs at least 20 parts, at most 19 fit one call: ask about a part of it, found with grep"
	for _, tc := range []struct{ window, asked int }{{22_538, 0}, {23_538, 1}} {
		t.Run(fmt.Sprintf("window %d", tc.window), func(t *testing.T) {
			e := newU4Env(t)
			m := e.model(tc.window, "x")
			m.refuseOnce = true
			code, body := e.digest(m, e.in(cardID, "docs/wide.md", ""))
			if code != http.StatusRequestEntityTooLarge || body != want || len(m.calls) != tc.asked {
				t.Errorf("%d %q after %d calls, want %d %q after %d", code, body, len(m.calls), http.StatusRequestEntityTooLarge, want, tc.asked)
			}
		})
	}
}

// A file that fits one call is read in one.
func TestADigestReadsAShortFileInOneCall(t *testing.T) {
	e := newU4Env(t)
	m := e.model(22_538, "short")
	code, body := e.digest(m, e.in(cardID, "docs/plan.md", ""))
	if code != http.StatusOK || body != `{"calls":1,"text":"docs/plan.md: short"}` || len(m.calls) != 1 {
		t.Fatalf("digest = %d %s, calls %d", code, body, len(m.calls))
	}
}

// A part with no rune start in its bound is cut at the bound, never at zero: a file of bytes that
// start no rune is read in parts of exactly the bound, and the last part is what is left.
func TestADigestCutsAPartWithNoRuneStartAtItsBound(t *testing.T) {
	e := newU4Env(t)
	// window 18,500 less its 370 margin, 7 tokens of the 20-byte default ask and 2 x 8,192 of answer is 1,739 tokens, 5,217 bytes
	const bound = 5217
	e.files["docs/bin.md"] = strings.Repeat("\x80", 2*bound+100)
	m := e.model(18_500, "x")
	code, body := e.digest(m, e.in(cardID, "docs/bin.md", ""))
	if code != http.StatusOK || body != `{"calls":3,"text":"docs/bin.md: x"}` {
		t.Fatalf("digest = %d %s", code, body)
	}
	const so = "The digest so far:\nx\n\nThe next lines:\n"
	for i, want := range []int{bound, len(so) + bound, len(so) + 100} {
		if got := len(m.calls[i]) - len(fmt.Sprintf("%s||%s|", cardID, "Summarise this file.")); got != want {
			t.Errorf("call %d holds %d bytes of text, want %d", i+1, got, want)
		}
	}
}
