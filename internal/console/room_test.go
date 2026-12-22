package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// aheadRig is roomRig with running #32 ahead of time, as give_room's test
// holds it: 3 sessions in 42 minutes for 3.60 EUR of 6.00, with 1 session
// and 40 minutes raised before, under its own spend limit of 10.00. The
// console reads the card's room facts from the real runner on the card as
// the store holds it. By hand: a session's worth is 14 minutes and 1.20
// EUR from its 3 sessions, starts left 4 - 3 = 1, time left 60 - 42 = 18
// minutes, money left 6.00 - 3.60 - 0.40 = 2.00 EUR, so the room now is
// min(1, 1, 1) = 1; the project, which sets no month cap of its own, has
// the factory's 50.00 EUR month, nothing spent.
func aheadRig(t *testing.T) (*rig, *realAct) {
	t.Helper()
	r, ra, _ := roomRig(t, policy.AutonomyManual, roomCard{task: kernel.Task{ID: "t-run", Status: "running", IssueNumber: 32, BudgetEUR: 6, SpentEUR: 3.6,
		CeilingEUR: 10, Usage: kernel.TaskUsage{RaisedSessions: 1, RaisedTime: 40 * time.Minute}}, attempts: 3, agentTime: 42 * time.Minute})
	r.c.cfg.RoomFacts = storedRoomFacts(ra)
	return r, ra
}

// storedRoomFacts are the real runner's room facts of a card as the store
// holds it, as the console reads its cards from the store.
func storedRoomFacts(ra *realAct) func(context.Context, kernel.Task) (cases.CaseFacts, error) {
	return func(ctx context.Context, t kernel.Task) (cases.CaseFacts, error) {
		k, _, err := ra.pg.Task(ctx, t.ID)
		if err != nil {
			return cases.CaseFacts{}, err
		}
		return ra.runner.RoomFacts(ctx, k)
	}
}

// readout is the room readout of card id for the count and the tick the
// press form posts, the tick as the human set it, asked by the form whose
// ids start with "f-t", and the guard it shows by name.
func readout(t *testing.T, r *rig, ck *http.Cookie, id, sessions, money string) (string, url.Values) {
	t.Helper()
	q := url.Values{"at": {"f-t"}, "extend.sessions": {sessions}, "extend.money_touched": {"yes"}}
	if money != "" {
		q.Set("extend.money", money)
	}
	return readoutOn(t, r, ck, id, q)
}

// readoutOn is the room readout of card id for query q, and the guard it
// shows by name.
func readoutOn(t *testing.T, r *rig, ck *http.Cookie, id string, q url.Values) (string, url.Values) {
	t.Helper()
	sessions := q.Get("extend.sessions")
	rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/"+id+"/room?"+q.Encode(), nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the readout of %s at %s = %d: %s", id, sessions, rec.Code, rec.Body)
	}
	guard := url.Values{}
	for _, m := range guardInput.FindAllStringSubmatch(rec.Body.String(), -1) {
		guard.Set(m[1], m[2])
	}
	return rec.Body.String(), guard
}

var guardInput = regexp.MustCompile(`<input type="hidden" name="(extend\.shown_[a-z_]+)" value="([^"]*)">`)

// pressRoom posts the room of sessions with its money and guard on card
// id, as the opened card's form sends it.
func pressRoom(t *testing.T, r *rig, ck *http.Cookie, csrf, id, sessions string, guard url.Values) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"csrf": {csrf}, "action": {cases.ActExtend}, "extend.sessions": {sessions}, "extend.money": {"yes"}}
	for k, v := range guard {
		form[k] = v
	}
	return r.do(post("/tasks/"+id+"/resolve", form), ck)
}

// A press that posts the readout's guard writes exactly the raises it showed:
// the starts, the minutes and the money, added to what the card already holds.
func TestThePressAppliesWhatTheReadoutShowed(t *testing.T) {
	r, ra := aheadRig(t)
	ck, s := r.loggedIn(t)
	_, guard := readout(t, r, ck, "t-run", "2", "yes")
	if rec := pressRoom(t, r, ck, s.csrf, "t-run", "2", guard); rec.Code != http.StatusSeeOther {
		t.Fatalf("the press = %d: %s", rec.Code, rec.Body)
	}
	card := ra.stored(t, "t-run")
	if card.Usage.RaisedSessions != 3 || card.Usage.RaisedTime != 64*time.Minute || kernel.Cents(card.BudgetEUR) != 760 || kernel.Cents(card.CeilingEUR) != 1000 {
		t.Fatalf("#32 after the press: %d raised sessions, %s raised time, %.2f EUR under %.2f; want 3, 1h4m, 7.60 under 10.00",
			card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR, card.CeilingEUR)
	}
}

// The readout says apart what the count is worth and what it adds to the
// card's limits, and a press of another count than the readout's gives
// that count: the guard is the room the card left, which every count's
// raises follow from. By hand, 3 sessions' worth: the room now is 1, so
// the target is 4, 3 more starts, 4 x 14 - 18 = 38 minutes and
// 4 x 1.20 - 2.00 = 2.80 EUR, under the spend limit of 10.00.
func TestAPressOfAnotherCountThanTheReadoutsGivesThatCount(t *testing.T) {
	r, ra := aheadRig(t)
	ck, s := r.loggedIn(t)
	body, guard := readout(t, r, ck, "t-run", "2", "yes")
	if want := "2 sessions&#39; worth is about 28 minutes and 2.40 EUR. With 18 min and 2.00 EUR left, it adds 24 min and 1.60 EUR to the card&#39;s limits."; !strings.Contains(body, want) {
		t.Fatalf("the readout %s, want it to say %q", body, want)
	}
	if rec := pressRoom(t, r, ck, s.csrf, "t-run", "3", guard); rec.Code != http.StatusSeeOther {
		t.Fatalf("the press of 3 on the readout of 2 = %d: %s", rec.Code, rec.Body)
	}
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 4 || card.Usage.RaisedTime != 78*time.Minute || kernel.Cents(card.BudgetEUR) != 880 || kernel.Cents(card.CeilingEUR) != 1000 {
		t.Fatalf("#32 after the press: %d raised sessions, %s raised time, %.2f EUR under %.2f; want 4, 1h18m, 8.80 under 10.00",
			card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR, card.CeilingEUR)
	}
}

// When the card's agent time moves between the readout and the press, the press is
// refused with the new figures, changes nothing and asks the readout to read
// again. The readout then guards the new figures, and a second press gives them.
func TestAPressAfterTheCardRanOnIsRefused(t *testing.T) {
	r, ra := aheadRig(t)
	ck, s := r.loggedIn(t)
	_, guard := readout(t, r, ck, "t-run", "2", "yes")
	if _, err := ra.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET agent_time_ns = $2 WHERE id = $1`, "t-run", int64(46*time.Minute)); err != nil {
		t.Fatal(err)
	}
	rec := pressRoom(t, r, ck, s.csrf, "t-run", "2", guard)
	const want = "The room changed since this opened: 2 sessions' worth now add 17 min and 0.40 EUR. It may also start 1 more session. Press again to give them."
	if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want || rec.Header().Get("HX-Trigger") != "room-refused" {
		t.Fatalf("the press after the card ran on = %d %q, trigger %q; want 409 with %q and the readout asked to read again",
			rec.Code, rec.Body, rec.Header().Get("HX-Trigger"), want)
	}
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 1 || card.Usage.RaisedTime != 40*time.Minute || kernel.Cents(card.BudgetEUR) != 600 {
		t.Fatalf("the refused press changed #32: %d raised sessions, %s raised time, %.2f EUR", card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
	_, guard = readout(t, r, ck, "t-run", "2", "yes")
	if want := (url.Values{"extend.shown_starts_left": {"1"}, "extend.shown_time_left_s": {"840"}, "extend.shown_money_left": {"2.00"}, "extend.shown_ceiling": {"10.00"}}); guard.Encode() != want.Encode() {
		t.Fatalf("the readout after the card ran on guards %v, want %v", guard, want)
	}
	if rec := pressRoom(t, r, ck, s.csrf, "t-run", "2", guard); rec.Code != http.StatusSeeOther {
		t.Fatalf("the second press = %d: %s", rec.Code, rec.Body)
	}
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 2 || card.Usage.RaisedTime != 57*time.Minute || kernel.Cents(card.BudgetEUR) != 640 {
		t.Fatalf("#32 after the second press: %d raised sessions, %s raised time, %.2f EUR; want 2, 57m and 6.40", card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
}

// Two humans pressing one readout's room at once on a card that waits on no ask
// give once. Act takes the card's presses one at a time, so the second reads the
// room the first gave and is refused.
func TestTwoPressesAtOnceGiveOnce(t *testing.T) {
	r, ra := aheadRig(t)
	ck, s := r.loggedIn(t)
	_, guard := readout(t, r, ck, "t-run", "2", "yes")
	start, codes := make(chan struct{}), make(chan int, 2)
	for range 2 {
		go func() {
			<-start
			codes <- pressRoom(t, r, ck, s.csrf, "t-run", "2", guard).Code
		}()
	}
	close(start)
	got := []int{<-codes, <-codes}
	slices.Sort(got)
	if !slices.Equal(got, []int{http.StatusSeeOther, http.StatusConflict}) {
		t.Errorf("two presses at once answered %v, want one given (303) and one refused (409)", got)
	}
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 3 || card.Usage.RaisedTime != 64*time.Minute || kernel.Cents(card.BudgetEUR) != 760 {
		t.Fatalf("#32 after two presses at once: %d raised sessions, %s raised time, %.2f EUR; want one give: 3, 1h4m, 7.60",
			card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
}
