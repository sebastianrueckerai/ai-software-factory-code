package digest_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestTheBoardDigestNamesAQueuedCardWithoutAnIssue(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardCard("t-noissue", 0, "queued", "", 0, nil)
	b := g.boardDigestOf()
	if want := []factoryd.BoardDigestQueued{{Issue: 0, TaskID: "t-noissue", Reason: "no issue"}}; !slices.Equal(b.Queue, want) || len(b.Cards) != 0 {
		t.Fatalf("Queue = %+v, Cards = %+v; want %+v and no card", b.Queue, b.Cards, want)
	}
	if got, want := b.Render(), "queue:\n#0 t-noissue  no issue\n"; !strings.Contains(got, want) {
		t.Fatalf("Render =\n%s\nwant it to hold\n%s", got, want)
	}
}

// The queue reads what admit stored, each card's reason and how long it has held, and works out
// none of its own. A card admit never refused is next or has no issue, and an age under a
// minute shows none.
func TestTheBoardDigestReadsTheStoredQueueReason(t *testing.T) {
	g := newU5Board(t, func(p *policy.ProjectConfig) { p.Budget = &policy.ProjectBudget{MonthEUR: 10} })
	g.boardCard("t9", 9, "running", factoryd.GateSession, 0, nil)
	g.boardCard("t1500", 1500, "queued", factoryd.GateIntake, 1, nil)
	g.boardQueued("t1500", "project month cap", 2*time.Hour)
	g.boardCard("t1501", 1501, "queued", factoryd.GateIntake, 2, nil)
	g.boardQueued("t1501", "work bound 3 of 3", 90*time.Minute+40*time.Second)
	g.boardCard("t1502", 1502, "queued", factoryd.GateIntake, 3, nil)
	g.boardCard("t-noissue", 0, "queued", "", 4, nil)
	g.boardCard("t1503", 1503, "queued", factoryd.GateIntake, 5, nil)
	g.boardQueued("t1503", "waits on #9", 40*time.Second)
	g.depends("t1500", "t9")
	g.boardLedger("t9", time.Second, 4)
	b := g.boardDigestOf()
	want := []factoryd.BoardDigestQueued{{Issue: 1500, TaskID: "t1500", Reason: "project month cap", Age: 2 * time.Hour},
		{Issue: 1501, TaskID: "t1501", Reason: "work bound 3 of 3", Age: 90*time.Minute + 40*time.Second},
		{Issue: 1502, TaskID: "t1502", Reason: "next"}, {TaskID: "t-noissue", Reason: "no issue"},
		{Issue: 1503, TaskID: "t1503", Reason: "waits on #9", Age: 40 * time.Second}}
	if len(b.Queue) != len(want) {
		t.Fatalf("Queue = %+v, want %+v", b.Queue, want)
	}
	for i, w := range want {
		got := b.Queue[i]
		// the age runs on from the stored time to the digest's real clock
		if age := got.Age - w.Age; age < 0 || age > 10*time.Second {
			t.Errorf("queue entry %d holds for %v, want %v and the seconds the test took", i, got.Age, w.Age)
		}
		got.Age = w.Age
		if got != w {
			t.Errorf("queue entry %d = %+v, want %+v", i, got, w)
		}
	}
	if got, want := b.Render(), "queue:\n"+
		"#1500  project month cap for 2h\n"+
		"#1501  work bound 3 of 3 for 1h30m\n"+
		"#1502  next\n"+
		"#0 t-noissue  no issue\n"+
		"#1503  waits on #9\n"+
		"caps:\n"+
		"month 4.00 of 600.00 EUR · day 4.00 of 150.00 EUR · project 4.00 of 10.00 EUR\n"; !strings.HasSuffix(got, want) {
		t.Fatalf("Render =\n%s\nwant it to end\n%s", got, want)
	}
}
