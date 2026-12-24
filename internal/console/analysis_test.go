package console

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
)

// attach_analysis records what the wake turn found inside the card's open ask. It refuses a found
// out of its bounds with the length it holds, and an ask
// already settled, naming its kind, state and actor, and a card with no ask row, naming how to file one.
func TestAttachAnalysisTool(t *testing.T) {
	r, _, _ := newChatRig(t)
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	tool, ok := r.c.chatTool("attach_analysis")
	if !ok {
		t.Fatal("no attach_analysis tool among the chat's tools")
	}
	_, _, err := trn.runWrite(tool, toolInput{TaskID: "13", Found: "The replica adds 12 ms of lag."})
	equal(t, "without the factory's seam", err.Error(), "this factory records no analysis in its asks")
	type filed struct {
		task, found, recommendation string
		e                           kernel.Event
	}
	var calls []filed
	r.c.cfg.AttachAnalysis = func(_ context.Context, taskID, found, recommendation string, e kernel.Event) error {
		calls = append(calls, filed{taskID, found, recommendation, e})
		return nil
	}
	for _, tc := range []struct {
		in   toolInput
		want string
	}{
		{toolInput{TaskID: "13", Recommendation: "Keep one replica"}, "found: what you learned about the ask, 1 to 2000 characters; yours has 0"},
		{toolInput{TaskID: "13", Found: strings.Repeat("x", 2001)}, "found: what you learned about the ask, 1 to 2000 characters; yours has 2001"},
		{toolInput{TaskID: "13", Found: "found", Recommendation: strings.Repeat("y", 2001)}, "`recommendation`: 0 to 2000 characters, empty to suggest none"},
	} {
		_, _, err := trn.runWrite(tool, tc.in)
		var no *refusal
		if !errors.As(err, &no) || no.status != http.StatusBadRequest || no.msg != tc.want {
			t.Fatalf("the malformed call %+v = %v, want 400 %q", tc.in, err, tc.want)
		}
	}
	note, _, err := func() (string, *inverse, error) {
		in := toolInput{TaskID: "13", Found: "The replica adds 12 ms of lag.", Recommendation: "Keep one replica"}
		if err := trn.byTaskID(&in); err != nil {
			t.Fatal(err)
		}
		return trn.runWrite(tool, in)
	}()
	equal(t, "the tool's answer", []any{note, err},
		[]any{"Recorded the analysis on the card #13; the humans read it beside its ask there.", error(nil)})
	equal(t, "what it filed", calls, []filed{{"t-e", "The replica adds 12 ms of lag.", "Keep one replica",
		kernel.Event{Repository: "sf/code", Actor: "sebastian", Via: kernel.ViaChat}}})
	for _, tc := range []struct {
		err    error
		status int
		want   string
	}{
		{&messenger.AskSettledError{Word: "answered", By: "sebastian"}, http.StatusConflict,
			"The question of #13 is answered by sebastian. A settled ask is done. `escalate` files a new one when you need a human."},
		{&messenger.AskSettledError{Word: "moved on"}, http.StatusConflict,
			"The question of #13 is moved on. A settled ask is done. `escalate` files a new one when you need a human."},
		{messenger.ErrNoAsk, http.StatusNotFound,
			"Card #13 asks nothing in the chat. `escalate` files an ask when you need a human."},
		{&messenger.AskUnshownError{}, http.StatusConflict,
			"The question of #13 holds no open ask, so no card shows an analysis of it. Tell the human in the chat, or `escalate` when a human must decide."},
		{errors.New("the store is down"), http.StatusBadGateway,
			"The analysis could not be recorded: the store is down. Attach the analysis again."},
	} {
		err := tc.err
		r.c.cfg.AttachAnalysis = func(context.Context, string, string, string, kernel.Event) error { return err }
		in := toolInput{TaskID: "t-e", Found: "found"}
		_, _, got := trn.runWrite(tool, in)
		var no *refusal
		if !errors.As(got, &no) || no.status != tc.status || no.msg != tc.want {
			t.Fatalf("the refusal = %v, want %d %q", got, tc.status, tc.want)
		}
	}
}
