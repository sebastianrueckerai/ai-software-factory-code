package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"golang.org/x/net/html"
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
func storedRoomFacts(ra *realAct) func(context.Context, kernel.Task) (factoryd.CaseFacts, error) {
	return func(ctx context.Context, t kernel.Task) (factoryd.CaseFacts, error) {
		k, _, err := ra.pg.Task(ctx, t.ID)
		if err != nil {
			return factoryd.CaseFacts{}, err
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

// roomShown is a room's control as the page draws it (C48): the count's
// legend, its buttons' values and the one chosen, one session's worth
// beside them and its id, the table's header and its rows as text, each
// row's first cell a row header, the lines under it, the refusal shown in
// its place, and the money's tick, its id and whether it is ticked.
type roomShown struct {
	Legend, Chosen string
	Counts         []string
	Each, EachID   string
	Head           []string
	Rows           [][]string
	RowHeads       bool
	Notes          []string
	Why            string
	Tick           string
	Ticked         bool
}

// roomIn reads the room's control in page, an opened card's part or a
// readout's fragment.
func roomIn(t *testing.T, page string) roomShown {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	cells := func(row *html.Node) []string {
		var got []string
		for c := range row.ChildNodes() {
			if c.Type == html.ElementNode {
				got = append(got, nodeText(c))
			}
		}
		return got
	}
	checked := func(n *html.Node) bool {
		return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == "checked" })
	}
	out := roomShown{RowHeads: true}
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		switch {
		case n.Data == "legend" && n.Parent != nil && hasClass(n.Parent, "room-count"):
			out.Legend = nodeText(n)
		case n.Data == "input" && htmlAttr(n, "type") == "radio" && htmlAttr(n, "name") == "extend.sessions":
			out.Counts = append(out.Counts, htmlAttr(n, "value"))
			if checked(n) {
				out.Chosen = htmlAttr(n, "value")
			}
		case hasClass(n, "each"):
			out.Each, out.EachID = nodeText(n), htmlAttr(n, "id")
		case n.Data == "tr" && n.Parent != nil && n.Parent.Data == "thead":
			out.Head = cells(n)
		case n.Data == "tr" && n.Parent != nil && n.Parent.Data == "tbody":
			out.Rows = append(out.Rows, cells(n))
			first := n.FirstChild
			out.RowHeads = out.RowHeads && first != nil && first.Data == "th" && htmlAttr(first, "scope") == "row"
		case hasClass(n, "why"):
			out.Why = nodeText(n)
		case n.Data == "p" && n.Parent != nil && hasClass(n.Parent, "notes") && nodeText(n) != "":
			out.Notes = append(out.Notes, nodeText(n))
		case n.Data == "input" && htmlAttr(n, "name") == "extend.money":
			out.Tick, out.Ticked = htmlAttr(n, "id"), checked(n)
		}
	}
	return out
}

// tableHead is the header row of a room's table: a blank corner, then
// left, adds and then.
var tableHead = []string{"", "left", "adds", "then"}

// The readout follows the count and the tick: for each count, the starts, minutes
// and money beyond the card's room, and the budget. Without the money the row says
// it is left out, and one session's worth goes beside the count again.
func TestTheReadoutFollowsTheCount(t *testing.T) {
	r, _ := aheadRig(t)
	ck, _ := r.loggedIn(t)
	month := "The project has 50.00 EUR left this month."
	for _, tc := range []struct {
		sessions, money string
		rows            [][]string
		notes           []string
		guard           url.Values
	}{
		{"2", "yes", [][]string{{"Agent time", "18 min", "24 min", "42 min"}, {"Money", "2.00 EUR", "1.60 EUR", "3.60 EUR"}},
			[]string{"It may also start 2 more sessions.", month},
			url.Values{"extend.shown_now": {"1"}, "extend.shown_starts": {"2"}, "extend.shown_agent_time_s": {"1440"}, "extend.shown_eur": {"1.60"}, "extend.shown_limit": {"0.00"}}},
		{"1", "yes", [][]string{{"Agent time", "18 min", "10 min", "28 min"}, {"Money", "2.00 EUR", "0.40 EUR", "2.40 EUR"}},
			[]string{"It may also start 1 more session.", month},
			url.Values{"extend.shown_now": {"1"}, "extend.shown_starts": {"1"}, "extend.shown_agent_time_s": {"600"}, "extend.shown_eur": {"0.40"}, "extend.shown_limit": {"0.00"}}},
		{"1", "", [][]string{{"Agent time", "18 min", "10 min", "28 min"}, {"Money", "2.00 EUR", "left out", "2.00 EUR"}},
			[]string{"It may also start 1 more session.", month},
			url.Values{"extend.shown_now": {"1"}, "extend.shown_starts": {"1"}, "extend.shown_agent_time_s": {"600"}, "extend.shown_eur": {"0.00"}, "extend.shown_limit": {"0.00"}}},
	} {
		body, guard := readout(t, r, ck, "t-run", tc.sessions, tc.money)
		got := roomIn(t, body)
		want := roomShown{Each: "Each is about 14 min and 1.20 EUR, from its 3 sessions so far.", EachID: "f-t-each", Head: tableHead, Rows: tc.rows, RowHeads: true,
			Notes: tc.notes, Tick: "f-t-money", Ticked: tc.money == "yes"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the readout at %s with money %q shows\n%+v\nwant\n%+v\n%s", tc.sessions, tc.money, got, want, body)
		}
		if !strings.Contains(body, `id="f-t-each" hx-swap-oob="true"`) {
			t.Errorf("the readout at %s sets no new line beside the count:\n%s", tc.sessions, body)
		}
		if guard.Encode() != tc.guard.Encode() {
			t.Errorf("the readout at %s with money %q guards %v, want %v", tc.sessions, tc.money, guard, tc.guard)
		}
	}
}

// pressRoom posts the room of sessions with its money and guard on card
// id, as the opened card's form sends it.
func pressRoom(t *testing.T, r *rig, ck *http.Cookie, csrf, id, sessions string, guard url.Values) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"csrf": {csrf}, "action": {factoryd.ActExtend}, "extend.sessions": {sessions}, "extend.money": {"yes"}}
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
	if card.Usage.RaisedSessions != 3 || card.Usage.RaisedTime != 64*time.Minute || factoryd.Cents(card.BudgetEUR) != 760 || factoryd.Cents(card.CeilingEUR) != 1000 {
		t.Fatalf("#32 after the press: %d raised sessions, %s raised time, %.2f EUR under %.2f; want 3, 1h4m, 7.60 under 10.00",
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
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 1 || card.Usage.RaisedTime != 40*time.Minute || factoryd.Cents(card.BudgetEUR) != 600 {
		t.Fatalf("the refused press changed #32: %d raised sessions, %s raised time, %.2f EUR", card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
	_, guard = readout(t, r, ck, "t-run", "2", "yes")
	if want := (url.Values{"extend.shown_now": {"0"}, "extend.shown_starts": {"1"}, "extend.shown_agent_time_s": {"1020"}, "extend.shown_eur": {"0.40"}, "extend.shown_limit": {"0.00"}}); guard.Encode() != want.Encode() {
		t.Fatalf("the readout after the card ran on guards %v, want %v", guard, want)
	}
	if rec := pressRoom(t, r, ck, s.csrf, "t-run", "2", guard); rec.Code != http.StatusSeeOther {
		t.Fatalf("the second press = %d: %s", rec.Code, rec.Body)
	}
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 2 || card.Usage.RaisedTime != 57*time.Minute || factoryd.Cents(card.BudgetEUR) != 640 {
		t.Fatalf("#32 after the second press: %d raised sessions, %s raised time, %.2f EUR; want 2, 57m and 6.40", card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
}

// A running card's other actions hold "Give more room" opened at 1 session's
// worth, with the money ticked since the card lacks it. The form shows the readout
// and its guard, five count buttons with one chosen, and no "Add money".
func TestTheOpenedCardOffersRoomAheadOfTime(t *testing.T) {
	r, _ := aheadRig(t)
	ck, _ := r.loggedIn(t)
	body := drawer(t, r, ck, "t-run", "overview")
	if strings.Contains(body, "Add money") {
		t.Errorf("the opened card still offers Add money:\n%s", body)
	}
	more := otherActionsOf(t, body)
	got := roomIn(t, more)
	want := roomShown{Legend: "Sessions' worth", Chosen: "1", Counts: []string{"1", "2", "3", "4", "5"}, Each: "Each is about 14 min and 1.20 EUR, from its 3 sessions so far.",
		EachID: "f-t-run-extend-each", Head: tableHead, Rows: [][]string{{"Agent time", "18 min", "10 min", "28 min"}, {"Money", "2.00 EUR", "0.40 EUR", "2.40 EUR"}}, RowHeads: true,
		Notes: []string{"It may also start 1 more session.", "The project has 50.00 EUR left this month."}, Tick: "f-t-run-extend-money", Ticked: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the other actions' room shows\n%+v\nwant\n%+v\n%s", got, want, more)
	}
	send := answerForm(t, body, factoryd.ActExtend)
	wantPost := url.Values{"action": {factoryd.ActExtend}, "extend.sessions": {"1"}, "extend.money": {"yes"}, "extend.shown_now": {"1"}, "extend.shown_starts": {"1"},
		"extend.shown_agent_time_s": {"600"}, "extend.shown_eur": {"0.40"}, "extend.shown_limit": {"0.00"}}
	for k, v := range wantPost {
		if got := send.Values[k]; strings.Join(got, ",") != strings.Join(v, ",") {
			t.Errorf("the room's form posts %s = %v, want %v", k, got, v)
		}
	}
	if send.Label != "Give more room" {
		t.Errorf("the room's label = %q, want Give more room", send.Label)
	}
	for _, w := range []string{`Gives the card more <span class="term">sessions</span>&#39; worth, and it goes on.`, `hx-disabled-elt="find .send"`,
		`<input type="radio" name="extend.sessions" value="1" checked required>`, `hx-get="/tasks/t-run/room?at=f-t-run-extend"`} {
		if !strings.Contains(more, w) {
			t.Errorf("the room's form lacks %q:\n%s", w, more)
		}
	}
	if strings.Contains(more, `type="number"`) {
		t.Errorf("the room's form still types its count:\n%s", more)
	}
}

// A proposal opens the room at its count and its tick, marked with who proposes
// it. The factory agent's 3 sessions' worth at the session cap, without money, aim
// at starts alone, with no time and no money added.
func TestAProposalOpensTheRoomAtItsCount(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	cappedCard(r, t)
	seatAsk(r, "t-e", factoryd.CaseSessionCap, roomyFacts(nil))
	r.caseAsks = map[int64]factoryd.CaseAsk{1: {Detail: map[string]any{"recommendation": "three more sessions finish the importer", "recommended_by": "the factory agent",
		"preselected": map[string]any{"action": factoryd.ActExtend, "args": map[string]any{"sessions": float64(3), "money": false}}}}}
	body := drawer(t, r, ck, "t-e", "overview")
	send := answerForm(t, body, factoryd.ActExtend)
	want := url.Values{"extend.sessions": {"3"}, "extend.shown_now": {"0"}, "extend.shown_starts": {"3"}, "extend.shown_agent_time_s": {"0"}, "extend.shown_eur": {"0.00"}, "extend.shown_limit": {"0.00"}}
	for k, v := range want {
		if got := send.Values[k]; strings.Join(got, ",") != strings.Join(v, ",") {
			t.Errorf("the proposed room posts %s = %v, want %v", k, got, v)
		}
	}
	if got := send.Values["extend.money"]; len(got) != 0 {
		t.Errorf("the proposed room ticks its money (%v), want it clear as proposed", got)
	}
	ask := askBlockOf(t, body)
	if !strings.Contains(ask, "suggested by the factory agent") {
		t.Errorf("the proposed room names no proposer:\n%s", ask)
	}
	got := roomIn(t, ask)
	if got.Chosen != "3" || got.Ticked || len(got.Rows) != 2 || !slices.Equal(got.Rows[1], []string{"Money", "1.50 EUR", "left out", "1.50 EUR"}) ||
		!slices.Contains(got.Notes, "It may also start 3 more sessions.") {
		t.Errorf("the proposed room shows %+v, want 3 chosen, its money left out of 1.50 EUR, and 3 more starts", got)
	}
}

// Two presses on one readout, on a card its starts limit, give once. The first
// press gives the room. The second press's guard no longer matches the room, so
// it is refused and the card keeps the first press's raised sessions.
func TestASecondPressOnOneReadoutIsRefused(t *testing.T) {
	r, ra, _ := roomRig(t, policy.AutonomyManual, roomCard{task: kernel.Task{ID: "t-st", Status: "running", IssueNumber: 33, BudgetEUR: 10, SpentEUR: 1.2,
		CeilingEUR: 20, Usage: kernel.TaskUsage{RaisedSessions: 1, RaisedTime: 100 * time.Minute}}, attempts: 1, agentTime: 14 * time.Minute})
	r.c.cfg.RoomFacts = storedRoomFacts(ra)
	ck, s := r.loggedIn(t)
	_, guard := readout(t, r, ck, "t-st", "1", "yes")
	if want := (url.Values{"extend.shown_now": {"3"}, "extend.shown_starts": {"1"}, "extend.shown_agent_time_s": {"0"}, "extend.shown_eur": {"0.00"}, "extend.shown_limit": {"0.00"}}); guard.Encode() != want.Encode() {
		t.Fatalf("the readout guards %v, want %v", guard, want)
	}
	if rec := pressRoom(t, r, ck, s.csrf, "t-st", "1", guard); rec.Code != http.StatusSeeOther {
		t.Fatalf("the first press = %d: %s", rec.Code, rec.Body)
	}
	rec := pressRoom(t, r, ck, s.csrf, "t-st", "1", guard)
	const want = "The room changed since this opened: 1 session's worth now add no time and no money. It may also start 1 more session. Press again to give them."
	if rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("the second press on one readout = %d %q, want 409 with %q", rec.Code, rec.Body, want)
	}
	if card := ra.stored(t, "t-st"); card.Usage.RaisedSessions != 2 {
		t.Fatalf("#33 after two presses holds %d raised sessions, want 2: the second gave nothing", card.Usage.RaisedSessions)
	}
}

// A count left blank or left out is refused with the range on the card's
// own door and on a case's, never filled in, as one sentence, and Act
// takes nothing.
func TestABlankCountIsRefusedOnBothDoors(t *testing.T) {
	for _, form := range []url.Values{{"extend.sessions": {""}, "extend.money": {"yes"}}, {"extend.money": {"yes"}}} {
		for _, onCase := range []bool{false, true} {
			r := fundRig(t)
			setStatus(r, "running")
			if onCase {
				cappedCard(r, t)
				seatAsk(r, "t-e", factoryd.CaseSessionCap, roomyFacts(nil))
			}
			ck, s := r.loggedIn(t)
			f := url.Values{"csrf": {s.csrf}, "action": {factoryd.ActExtend}}
			for k, v := range form {
				f[k] = v
			}
			if onCase {
				f.Set("case_id", "1")
			}
			rec := r.do(post("/tasks/t-e/resolve", f), ck)
			if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != "A room counts 1 to 5 sessions' worth." || len(r.acted) != 0 {
				t.Errorf("%v on a case %v = %d %q with %d Act calls; want 400 with the range and none", form, onCase, rec.Code, rec.Body, len(r.acted))
			}
		}
	}
}

// The readout shows the refusal a press would meet. A card whose money cannot open
// a session refuses a room without its money, and a blank count is refused by the
// range. The refusal stands in place of the table, and the tick can be set again.
func TestTheReadoutShowsTheRefusalAPressMeets(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	cappedCard(r, t)
	seatAsk(r, "t-e", factoryd.CaseBudgetFloor, roomyFacts(func(f *factoryd.CaseFacts) { f.Attempts, f.LeftEUR = 1, 0.2 }))
	for sessions, want := range map[string]string{"1": "This card lacks the money to open a session: give the room with its money.",
		"": "A room counts 1 to 5 sessions' worth."} {
		body, guard := readout(t, r, ck, "t-e", sessions, "")
		got := roomIn(t, body)
		if got.Why != want || got.Tick != "f-t-money" || got.Ticked || got.Rows != nil || len(guard) != 0 {
			t.Errorf("the readout at %q without money shows %+v, guard %v; want %q with the clear tick alone:\n%s", sessions, got, guard, want, body)
		}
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
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 3 || card.Usage.RaisedTime != 64*time.Minute || factoryd.Cents(card.BudgetEUR) != 760 {
		t.Fatalf("#32 after two presses at once: %d raised sessions, %s raised time, %.2f EUR; want one give: 3, 1h4m, 7.60",
			card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
}

// roomyCard seats running card #34, t-ahead, with room facts f.
func roomyCard(r *rig, f factoryd.CaseFacts) {
	r.tasks.set("", kernel.Task{ID: "t-ahead", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 34, BudgetEUR: f.BudgetEUR, SpentEUR: f.SpentEUR})
	r.roomFacts = map[string]factoryd.CaseFacts{"t-ahead": f}
}

// enoughForOne are #34's room facts: 3 sessions in 42 minutes for 3.60
// EUR, 3.30 EUR left to spend, under 4 sessions and 60 minutes. A
// session's worth is 14 minutes and 1.20 EUR, and the room now is
// min(4 - 3, 18 / 14, 3.30 / 1.20) = 1.
func enoughForOne() factoryd.CaseFacts {
	return factoryd.CaseFacts{Attempts: 3, AgentTimeS: 42 * 60, SpentEUR: 3.6, FloorEUR: 0.5, BudgetEUR: 6.9, LeftEUR: 3.3, CeilingEUR: 20,
		SessionCap: 4, AgentTimeCapS: 60 * 60, MonthLeftEUR: 50, Running: true}
}

// The money tick follows the count until the human touches it, and is set when
// the card lacks money for the count. Once the human touched the box, the readout
// keeps it as posted.
func TestTheTickFollowsTheCountUntilTouched(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	roomyCard(r, enoughForOne())
	month := "The project has 50.00 EUR left this month."
	at1 := [][]string{{"Agent time", "18 min", "10 min", "28 min"}, {"Money", "3.30 EUR", "enough", "3.30 EUR"}}
	at3 := [][]string{{"Agent time", "18 min", "38 min", "56 min"}, {"Money", "3.30 EUR", "1.50 EUR", "4.80 EUR"}}
	for _, tc := range []struct {
		sessions, money, touched string
		rows                     [][]string
		starts                   string
		ticked                   bool
	}{
		{"1", "", "no", at1, "It may also start 1 more session.", false},
		{"3", "", "no", at3, "It may also start 3 more sessions.", true},
		{"3", "", "yes", [][]string{at3[0], {"Money", "3.30 EUR", "left out", "3.30 EUR"}}, "It may also start 3 more sessions.", false},
		{"1", "yes", "yes", at1, "It may also start 1 more session.", true},
	} {
		q := url.Values{"at": {"f-t"}, "extend.sessions": {tc.sessions}, "extend.money": {tc.money}, "extend.money_touched": {tc.touched}}
		body, _ := readoutOn(t, r, ck, "t-ahead", q)
		got := roomIn(t, body)
		if !reflect.DeepEqual(got.Rows, tc.rows) || got.Ticked != tc.ticked || !slices.Equal(got.Notes, []string{tc.starts, month}) {
			t.Errorf("at %s, money %q, touched %q: rows %q, ticked %v, notes %q; want %q, %v, %q", tc.sessions, tc.money, tc.touched, got.Rows, got.Ticked, got.Notes,
				tc.rows, tc.ticked, []string{tc.starts, month})
		}
		if want := `<input type="hidden" name="extend.money_touched" value="` + tc.touched + `">`; !strings.Contains(body, want) {
			t.Errorf("at %s, touched %q: the readout does not carry %s:\n%s", tc.sessions, tc.touched, want, body)
		}
	}
}

// The readout stands the refusal a press meets in place of its figures. A month
// that pays for one session's worth only refuses a larger room, and an unread
// agent-time cap reads 0, so the room cannot be worked out.
func TestTheReadoutShowsTheMonthsAndAnUnreadCapsRefusal(t *testing.T) {
	month, unread := enoughForOne(), enoughForOne()
	month.MonthLeftEUR, unread.Partial = 0.05, []string{"config"}
	for _, tc := range []struct {
		f        factoryd.CaseFacts
		sessions string
		want     string
	}{
		{month, "3", "The project has 0.05 EUR left this month, which pays for 1 session's worth: give that, or raise the month cap by a commit (`budget.month_eur`)."},
		{unread, "1", "The card's agent-time cap could not be read, so its room cannot be worked out: try again in a minute."},
	} {
		r := newRig(t)
		ck, _ := r.loggedIn(t)
		roomyCard(r, tc.f)
		body, guard := readoutOn(t, r, ck, "t-ahead", url.Values{"at": {"f-t"}, "extend.sessions": {tc.sessions}})
		if got := roomIn(t, body); got.Why != tc.want || got.Rows != nil || len(guard) != 0 {
			t.Errorf("at %s: the readout shows %+v, guard %v; want %q alone", tc.sessions, got, guard, tc.want)
		}
	}
}

// The chat's proposal holds the room's guard, as the readout's press does. A Do it
// after the card ran on is refused with the new figures and gives nothing. A
// proposal made on the moved card and confirmed at once gives them.
func TestADoItAfterTheRoomMovedIsRefused(t *testing.T) {
	r, ra := aheadRig(t)
	_, s := r.loggedIn(t)
	var events []string
	trn := r.chatTurnOf(t, s, &events)
	trn.cfg.Confirm, trn.owner = []string{"give_room"}, s.user
	tool, _ := r.c.chatTool("give_room")
	propose := func(want string) factoryd.ChatProposal {
		t.Helper()
		trn.a.decider = ""
		result, token, _ := trn.call(factoryd.OperatorCall{Name: "give_room", Arguments: `{"task_id":"t-run","sessions":2,"text":"go on"}`})
		if token == "" || !strings.Contains(result, want) {
			t.Fatalf("give_room = %q, token %q; want a proposal naming %s", result, token, want)
		}
		p, err := trn.take("proposal", token)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	do := func(p factoryd.ChatProposal) string {
		var in toolInput
		if err := json.Unmarshal(p.Args, &in); err != nil {
			t.Fatal(err)
		}
		trn.a.decider = "member"
		out, _ := trn.runTool(tool, string(p.Args), in)
		return out
	}
	stale := propose("2 sessions' worth (24 min, 1.60 EUR and 2 more sessions to start)")
	if _, err := ra.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET agent_time_ns = $2 WHERE id = $1`, "t-run", int64(46*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, want := do(stale), "Refused: The room changed since this opened: 2 sessions' worth now add 17 min and 0.40 EUR. It may also start 1 more session."; !strings.HasPrefix(got, want) {
		t.Fatalf("the Do it after the card ran on = %q, want it to start %q", got, want)
	}
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 1 || card.Usage.RaisedTime != 40*time.Minute || factoryd.Cents(card.BudgetEUR) != 600 {
		t.Fatalf("the refused Do it changed #32: %d raised sessions, %s raised time, %.2f EUR", card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
	if got := do(propose("2 sessions' worth (17 min, 0.40 EUR and 1 more session to start)")); strings.HasPrefix(got, "Refused") {
		t.Fatalf("the Do it at once = %q, want it given", got)
	}
	if card := ra.stored(t, "t-run"); card.Usage.RaisedSessions != 2 || card.Usage.RaisedTime != 57*time.Minute || factoryd.Cents(card.BudgetEUR) != 640 {
		t.Fatalf("#32 after the Do it: %d raised sessions, %s raised time, %.2f EUR; want 2, 57m and 6.40", card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
}

// An untouched money box reads the room with its money, so the guard weighs money
// that became short. After a model call settles, the press of the untouched box is
// refused with the shortfall. A box the human cleared gives the room without money.
func TestAnUntouchedBoxWeighsMoneyThatBecameShort(t *testing.T) {
	r, ra, _ := roomRig(t, policy.AutonomyManual, roomCard{task: kernel.Task{ID: "t-short", Status: "running", IssueNumber: 35, BudgetEUR: 6.4, SpentEUR: 3.6,
		CeilingEUR: 10, Usage: kernel.TaskUsage{RaisedSessions: 1, RaisedTime: 40 * time.Minute}}, attempts: 3, agentTime: 42 * time.Minute})
	r.c.cfg.RoomFacts = storedRoomFacts(ra)
	ck, s := r.loggedIn(t)
	body, guard := readoutOn(t, r, ck, "t-short", url.Values{"at": {"f-t"}, "extend.sessions": {"1"}, "extend.money_touched": {"no"}})
	if got := roomIn(t, body); got.Ticked || !slices.Equal(got.Rows[1], []string{"Money", "2.40 EUR", "enough", "2.40 EUR"}) ||
		guard.Encode() != (url.Values{"extend.shown_now": {"1"}, "extend.shown_starts": {"1"}, "extend.shown_agent_time_s": {"600"}, "extend.shown_eur": {"0.00"}, "extend.shown_limit": {"0.00"}}).Encode() {
		t.Fatalf("the readout shows %+v and guards %v; want the money enough, its tick clear, and no money guarded", got, guard)
	}
	if _, err := ra.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET spent_eur = 3.9 WHERE id = $1`, "t-short"); err != nil {
		t.Fatal(err)
	}
	press := func(touched string) *httptest.ResponseRecorder {
		form := url.Values{"csrf": {s.csrf}, "action": {factoryd.ActExtend}, "extend.sessions": {"1"}, "extend.money_touched": {touched}}
		for k, v := range guard {
			form[k] = v
		}
		return r.do(post("/tasks/t-short/resolve", form), ck)
	}
	const want = "The room changed since this opened: 1 session's worth now add 10 min and 0.50 EUR. It may also start 1 more session. Press again to give them."
	if rec := press("no"); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("the untouched box's press = %d %q, want 409 %q", rec.Code, rec.Body, want)
	}
	if rec := press("yes"); rec.Code != http.StatusSeeOther {
		t.Fatalf("the cleared box's press = %d %q, want it given", rec.Code, rec.Body)
	}
	if card := ra.stored(t, "t-short"); card.Usage.RaisedSessions != 2 || card.Usage.RaisedTime != 50*time.Minute || factoryd.Cents(card.BudgetEUR) != 640 {
		t.Fatalf("#35 after the cleared press: %d raised sessions, %s raised time, %.2f EUR; want 2, 50m and 6.40", card.Usage.RaisedSessions, card.Usage.RaisedTime, card.BudgetEUR)
	}
}

// A room the guard refuses says the last draw's time in the reader's zone:
// a summer draw at 10:30 UTC reads 12:30 CEST, in the font of its sentence.
func TestARoomsRefusalReadsInTheReadersZone(t *testing.T) {
	drew := time.Date(2026, 7, 1, 10, 30, 0, 0, time.UTC)
	f := factoryd.CaseFacts{Kind: factoryd.CaseSessionCap, FloorEUR: 1, LeftEUR: 0.2, SessionCap: 3, Attempts: 1, AgentTimeS: 100, AgentTimeCapS: 1200,
		SessionLeastS: 300, LastDrawAt: &drew, MonthLeftEUR: 100}
	v := readoutOf(f, func(field string) string {
		if strings.HasSuffix(field, "sessions") {
			return "1"
		}
		return ""
	}, "f", roomField)
	want := `The last draw at <time datetime="2026-07-01T10:30:00Z" data-layout="15:04 MST">12:30 CEST</time> bought nothing`
	if !strings.HasPrefix(string(v.Why), want) {
		t.Errorf("the room's why %s, want it to open %s", v.Why, want)
	}
}
