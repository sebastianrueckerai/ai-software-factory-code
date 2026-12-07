package pg

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A wake reply's case opens once for its row, its first read is a rung 2
// step, an ask goes to a second read, and the second read's end resolves
// the case. A read that ends with nothing resolves it at the first.
func TestAWakeReplyCaseHasOneReadOnEachStep(t *testing.T) {
	g, _, _ := rungTwoRig(t, policy.JudgmentAlways)
	ctx := t.Context()
	p := g.r.PgCfg().Policy().Projects["demo-app"]
	chat, err := g.s.EnsureChatTask(ctx, "demo-app", p.Repository, 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	id, err := g.r.OpenWakeReply(ctx, chat.ID, "41", "The pin looks stale.")
	if err != nil || id == 0 {
		t.Fatalf("OpenWakeReply = %d, %v; want a case", id, err)
	}
	if again, err := g.r.OpenWakeReply(ctx, chat.ID, "41", "The pin looks stale."); err != nil || again != 0 {
		t.Fatalf("a second open for the same row = %d, %v; want none", again, err)
	}
	if c := caseByID(t, g.s, id); c.Kind != CaseWakeReply || c.Status != CaseOpen || c.Problem != "The pin looks stale." {
		t.Fatalf("case = %+v, want an open wake reply with the text", c)
	}
	if n, err := g.r.WakeReplyRead(ctx, id); err != nil || n != 1 {
		t.Fatalf("read = %d, %v; want the first", n, err)
	}
	second, err := g.r.ReadWakeReply(ctx, id, ReplyAsk, "Pin the module?", map[string]any{"choices": []string{"Pin it", "Leave it"}})
	if err != nil || !second {
		t.Fatalf("the first read's ask = %v, %v; want a second read", second, err)
	}
	if n, _ := g.r.WakeReplyRead(ctx, id); n != 2 {
		t.Fatalf("read = %d, want the second", n)
	}
	first, err := g.r.WakeReplyFirstRead(ctx, id)
	if err != nil || first.Decision != ReplyAsk || first.Found != "Pin the module?" {
		t.Fatalf("first read = %+v, %v; want its ask", first, err)
	}
	if second, err := g.r.ReadWakeReply(ctx, id, ReplyTell, "Pin it.", nil); err != nil || second {
		t.Fatalf("the second read's tell = %v, %v; want the end", second, err)
	}
	if c := caseByID(t, g.s, id); c.Status != CaseResolved {
		t.Fatalf("case status %s, want resolved after two reads", c.Status)
	}
	if n := len(g.stepsOfRung(t, id, 2)); n != 2 {
		t.Fatalf("%d reads, want one on each step", n)
	}

	next, err := g.r.OpenWakeReply(ctx, chat.ID, "42", "All quiet.")
	if err != nil || next == 0 {
		t.Fatal(err)
	}
	if second, err := g.r.ReadWakeReply(ctx, next, ReplyNothing, "nothing to do", nil); err != nil || second {
		t.Fatalf("a nothing at the first read = %v, %v; want the end", second, err)
	}
	if c := caseByID(t, g.s, next); c.Status != CaseResolved || len(g.stepsOfRung(t, next, 2)) != 1 {
		t.Fatalf("case %+v, want resolved after one read", c)
	}
}

// A read that answers nothing leaves the case to the climb, which
// withdraws it: the reply's text stands in the human's thread either way,
// and a case nobody answered must not wait there.
func TestAWakeReplyNoReaderAnsweredIsWithdrawn(t *testing.T) {
	g, _, _ := rungTwoRig(t, policy.JudgmentAlways)
	ctx := t.Context()
	p := g.r.PgCfg().Policy().Projects["demo-app"]
	chat, err := g.s.EnsureChatTask(ctx, "demo-app", p.Repository, 11, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	id, err := g.r.OpenWakeReply(ctx, chat.ID, "43", "The nightly ran long.")
	if err != nil || id == 0 {
		t.Fatalf("OpenWakeReply = %d, %v; want a case", id, err)
	}
	c := caseByID(t, g.s, id)
	if _, err := g.r.Climb(ctx, chat, c, CaseFacts{}, 2, "the read's step expired"); err != nil {
		t.Fatalf("Climb: %v", err)
	}
	if got := caseByID(t, g.s, id); got.Status != CaseWithdrawn {
		t.Fatalf("case status %s, want it withdrawn when no reader answered", got.Status)
	}
}
