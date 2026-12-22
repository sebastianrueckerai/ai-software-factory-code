package messenger_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A wake turn's reply opens one case; a first read that would reach the
// human is read once more, on premium, and the second read ends the case
// whatever it found, so a reply never climbs twice. A read of a case with
// no read in progress is refused, and a project whose judgment budget is
// spent opens no read.
func TestAWakeReplyIsReadOnceMoreOnlyWhenItWouldReachTheHuman(t *testing.T) {
	s, ctx := factorydtest.Store(t, "messenger"), context.Background()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"wake-proj": {Repository: "sf/wake"}}
	v := policy.Version{ID: 7, Commit: "c7", Tree: tree}
	r, err := factoryd.NewRunner(factorydtest.Config(func() policy.Version { return v }), s, nil, nil, nil, nil, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(r.WaitRungs)
	chat, err := s.EnsureChatTask(ctx, "wake-proj", "sf/wake", 10, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	reads := func(id int64, want int) {
		t.Helper()
		if n, err := r.WakeReplyRead(ctx, id); err != nil || n != want {
			t.Fatalf("the read in progress on case %d = %d, %v; want %d", id, n, err, want)
		}
	}
	read := func(id int64, outcome string, wantSecond bool) {
		t.Helper()
		if second, err := r.ReadWakeReply(ctx, id, outcome, "the reply asks for a decision", nil); err != nil || second != wantSecond {
			t.Fatalf("read case %d as %s = %v, %v; want %v", id, outcome, second, err, wantSecond)
		}
	}
	resolved := func(id int64) {
		t.Helper()
		if c, err := s.CaseByID(ctx, id); err != nil || c.Status != cases.CaseResolved {
			t.Fatalf("case %d = %s, %v; want resolved", id, c.Status, err)
		}
	}

	asked, err := r.OpenWakeReply(ctx, chat.ID, "7", "Shall I split the card?")
	if err != nil || asked == 0 {
		t.Fatalf("open the reply's case = %d, %v", asked, err)
	}
	if again, err := r.OpenWakeReply(ctx, chat.ID, "7", "Shall I split the card?"); err != nil || again != 0 {
		t.Fatalf("the same reply opened again = %d, %v; want 0", again, err)
	}
	reads(asked, 1)
	open := func(want ...int64) {
		t.Helper()
		got, err := r.OpenWakeReads(ctx, s)
		if err != nil || len(got) != len(want) || (len(want) > 0 && got[0].ID != want[0]) {
			t.Fatalf("OpenWakeReads = %+v, %v; want cases %v", got, err, want)
		}
	}
	open(asked)
	read(asked, factoryd.ReplyAsk, true)
	open(asked)
	reads(asked, 2)
	read(asked, factoryd.ReplyAsk, false)
	reads(asked, 0)
	open()
	resolved(asked)
	if _, err := r.ReadWakeReply(ctx, asked, factoryd.ReplyAsk, "again", nil); err == nil {
		t.Fatal("a read of a case with no read in progress was taken")
	}

	handled, err := r.OpenWakeReply(ctx, chat.ID, "8", "Done: the card is split.")
	if err != nil || handled == 0 {
		t.Fatalf("open the second reply's case = %d, %v", handled, err)
	}
	read(handled, factoryd.ReplyHandled, false)
	resolved(handled)

	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET spent_eur = budget_eur WHERE id = $1`, chat.ID); err != nil {
		t.Fatal(err)
	}
	if id, err := r.OpenWakeReply(ctx, chat.ID, "9", "Shall I merge?"); err != nil || id != 0 {
		t.Fatalf("a reply on a spent judgment budget = %d, %v; want 0", id, err)
	}
	cases, err := s.OpenCasesOf(ctx, chat.ID)
	if err != nil || len(cases) != 0 {
		t.Fatalf("open cases = %+v, %v; want none: the spent budget's case is withdrawn", cases, err)
	}
}
