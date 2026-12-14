package freeze_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const gatewayToken = "gateway-token"

// switchRig is the retry switch over the rig's watcher and the real gateway on the same database.
type switchRig struct {
	*rig
	sw *factoryd.RetrySwitch
	gw *httptest.Server
}

// newSwitchRig has the gateway serving POST /v1/hold/clear from its own store on the rig's database.
func newSwitchRig(t *testing.T, repos ...string) *switchRig {
	t.Helper()
	r := newRig(t, repos...)
	gs, err := gateway.OpenStore(context.Background(), schematest.DSN(t, "freeze"))
	if err != nil {
		t.Fatal(err)
	}
	srv := gateway.NewServer(gateway.ServerOptions{Store: gs, FactorydToken: gatewayToken})
	gw := httptest.NewServer(srv.Routes("test"))
	t.Cleanup(gw.Close)
	return &switchRig{rig: r, gw: gw, sw: &factoryd.RetrySwitch{Freeze: r.w, GatewayURL: gw.URL, Token: gatewayToken, HTTP: gw.Client()}}
}

// resumeRows are the class_resumed rows of the events table, oldest first, as "repository/task".
func resumeRows(t *testing.T, r *rig) []string {
	t.Helper()
	rows, err := r.s.DB().QueryContext(context.Background(), `SELECT repository || '/' || COALESCE(task_id, '') FROM events WHERE kind = 'class_resumed' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A retry press ends the class's freeze on the real gateway: it closes the freeze cards of both
// repositories before it wakes any frozen card, wakes every running card of the class and no other,
// leaves its class_resumed row on the pressed card, its comment on each issue and its own row with who
// pressed, how, and the counts. A card of a class with no frozen card closes alone.
func TestARetryPressClosesBothRepositorysCardsThenWakesTheFrozenCards(t *testing.T) {
	r := newSwitchRig(t, "sf/acme", "sf/other")
	create(t, r.s,
		agent("t1", "sf/acme", "running", "big"),
		agent("t2", "sf/acme", "running", "big"),
		agent("t3", "sf/acme", "running", "small"),
		agent("t4", "sf/acme", "queued", "big"),
		agent("t5", "sf/other", "running", "big"),
		// small names the same provider and is listed first: the hold of small holds this card
		agent("t6", "sf/acme", "running", "small", "big"),
	)
	r.frozen("sf/other", "big", 45*time.Minute)
	r.frozen("sf/acme", "big", 30*time.Minute)
	r.check()
	a, o := r.cardOf("sf/acme", "big"), r.cardOf("sf/other", "big")
	if !strings.Contains(a.Objective, "3 cards of the class wait") || !strings.Contains(o.Objective, "1 card of the class waits.") {
		t.Fatalf("the faces count wrong:\n%s\n\n%s", a.Objective, o.Objective)
	}
	r.signalIn = func(id string) error {
		if a, o := r.card(a.ID).Status, r.card(o.ID).Status; a == "waiting-human" || o == "waiting-human" {
			t.Errorf("%s woken while the cards stand %s and %s, want them closed first", id, a, o)
		}
		return nil
	}

	if err := r.sw.RetryFreeze(context.Background(), a.ID, "sebastian", factoryd.ViaButton); err != nil {
		t.Fatalf("the press: %v", err)
	}
	if got := r.woken(); !slices.Equal(got, []string{"t1", "t2", "t5"}) {
		t.Fatalf("the press woke %q, want the three running cards of the class in both repositories", got)
	}
	for _, c := range []kernel.Task{a, o} {
		if got := r.card(c.ID).Status; got != "done" || state(r.f, c.Repository, c.IssueNumber) != "closed" {
			t.Errorf("%s's card is %s over a %s issue, want closed at once", c.Repository, got, state(r.f, c.Repository, c.IssueNumber))
		}
		want := "sebastian's retry press cleared the big class's freeze: the freeze card closes at once."
		if got := r.said(c); r.count(c, want) != 1 || got[len(got)-1] != want {
			t.Errorf("%s's comments %q, want the press's one last", c.Repository, got)
		}
	}
	if got := resumeRows(t, r.rig); !slices.Equal(got, []string{"sf/acme/" + a.ID}) {
		t.Fatalf("class_resumed rows %q, want the gateway's one on the pressing card of sf/acme", got)
	}
	rows := events(t, r.s, a.ID, factoryd.EventFreezeRetried)
	if len(rows) != 1 || rows[0].Actor != "sebastian" || rows[0].Via != factoryd.ViaButton || rows[0].Detail["class"] != "big" ||
		rows[0].Detail["closed"] != float64(2) || rows[0].Detail["woken"] != float64(3) || rows[0].Detail["frozen"] != float64(3) {
		t.Fatalf("the press's rows = %+v, want who, how, class big, 2 closed, 3 of 3 woken", rows)
	}

	// the resume's row is the press's: the next pass leaves both cards done and wakes nobody twice
	r.check()
	if r.card(a.ID).Status != "done" || r.card(o.ID).Status != "done" || issues(r.f, "sf/acme") != 1 {
		t.Fatalf("the pass after the press reopened a card or filed one")
	}

	// a class with an open card, no hold armed and no frozen card: the press closes that card alone
	premium := r.neighbour("fc-premium", "sf/acme", "premium")
	before := len(r.woken())
	if err := r.sw.RetryFreeze(context.Background(), premium.ID, "sebastian", factoryd.ViaChat); err != nil {
		t.Fatalf("the empty press: %v", err)
	}
	if got := resumeRows(t, r.rig); len(got) != 2 || got[1] != "sf/acme/"+premium.ID || r.card(premium.ID).Status != "done" || len(r.woken()) != before {
		t.Fatalf("resume rows %q, premium %s, woken %q: want premium's own row, its card closed, nobody woken", got, r.card(premium.ID).Status, r.woken())
	}
	if got := r.count(premium, "sebastian's retry press cleared the premium class's freeze"); got != 1 {
		t.Errorf("premium's issue carries %d press closes, want one", got)
	}
}

// A press that its state or its gateway refuses moves nothing and names the state and the fitting action:
// a card that is no freeze card, a missing card, a done card, a card that resumed on its own and closes
// itself, a watcher with no Signal, a store that cannot read the card, a gateway that refuses the token
// or does not answer.
func TestARetryPressThatIsRefusedMovesNothingAndNamesWhatFits(t *testing.T) {
	ctx := context.Background()
	noFreeze := func(t *testing.T, err error, want string) {
		t.Helper()
		var no factoryd.ErrNoFreeze
		if !errors.As(err, &no) || err.Error() != want {
			t.Fatalf("the press = %v, want the no-freeze refusal %q", err, want)
		}
	}
	frozenRig := func(t *testing.T) (*switchRig, kernel.Task) {
		r := newSwitchRig(t, "sf/acme")
		create(t, r.s, agent("t1", "sf/acme", "running", "big"))
		r.frozen("sf/acme", "big", 2*time.Hour)
		r.check()
		return r, r.cardOf("sf/acme", "big")
	}

	t.Run("a work card, a missing card and a done card", func(t *testing.T) {
		r, card := frozenRig(t)
		noFreeze(t, r.sw.RetryFreeze(ctx, "t1", "sebastian", factoryd.ViaButton),
			"t1 is no freeze card: the retry switch ends a provider freeze from the class's open freeze card, and Retry files a failed card again")
		noFreeze(t, r.sw.RetryFreeze(ctx, "nobody", "sebastian", factoryd.ViaButton),
			"no card nobody stands: the retry switch ends a provider freeze from the class's open freeze card")
		if err := r.sw.RetryFreeze(ctx, card.ID, "sebastian", factoryd.ViaButton); err != nil {
			t.Fatalf("the press: %v", err)
		}
		noFreeze(t, r.sw.RetryFreeze(ctx, card.ID, "sebastian", factoryd.ViaButton),
			fmt.Sprintf("the freeze of #%d ended, the card is done: nothing waits for a retry, and a new limit on the class opens a freeze card again", card.IssueNumber))
	})

	t.Run("a card that resumed on its own", func(t *testing.T) {
		r, card := frozenRig(t)
		r.at(30 * time.Minute)
		r.resumed("sf/acme", "big")
		r.check()
		closesAt := r.now.Add(5 * time.Minute).UTC().Format(time.RFC3339)
		want := fmt.Sprintf("the big class resumed on its own and #%d closes itself at %s: nothing waits for a retry, its frozen cards wake once the class has run for five minutes, and a new limit opens a freeze card again", card.IssueNumber, closesAt)
		noFreeze(t, r.sw.RetryFreeze(ctx, card.ID, "sebastian", factoryd.ViaButton), want)
		if len(resumeRows(t, r.rig)) != 1 || len(r.woken()) != 0 {
			t.Fatalf("the refused press moved something: rows %q, woken %q", resumeRows(t, r.rig), r.woken())
		}
	})

	t.Run("a store that cannot read", func(t *testing.T) {
		r, card := frozenRig(t)
		r.fail("Task", 1)
		if err := r.sw.RetryFreeze(ctx, card.ID, "sebastian", factoryd.ViaButton); !errors.Is(err, errInjected) || !strings.HasPrefix(err.Error(), "read card "+card.ID+": ") {
			t.Fatalf("a press with an unreadable card = %v, want the read error", err)
		}
		r.fail("ListFrozenCards", 1)
		if err := r.sw.RetryFreeze(ctx, card.ID, "sebastian", factoryd.ViaButton); !errors.Is(err, errInjected) || !strings.HasPrefix(err.Error(), "list the big class's frozen cards: ") {
			t.Fatalf("a press with unreadable frozen cards = %v, want the list error", err)
		}
		if got := resumeRows(t, r.rig); len(got) != 0 || r.card(card.ID).Status != "waiting-human" || len(r.woken()) != 0 {
			t.Fatalf("a read that failed moved something: rows %q, woken %q", got, r.woken())
		}
	})

	t.Run("a watcher with no Signal", func(t *testing.T) {
		r, card := frozenRig(t)
		r.w.Signal = nil
		if err := r.sw.RetryFreeze(ctx, card.ID, "sebastian", factoryd.ViaButton); err == nil || !strings.Contains(err.Error(), "no Signal") {
			t.Fatalf("a press without Signal = %v, want the no-Signal refusal", err)
		}
		if got := resumeRows(t, r.rig); len(got) != 0 || r.card(card.ID).Status != "waiting-human" {
			t.Fatalf("the refused press moved something: rows %q", got)
		}
	})

	t.Run("a gateway that refuses or is gone", func(t *testing.T) {
		r, card := frozenRig(t)
		sandbox := *r.sw
		sandbox.Token = "sandbox-t1"
		var status *factoryd.StatusError
		if err := sandbox.RetryFreeze(ctx, card.ID, "sebastian", factoryd.ViaButton); !errors.As(err, &status) || status.Code != http.StatusUnauthorized ||
			!strings.HasPrefix(err.Error(), "end the big class's freeze: ") {
			t.Fatalf("the press without the factoryd token = %v, want the door's 401", err)
		}
		gone := *r.sw
		gone.GatewayURL = "http://127.0.0.1:1"
		if err := gone.RetryFreeze(ctx, card.ID, "sebastian", factoryd.ViaButton); err == nil || !strings.HasPrefix(err.Error(), "end the big class's freeze: ") {
			t.Fatalf("the press with no gateway = %v, want the end-the-freeze error", err)
		}
		if got := resumeRows(t, r.rig); len(got) != 0 || len(r.woken()) != 0 || r.card(card.ID).Status != "waiting-human" {
			t.Fatalf("a refused gateway moved something: rows %q, woken %q", got, r.woken())
		}
	})
}

// A press that cleared the hold runs to its end whatever fails: one wake or one close that fails does
// not stop the others, the press records its counts, and the failures come back as a PartialPressError.
func TestAPressWhoseWakesOrClosesFailFinishesAndReportsThem(t *testing.T) {
	r := newSwitchRig(t, "sf/acme", "sf/other")
	create(t, r.s,
		agent("t1", "sf/acme", "running", "big"),
		agent("t2", "sf/acme", "running", "big"),
	)
	r.frozen("sf/acme", "big", time.Hour)
	r.frozen("sf/other", "big", time.Hour)
	r.check()
	a, o := r.cardOf("sf/acme", "big"), r.cardOf("sf/other", "big")
	wakeErr := errors.New("signal refused")
	r.signalIn = func(id string) error {
		if id == "t1" {
			return wakeErr
		}
		return nil
	}
	// the store refuses the first close, the first repository's
	r.fail("EndFreezeCard", 1)
	err := r.sw.RetryFreeze(context.Background(), a.ID, "sebastian", factoryd.ViaButton)
	var partial *factoryd.PartialPressError
	if !errors.As(err, &partial) || !errors.Is(err, wakeErr) || !errors.Is(err, errInjected) ||
		!strings.HasPrefix(err.Error(), "the freeze ended, but ") ||
		!strings.Contains(err.Error(), "big freeze card: EndFreezeCard") || !strings.Contains(err.Error(), "wake t1: signal refused") {
		t.Fatalf("the press = %v, want a partial press naming the close and the wake", err)
	}
	if got := r.woken(); !slices.Equal(got, []string{"t1", "t2"}) {
		t.Errorf("signals %q, want both tried", got)
	}
	if got := []string{r.card(a.ID).Status, r.card(o.ID).Status}; !(got[0] == "done" && got[1] == "waiting-human") && !(got[0] == "waiting-human" && got[1] == "done") {
		t.Errorf("cards %q, want the failed close left waiting and the other closed", got)
	}
	rows := events(t, r.s, a.ID, factoryd.EventFreezeRetried)
	if len(rows) != 1 || rows[0].Detail["closed"] != float64(1) || rows[0].Detail["woken"] != float64(1) || rows[0].Detail["frozen"] != float64(2) {
		t.Fatalf("the press's rows = %+v, want 1 closed, 1 of 2 woken", rows)
	}

}

// A press whose list of open freeze cards fails after the hold cleared still wakes the frozen cards and
// reports the partial press.
func TestAPressWhoseOpenCardsCannotBeListedStillWakesTheFrozenCards(t *testing.T) {
	r := newSwitchRig(t, "sf/acme")
	create(t, r.s, agent("t1", "sf/acme", "running", "big"))
	r.frozen("sf/acme", "big", time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.fail("FreezeCards", 1)
	err := r.sw.RetryFreeze(context.Background(), card.ID, "sebastian", factoryd.ViaButton)
	var partial *factoryd.PartialPressError
	if !errors.As(err, &partial) || !errors.Is(err, errInjected) || !strings.Contains(err.Error(), "list the big class's freeze cards") {
		t.Fatalf("the press = %v, want the partial press naming the list", err)
	}
	if got := r.woken(); !slices.Equal(got, []string{"t1"}) {
		t.Fatalf("woken %q, want the frozen card still woken", got)
	}
}

// agent is a work card of status that holds classes.
func agent(id, repository, status string, classes ...string) kernel.Task {
	return kernel.Task{ID: id, Kind: "agent", Track: policy.TrackDirect, Status: status, Repository: repository, RequiredCapabilities: classes}
}

// cancelAfterClear is a transport that cancels the press's context once the gateway answered the hold's
// clear, as a browser's disconnect or the chat stream's end does.
type cancelAfterClear struct {
	next   http.RoundTripper
	cancel context.CancelFunc
}

func (c cancelAfterClear) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(r)
	if err == nil && strings.HasSuffix(r.URL.Path, "/v1/hold/clear") {
		c.cancel()
	}
	return resp, err
}

// A press whose caller goes away once the hold clears runs on: the freeze cards of both repositories
// close and both frozen cards wake.
func TestAPressRunsOnWhenItsCallerLeavesAfterTheHoldClears(t *testing.T) {
	r := newSwitchRig(t, "sf/acme", "sf/other")
	create(t, r.s, agent("t1", "sf/acme", "running", "big"), agent("t2", "sf/other", "running", "big"))
	r.frozen("sf/acme", "big", 2*time.Hour)
	r.frozen("sf/other", "big", 2*time.Hour)
	r.check()
	a, o := r.cardOf("sf/acme", "big"), r.cardOf("sf/other", "big")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.w.Signal = func(ctx context.Context, id string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.mu.Lock()
		r.signals = append(r.signals, id)
		r.mu.Unlock()
		return nil
	}
	sw := &factoryd.RetrySwitch{Freeze: r.w, GatewayURL: r.gw.URL, Token: gatewayToken, HTTP: &http.Client{Transport: cancelAfterClear{http.DefaultTransport, cancel}}}
	if err := sw.RetryFreeze(ctx, a.ID, "sebastian", factoryd.ViaButton); err != nil {
		t.Fatalf("the press whose caller left after the clear = %v, want it run to its end", err)
	}
	for _, c := range []kernel.Task{a, o} {
		if got := r.card(c.ID).Status; got != "done" || state(r.f, c.Repository, c.IssueNumber) != "closed" {
			t.Fatalf("%s's card is %s over a %s issue, want closed", c.Repository, got, state(r.f, c.Repository, c.IssueNumber))
		}
	}
	if got := r.woken(); !slices.Equal(got, []string{"t1", "t2"}) {
		t.Fatalf("the press woke %q, want both frozen cards", got)
	}
}
