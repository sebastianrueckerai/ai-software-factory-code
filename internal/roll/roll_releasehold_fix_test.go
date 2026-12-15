package roll_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A fix that merged into a hold asks at once, naming the fix. A standing ask
// that waits for its face has no issue to say a later fix on; once it has
// one, each new fix is said there. A revert is no fix.
func TestAFixMergedIntoAHoldAsksAtOnce(t *testing.T) {
	r := newRkRig(t)
	r.demoPlan()
	r.pass()
	if got := r.asks(rkDemo); len(got) != 0 {
		t.Fatalf("asks %+v an hour into the hold, want none", got)
	}
	r.fix("t-fix", kernel.SourceAlert, 40, rkAt(10, 45))
	r.pass()
	asks := r.asks(rkDemo)
	if len(asks) != 1 {
		t.Fatalf("asks %+v, want the fix's ask at once", asks)
	}
	if title := asks[0].Detail["ask"]; title != rkHoldTitle {
		t.Errorf("title %q", title)
	}
	if _, q := r.card(rkDemo); q.Why != rkWhy || !strings.Contains(q.Info, "plan #12 is open on main. Fix #40 merged, but production is held. #40 fixes an alert. "+rkSince) {
		t.Errorf("why %q, info %q", q.Why, q.Info)
	}

	r.fix("t-fix2", kernel.SourceMainFix, 41, rkAt(11, 10))
	r.at(11, 15)
	r.pass()
	if n := len(r.asks(rkDemo)); n != 1 {
		t.Fatalf("asks %d, want the one ask and nothing said: it has no issue yet", n)
	}
	if got := r.row(rkDemo).AskedAt; !got.Equal(rkAt(11, 15)) {
		t.Errorf("AskedAt %v, want 11:15", got)
	}

	r.at(11, 16)
	r.pass()
	r.fix("t-revert", kernel.SourceRevert, 39, rkAt(11, 20))
	r.at(11, 25)
	r.pass()
	if n := len(r.asks(rkDemo)); n != 1 {
		t.Fatalf("asks %d, want nothing new for no new fix and for a revert", n)
	}

	card, _ := r.card(rkDemo)
	r.closeCard(card.ID, rkAt(11, 30))
	r.fix("t-fix3", kernel.SourceChainRepair, 42, rkAt(11, 40))
	r.fix("t-fix4", kernel.SourceAlert, 44, rkAt(11, 41))
	r.at(11, 45)
	r.pass()
	asks = r.asks(rkDemo)
	if len(asks) != 2 {
		t.Fatalf("asks %+v, want a second ask", asks)
	}
	if title := asks[1].Detail["ask"]; title != rkHoldTitle {
		t.Errorf("title %q", title)
	}
	if _, q := r.card(rkDemo); q.Why != rkWhy ||
		!strings.Contains(q.Info, "plan #12 is open on main. Fixes #42 and #44 merged, but production is held. #42 fixes a red main. #44 fixes an alert. "+rkSince) {
		t.Errorf("why %q, info %q", q.Why, q.Info)
	}

	n := r.face(rkDemo)
	r.fix("t-fix5", kernel.SourceAlert, 49, rkAt(11, 50))
	r.fix("t-fix6", kernel.SourceMainFix, 50, rkAt(11, 51))
	r.at(11, 55)
	r.pass()
	if _, comments := r.issueState(rkDemo, n); len(comments) == 0 || comments[len(comments)-1] != "Fixes #49 and #50 merged too and wait for production." {
		t.Errorf("comments %q, want the new fixes said on issue #%d", comments, n)
	}
}
