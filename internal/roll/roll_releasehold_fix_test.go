package roll_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	r.fix("t-fix", factoryd.SourceAlert, 40, rkAt(10, 45))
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

	r.fix("t-fix2", factoryd.SourceMainFix, 41, rkAt(11, 10))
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
	r.fix("t-revert", factoryd.SourceRevert, 39, rkAt(11, 20))
	r.at(11, 25)
	r.pass()
	if n := len(r.asks(rkDemo)); n != 1 {
		t.Fatalf("asks %d, want nothing new for no new fix and for a revert", n)
	}

	card, _ := r.card(rkDemo)
	r.closeCard(card.ID, rkAt(11, 30))
	r.fix("t-fix3", factoryd.SourceChainRepair, 42, rkAt(11, 40))
	r.fix("t-fix4", factoryd.SourceAlert, 44, rkAt(11, 41))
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
	r.fix("t-fix5", factoryd.SourceAlert, 49, rkAt(11, 50))
	r.fix("t-fix6", factoryd.SourceMainFix, 50, rkAt(11, 51))
	r.at(11, 55)
	r.pass()
	if _, comments := r.issueState(rkDemo, n); len(comments) == 0 || comments[len(comments)-1] != "Fixes #49 and #50 merged too and wait for production." {
		t.Errorf("comments %q, want the new fixes said on issue #%d", comments, n)
	}
}

// A standing ask's note that Forgejo refuses for good keeps the ask's time.
// There is no retry each minute, and the refusal is logged once.
func TestARefusedNoteKeepsTheAsksTime(t *testing.T) {
	r := newRkRig(t)
	r.demoPlan()
	if _, err := r.s.PutReleaseHold(context.Background(), rkDemo, rkAt(10, 0), time.Time{}, time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r.fix("t-fix", factoryd.SourceAlert, 40, rkAt(10, 45))
	r.pass()
	n := r.face(rkDemo)
	r.fix("t-fix2", factoryd.SourceAlert, 41, rkAt(11, 10))
	note := fmt.Sprintf("POST /api/v1/repos/%s/issues/%d/comments", rkDemo, n)
	r.refuse(note, http.StatusUnprocessableEntity)
	r.at(11, 15)
	r.pass()
	if got := r.row(rkDemo).AskedAt; !got.Equal(rkAt(11, 15)) {
		t.Errorf("AskedAt %v, want 11:15 kept", got)
	}
	if !strings.Contains(r.logs.String(), "release keeper: sf/demo-app: Forgejo refused the standing ask's note for good: ") {
		t.Errorf("log %q, want the refusal said", r.logs.String())
	}
	r.at(11, 16)
	r.pass()
	if got := len(r.asks(rkDemo)); got != 1 {
		t.Errorf("asks %d at 11:16, want the one", got)
	}
	posts := 0
	for _, c := range r.f.Calls("POST") {
		if strings.Contains(c, fmt.Sprintf("/issues/%d/comments", n)) {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("%d note posts, want the one refused, not retried", posts)
	}
}
