package console

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, factoryd.WakeTimer, "The timer fired.", nil); err != nil {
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
