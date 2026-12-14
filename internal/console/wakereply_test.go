package console

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A wake turn that ends in text opens a case. The first read runs on big;
// an ask goes to a second read on premium, and that read's ask is the row
// the human sees. One read for each step.
func TestAWakeReplyIsReadOnBigThenOnPremium(t *testing.T) {
	r, chat, g := newChatRig(t)
	const caseID = 9
	g.lenient = true
	var mu sync.Mutex
	var reads, opened int
	var outcomes []string
	r.c.cfg.OpenWakeReply = func(_ context.Context, _, key, text string) (int64, error) {
		mu.Lock()
		defer mu.Unlock()
		opened++
		reads = 1
		return caseID, nil
	}
	r.c.cfg.CaseByID = func(_ context.Context, id int64) (factoryd.Case, error) {
		return factoryd.Case{ID: id, Kind: factoryd.CaseWakeReply, Problem: "The pin looks stale."}, nil
	}
	r.c.cfg.WakeReplyRead = func(context.Context, int64) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return reads, nil
	}
	r.c.cfg.WakeReplyFirstRead = func(context.Context, int64) (factoryd.CaseStep, error) {
		return factoryd.CaseStep{Decision: factoryd.ReplyAsk, Found: "unsure"}, nil
	}
	r.c.cfg.ReadWakeReply = func(_ context.Context, _ int64, outcome, _ string, _ map[string]any) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		outcomes = append(outcomes, outcome)
		if reads == 1 && (outcome == factoryd.ReplyAsk || outcome == factoryd.ReplyTell) {
			reads = 2
			return true, nil
		}
		reads = 0
		return false, nil
	}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	const read = `{"case_id":9,"outcome":"ask","text":"Pin the module?","choices":["Pin it","Leave it"]}`
	g.replies = [][]string{
		{say("The pin looks stale.")},
		{call(1, "read_reply", read)},
		{call(2, "read_reply", read)},
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.WakeCard, "The card moved.", nil); err != nil {
		t.Fatal(err)
	}
	if !waitFor(t, 5*time.Second, func() bool {
		rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 20)
		return len(rows) > 0 && rows[len(rows)-1].Kind == factoryd.MessageAsk
	}) {
		rows, _ := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 20)
		t.Fatalf("no ask row came; rows %+v", rows)
	}
	var models []any
	for _, c := range g.calls() {
		models = append(models, c["model"])
	}
	equal(t, "the models of the three turns", models, []any{policy.Big, policy.Big, policy.Premium})
	equal(t, "the case opens once", opened, 1)
	equal(t, "the outcomes of the two reads", outcomes, []string{factoryd.ReplyAsk, factoryd.ReplyAsk})
}

// A timer wake's reply opens no case, be it plain text or an ask row: the
// text stays in the thread, and no turn reads it or sets the next timer.
// A case's own turn ends in text without a second case.
func TestAWakeReplyOpensNoCaseFromATimerWakeOrACaseWake(t *testing.T) {
	const asked = `{"ask":"Keep the file or move the line?","choices":["keep the file","move the line"]}`
	for _, c := range []struct {
		name, birth, kind, text string
		replies                 [][]string
	}{
		{"a timer wake's plain text", factoryd.WakeTimer, "", "Nothing to do.", [][]string{{say("Nothing to do.")}}},
		// the first call of a tool hands out its skill and runs nothing
		{"a timer wake's ask row", factoryd.WakeTimer, factoryd.MessageAsk, "Keep the file or move the line?", [][]string{{call(1, "ask", asked)}, {call(2, "ask", asked)}}},
		{"a case wake's plain text", kernel.EventCaseClimbed, "", "All read.", [][]string{{say("All read.")}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, chat, g := newChatRig(t)
			var opened int
			r.c.cfg.OpenWakeReply = func(context.Context, string, string, string) (int64, error) {
				opened++
				return 0, nil
			}
			conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			g.replies = c.replies
			if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, c.birth, "The wake's note.", nil); err != nil {
				t.Fatal(err)
			}
			rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 20)
			if err != nil {
				t.Fatal(err)
			}
			last := rows[len(rows)-1]
			if last.Role != "assistant" || last.Kind != c.kind || last.Content != c.text {
				t.Fatalf("the wake's last row = %+v", rows)
			}
			equal(t, "the cases the reply opened", opened, 0)
		})
	}
}
