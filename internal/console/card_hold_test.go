package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// holdOf is card id's hold as the board's store holds it, nil for none.
func holdOf(r *rig, id string) *kernel.CardHold {
	k, _, _ := r.pg.Task(context.Background(), id)
	return k.Hold
}

// A wake's turn runs on no line the human typed, so its hold, release and close of the
// held card are refused, each naming what fits, and the hold stands.
// The human's typed line then releases the hold and closes the other held card.
func TestChatReleasesAHoldOnlyOnTheHumansLine(t *testing.T) {
	r, chat, g := newChatRig(t)
	withPlan(t, r)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	r.hold(t, "t-k1", kernel.CardHold{Reason: "after #33", Release: "t-d", By: "sebastian"})
	r.hold(t, "t-d2", kernel.CardHold{Reason: "after the review", By: "sebastian"})
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{call(1, "release_hold", `{"task_id":"t-k1"}`, "hold_card", `{"task_id":"t-k2","reason":"x"}`,
		"close", `{"task_id":"t-k1","note":"its dependency closed"}`)}, {say("I asked them.")}}
	before := r.events.count()
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "The hold of #31 waits.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{}
	for _, m := range rows {
		for _, c := range m.ToolCalls {
			results[c.Name] = c.Result
		}
	}
	equal(t, "the wake's results", results, map[string]string{
		"release_hold": "Refused: This turn runs on no line the human typed, so it releases no hold: only the human ends one. Give them the choice with ask, its press bound to release_hold, or let them press “Release the hold” on the opened card.",
		"hold_card":    "Refused: This turn runs on no line the human typed, so it sets no hold: a hold is the human's own. Give them the choice with ask, its press bound to hold_card, or let them press “Put on hold” on the opened card.",
		"close":        "Refused: Card #31 is on hold until #33 is merged or done: after #33. Only the human releases, starts or closes a held card, and this turn runs on no line the human typed, so it takes no close: ask the human with ask, or let them close it on its card.",
	})
	if h := holdOf(r, "t-k1"); h == nil || holdOf(r, "t-k2") != nil || len(r.fg.patched) != 0 || r.events.count() != before {
		t.Fatalf("the wake changed something: t-k1's hold %+v, t-k2's %+v, patches %v, %d rows", h, holdOf(r, "t-k2"), r.fg.patched, r.events.count()-before)
	}

	ck, s := r.loggedIn(t)
	g.replies = [][]string{{call(1, "release_hold", `{"task_id":"t-k1"}`, "close", `{"task_id":"t-d2","note":"superseded"}`)}, {say("Done.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"release #31, and close #34: it is superseded"}})
	released := "#31's hold is released: it queues for a work slot."
	equal(t, "stream", events, []string{
		`tool {"arguments":{"task_id":"t-k1"},"duration_ms":0,"name":"release_hold","result":"` + released + `"}`,
		`applied {"result":"` + released + `","tool":"release_hold"}`,
		`tool {"arguments":{"task_id":"t-d2","note":"superseded"},"duration_ms":0,"name":"close","result":"Closed #34; factoryd ends the card."}`,
		`applied {"result":"Closed #34; factoryd ends the card.","tool":"close"}`,
		`text {"text":"Done."}`, `done {}`})
	if h := holdOf(r, "t-k1"); h != nil {
		t.Fatalf("the hold stands after the human's release: %+v", h)
	}
	equal(t, "the close", r.fg.patched, []string{`/api/v1/repos/sf/code/issues/34 {"state":"closed"}`})
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", TaskID: "t-k1", IssueNumber: 31, Kind: kernel.EventCardHoldEnded, Detail: map[string]any{"reason": "after #33"}},
		kernel.Event{Repository: "sf/code", TaskID: "t-d2", IssueNumber: 34, Kind: kernel.EventCardClosed, Detail: map[string]any{"note": "superseded"}})
}

// startedCards adds a running card #50, a card #51 queued to resume and a
// card #52 whose hold the store keeps, all of plan-less project sf/code.
func startedCards(t testing.TB, r *rig) {
	then := time.Now().Add(-time.Hour)
	r.cards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Track: policy.TrackDirect, Process: "spec", Repository: "sf/code", IssueNumber: 50, Objective: "Add the cache."}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-res", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec", Repository: "sf/code", IssueNumber: 51,
			Objective: "Add the index.", AdmittedAt: &then, ResumedAt: &then, Hold: &kernel.CardHold{Reason: "out of the way", By: "sebastian"}}})
}

// A press waits for the live session to take its stop: past the server's
// write timeout the press still answers.
func TestAHoldPressOutlivesTheWriteTimeout(t *testing.T) {
	r, _ := newWritesRig(t)
	withPlan(t, r)
	startedCards(t, r)
	r.holdStopped = true
	ck, s := r.loggedIn(t)
	hold := r.c.cfg.HoldCard
	r.c.cfg.HoldCard = func(ctx context.Context, id, release, reason, by string) (factoryd.HoldResult, error) {
		time.Sleep(2 * time.Second)
		return hold(ctx, id, release, reason, by)
	}
	srv := httptest.NewUnstartedServer(r.c)
	srv.Config.WriteTimeout = time.Second
	srv.Start()
	t.Cleanup(srv.Close)
	form := url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "action": {"hold_card/started"}, "hold_card/started.note": {"out of the way"}}
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/tasks/t-run/resolve", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(ck)
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("the press past the write timeout = %v, want its answer", err)
	}
	resp.Body.Close()
	equal(t, "the Put on hold button", []any{resp.StatusCode, resp.Header.Get("Location")}, []any{http.StatusSeeOther, "/?project=ai-software-factory-code"})
	equal(t, "the seam", r.holdCalls, []string{"t-run||out of the way|sebastian"})
}
