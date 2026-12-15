package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// holdOf is card id's hold as the board's store holds it, nil for none.
func holdOf(r *rig, id string) *kernel.CardHold {
	k, _, _ := r.tasks.Task(context.Background(), id)
	return k.Hold
}

// The chat holds a plan's card on a lone card on the human's typed line.
// The hold names the release card and the human who held it, and one card_held row records it.
func TestChatHoldsACardOnTheHumansWord(t *testing.T) {
	r, _, g := newChatRig(t)
	withPlan(r)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	ck, s := r.loggedIn(t)
	before := r.events.count()
	args := `{"task_id":"31","release_card":"#33","reason":"it needs the lone card's table"}`
	g.replies = [][]string{{call(1, "hold_card", args)}, {say("Held.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"hold #31 until #33 lands: it needs the lone card's table"}})
	held := "#31 is on hold until #33 is merged or done, or a human releases it."
	equal(t, "stream", events, []string{`tool {"arguments":` + args + `,"duration_ms":0,"name":"hold_card","result":"` + held + `"}`,
		`applied {"result":"` + held + `","tool":"hold_card"}`, `text {"text":"Held."}`, `done {}`})
	equal(t, "the hold", *holdOf(r, "t-k1"), kernel.CardHold{Reason: "it needs the lone card's table", Release: "t-d", By: "sebastian"})
	chatRows(t, r.events, before, "sebastian", kernel.Event{Repository: "sf/code", TaskID: "t-k1", IssueNumber: 31, Kind: kernel.EventCardHeld,
		Detail: map[string]any{"reason": "it needs the lone card's table", "release": int64(33)}})

	startedCards(r)
	r.holdStopped = true
	args = `{"task_id":"50","reason":"out of the way"}`
	g.replies = [][]string{{call(1, "hold_card", args)}, {say("Stopped.")}}
	_, events, _ = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"put #50 on hold: out of the way"}})
	stop := "#50 stops its session, keeps its work and waits in Queued until a human releases it."
	equal(t, "stream of a running card", events, []string{`tool {"arguments":` + args + `,"duration_ms":0,"name":"hold_card","result":"` + stop + `"}`,
		`applied {"result":"` + stop + `","tool":"hold_card"}`, `text {"text":"Stopped."}`, `done {}`})
}

// A wake's turn runs on no line the human typed, so its hold, release and close of the
// held card are refused, each naming what fits, and the hold stands.
// The human's typed line then releases the hold and closes the other held card.
func TestChatReleasesAHoldOnlyOnTheHumansLine(t *testing.T) {
	r, chat, g := newChatRig(t)
	withPlan(r)
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	r.tasks.setHold("t-k1", &kernel.CardHold{Reason: "after #33", Release: "t-d", By: "sebastian"})
	r.tasks.setHold("t-d2", &kernel.CardHold{Reason: "after the review", By: "sebastian"})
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
		"close":        "Refused: Card #31 is on hold: after #33. Only the human releases, starts or closes a held card, and this turn runs on no line the human typed, so it takes no close: ask the human with ask, or let them close it on its card.",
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

// The drawer's Hold and Release run the same actions as buttons: a hold by issue number
// with one card_held row, then the release with one card_hold_ended row.
// Every refusal names the state and what fits.
func TestHoldButtonsAndTheirRefusals(t *testing.T) {
	r, _ := newWritesRig(t)
	withPlan(r)
	now := time.Now()
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: kernel.Task{ID: "t-other", Kind: "agent", Status: "queued", Repository: "sf/other", IssueNumber: 3}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-adm", Kind: "agent", Status: "queued", Repository: "sf/code", IssueNumber: 35, AdmittedAt: &now}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-rev", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 36}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-clo", Kind: "agent", Status: "closing", Repository: "sf/code", IssueNumber: 37}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-mer", Kind: "agent", Status: "merged", Repository: "sf/code", IssueNumber: 38}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-wh", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 39}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-wp", Kind: "agent", Status: "waiting-poster", Repository: "sf/code", IssueNumber: 41}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-wi", Kind: "agent", Status: "waiting-image", Repository: "sf/code", IssueNumber: 42}})
	r.tasks.mu.Unlock()
	ck, s := r.loggedIn(t)
	before := r.events.count()
	rec := r.do(post("/tasks/t-k1/resolve", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "action": {factoryd.AnswerHold},
		"hold_card.release": {"#33"}, "hold_card.note": {"needs the lone card"}}), ck)
	equal(t, "the Hold button", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/?project=ai-software-factory-code"})
	equal(t, "the hold", *holdOf(r, "t-k1"), kernel.CardHold{Reason: "needs the lone card", Release: "t-d", By: "sebastian"})
	checkRows(t, r.events, before, wantRow{kind: kernel.EventCardHeld, repo: "sf/code", taskID: "t-k1", detail: map[string]any{"reason": "needs the lone card", "release": int64(33)}})

	if err := r.tasks.AddTaskDeps(t.Context(), "t-d2", []string{"t-k2"}); err != nil {
		t.Fatal(err)
	}
	a := actor{s: s, via: kernel.ViaButton}
	for _, tc := range []struct {
		id, release, reason string
		code                int
		want                string
	}{
		{"t-rev", "", "x", http.StatusConflict,
			"Card #36 is in review: its checks decide it now, and it ends or goes back to work without you. Hold it once it runs again, or end it."},
		{"t-clo", "", "x", http.StatusConflict,
			"Card #37 is closing: its checks decide it now, and it ends or goes back to work without you. Hold it once it runs again, or end it."},
		{"t-mer", "", "x", http.StatusConflict,
			"Card #38 is merged: its checks decide it now, and it ends or goes back to work without you. Hold it once it runs again, or end it."},
		{"t-wh", "", "x", http.StatusConflict, "Card #39 waits for an answer and holds no work slot, so a hold frees nothing: answer it, or end it."},
		{"t-wp", "", "x", http.StatusConflict, "Card #41 waits for an answer and holds no work slot, so a hold frees nothing: answer it, or end it."},
		{"t-wi", "", "x", http.StatusConflict, "Card #42 waits for an answer and holds no work slot, so a hold frees nothing: answer it, or end it."},
		{"t-adm", "", "x", http.StatusConflict, "Card #35 took its turn and starts now: close it, or hold it once it runs."},
		{"t-k2", "", "  ", http.StatusBadRequest, "a reason of up to 300 characters is required: the board shows it on the held card"},
		{"t-k2", "", strings.Repeat("ü", 301), http.StatusBadRequest, "a reason of up to 300 characters is required: the board shows it on the held card"},
		{"t-k2", "30", "x", http.StatusConflict,
			"#30 is a plan, which is done once it files its cards, before their work lands, so it would release the hold too early: name the plan's last card, the one whose merge lands its work."},
		{"t-d", "t-k1", "x", http.StatusConflict,
			"#31 waits on #33, through its dependencies or a hold, so a hold of #33 until #31 lands would keep both from starting: name another card, or hold #33 with none."},
		{"t-k2", "34", "x", http.StatusConflict,
			"#34 waits on #32, through its dependencies or a hold, so a hold of #32 until #34 lands would keep both from starting: name another card, or hold #32 with none."},
		{"t-k2", "t-k2", "x", http.StatusBadRequest, "#32 cannot release its own hold: name another card, or hold it with none."},
		{"t-k2", "7", "x", http.StatusConflict, "#7 is done already, so it would release the hold at once: hold #32 with no release card, or name a card that has not ended."},
		{"t-k2", "t-f", "x", http.StatusConflict, "#31 ended failed, so it would never release the hold: name a card that has not ended, or hold #32 with none."},
		{"t-k2", "99", "x", http.StatusNotFound, "There is no card #99 in this project: a release card is a card of #32's project."},
		{"t-k2", "t-other", "x", http.StatusNotFound, "There is no card t-other in this project: a release card is a card of #32's project."},
	} {
		_, err := r.c.doHoldCard(t.Context(), a, tc.id, tc.release, tc.reason)
		var no *refusal
		if !errors.As(err, &no) || no.status != tc.code || no.msg != tc.want {
			t.Errorf("hold %s on %q = %v, want %d %q", tc.id, tc.release, err, tc.code, tc.want)
		}
	}
	_, err := r.c.doReleaseHold(t.Context(), a, "t-k2")
	var no *refusal
	if want := "Card #32 is not on hold, so there is nothing to release: `hold_card` puts a queued or running card on hold."; !errors.As(err, &no) || no.msg != want {
		t.Errorf("the release of a card on no hold = %v, want %q", err, want)
	}
	if holdOf(r, "t-k2") != nil || r.events.count() != before+1 {
		t.Fatalf("a refused hold wrote: t-k2's hold %+v, %d rows", holdOf(r, "t-k2"), r.events.count()-before)
	}

	// the board names the answer that fits a held card by its label, and the
	// agent's door by the key it types
	rec = r.do(post("/tasks/t-k1/plan/changes", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "text": {"cut it"}}), ck)
	equal(t, "the board's plan press on a held card", []any{rec.Code, rec.Body.String()}, []any{http.StatusConflict,
		"Card #31 waits for a free work slot, in filing order, not a plan card: it is on hold until a human releases it with “Release the hold”.\n"})
	held, _, _ := r.tasks.Task(t.Context(), "t-k1")
	if err := wrongState(held, capFacts{}, "a running session"); !errors.As(err, &no) ||
		no.msg != "Card #31 waits for a free work slot, in filing order, not a running session: it is on hold until a human releases it with `release_hold`." {
		t.Errorf("the agent's door on a held card = %v", err)
	}

	rec = r.do(post("/tasks/t-k1/resolve", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "action": {factoryd.AnswerRelease}}), ck)
	equal(t, "the Release button", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/?project=ai-software-factory-code"})
	if h := holdOf(r, "t-k1"); h != nil {
		t.Fatalf("the hold stands after the release: %+v", h)
	}
	checkRows(t, r.events, before, wantRow{kind: kernel.EventCardHeld, repo: "sf/code", taskID: "t-k1"},
		wantRow{kind: kernel.EventCardHoldEnded, repo: "sf/code", taskID: "t-k1", detail: map[string]any{"reason": "needs the lone card"}})

	// a closed card's hold holds nothing, so Release refuses it
	r.tasks.mu.Lock()
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == "t-d2" {
			r.tasks.tasks[i].Status, r.tasks.tasks[i].Hold = "closed", &kernel.CardHold{Reason: "after the review", By: "sebastian"}
		}
	}
	r.tasks.mu.Unlock()
	if _, err := r.c.doReleaseHold(t.Context(), a, "t-d2"); !errors.As(err, &no) ||
		no.msg != "Card #34 is not on hold, so there is nothing to release: `hold_card` puts a queued or running card on hold." {
		t.Errorf("the release of a closed card = %v, want the refusal", err)
	}
	// the reason counts characters, as the form's maxlength does
	long := strings.Repeat("ü", 300)
	if _, err := r.c.doHoldCard(t.Context(), a, "t-k2", "", long); err != nil || holdOf(r, "t-k2") == nil || holdOf(r, "t-k2").Reason != long {
		t.Fatalf("a hold with 300 characters, 600 bytes = %v, hold %+v; want it taken", err, holdOf(r, "t-k2"))
	}
}

// startedCards adds a running card #50, a card #51 queued to resume and a
// card #52 whose hold the store keeps, all of plan-less project sf/code.
func startedCards(r *rig) {
	then := time.Now().Add(-time.Hour)
	r.tasks.mu.Lock()
	defer r.tasks.mu.Unlock()
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Track: policy.TrackDirect, Process: "spec", Repository: "sf/code", IssueNumber: 50, Objective: "Add the cache."}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-res", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Process: "spec", Repository: "sf/code", IssueNumber: 51,
			Objective: "Add the index.", AdmittedAt: &then, ResumedAt: &then, Hold: &kernel.CardHold{Reason: "out of the way", By: "sebastian"}}})
}

// A writer's press on a running card hands the seam the reason and the
// writer's login. The session took the stop: the answer says it stops, and
// the row carries stopped.
func TestHoldARunningCardFromTheBoard(t *testing.T) {
	r, _ := newWritesRig(t)
	withPlan(r)
	startedCards(r)
	r.holdStopped = true
	ck, s := r.loggedIn(t)
	before := r.events.count()
	rec := r.do(post("/tasks/t-run/resolve", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "action": {"hold_card/started"},
		"hold_card/started.note": {"out of the way"}}), ck)
	equal(t, "the Put on hold button", []any{rec.Code, rec.Header().Get("Location")}, []any{http.StatusSeeOther, "/?project=ai-software-factory-code"})
	said, err := r.c.doHoldCard(t.Context(), actor{s: s, via: kernel.ViaButton}, "t-run", "", "out of the way")
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "the answer", said, "#50 stops its session, keeps its work and waits in Queued until a human releases it.")
	equal(t, "the seam", r.holdCalls, []string{"t-run||out of the way|sebastian", "t-run||out of the way|sebastian"})
	wantHeld := wantRow{kind: kernel.EventCardHeld, repo: "sf/code", taskID: "t-run", detail: map[string]any{"reason": "out of the way", "stopped": true}}
	checkRows(t, r.events, before, wantHeld, wantHeld)
}

// A press waits for the live session to take its stop: past the server's
// write timeout the press still answers.
func TestAHoldPressOutlivesTheWriteTimeout(t *testing.T) {
	r, _ := newWritesRig(t)
	withPlan(r)
	startedCards(r)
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

// A plan's close waives its open criteria, which the human drops.
// At autonomous, a typed line that asks nothing of the kind and the model's close yield a
// proposal and no close. The human's press closes it as the approver. A plan with no open criterion closes at once.
func TestAPlansCloseWaivesOnlyOnTheHumansPress(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAutonomous}}
	crit := factoryd.Plan{Round: 2, Criteria: []factoryd.PlanCriterion{{ID: "k1", Kind: factoryd.CriterionInvariant},
		{ID: "k2", Kind: factoryd.CriterionInvariant}, {ID: "k3", Kind: factoryd.CriterionInvariant}},
		Cards: []factoryd.PlanCard{{Key: "int", Role: kernel.RoleIntegration}}}
	critJSON, err := json.Marshal(crit)
	if err != nil {
		t.Fatal(err)
	}
	r.tasks.mu.Lock()
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: kernel.Task{ID: "t-lr", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 51, Objective: "Build the links."}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-lr-int", Kind: "agent", Status: "merged", MergeCommit: "abc", Source: kernel.SourcePlan, Parent: "t-lr", PlanKey: "int",
			Repository: "sf/code", IssueNumber: 52, Objective: "Integrate."}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-br", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 50, Objective: "Build the stats."}})
	r.tasks.plans = map[string][]factoryd.PlanRevision{
		"t-lr": {{TaskID: "t-lr", Revision: 1, Plan: critJSON}},
		"t-br": {{TaskID: "t-br", Revision: 1, Plan: json.RawMessage(`{"round": 1, "outline": ["the console"]}`)}}}
	r.tasks.criteria = map[string][]factoryd.CriterionVerdict{"t-lr-int": {{Criterion: "k1", Verdict: "met", Source: "review", Kind: factoryd.CriterionInvariant}}}
	r.tasks.mu.Unlock()
	// the integration card merged at the head its criteria gate judged
	r.events.mu.Lock()
	r.events.rows = append(r.events.rows,
		kernel.Event{TaskID: "t-lr-int", Kind: kernel.EventCriteriaJudged, Detail: map[string]any{"head": "h-lr"}},
		kernel.Event{TaskID: "t-lr-int", Kind: kernel.EventPullRequestMerged, Detail: map[string]any{"by": factoryd.MergeUser, "head": "h-lr"}})
	r.events.mu.Unlock()
	if open, err := factoryd.PlanOpenCriteria(t.Context(), planReader{r.c.cfg.Tasks, r.c.cfg.Events}, "t-lr", crit); err != nil || len(open) != 2 {
		t.Fatalf("plan #51's open criteria = %v, %v; want k2 and k3", open, err)
	}
	var closes []string
	r.c.cfg.CheckClosePlan = func(_ context.Context, id, _, _ string, approver bool) error {
		if id == "t-lr" && !approver {
			return factoryd.ErrNotApprover
		}
		return nil
	}
	r.c.cfg.CloseHeldPlan = func(_ context.Context, id, by, note string, approver bool) (int, string, bool, error) {
		waived := map[string]int{"t-lr": 2}[id]
		if waived > 0 && !approver {
			return 0, "", false, factoryd.ErrNotApprover
		}
		closes = append(closes, fmt.Sprintf("%s by %s: %d waived with %q", id, by, waived, note))
		return waived, factoryd.PlanCloseWords(by, note, false), false, nil
	}
	const closeLR = `{"task_id":"t-lr","note":"moved to the rebuild"}`

	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	g.replies = [][]string{{call(1, "close", closeLR)}, {say("I asked them.")}}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_ask", "Plan #51 failed.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	var result string
	for _, m := range rows {
		for _, c := range m.ToolCalls {
			result = c.Result
		}
	}
	if !strings.HasPrefix(result, "Asked the human. This turn ends. Pressing “Do it” runs Close a card") || len(closes) != 0 {
		t.Fatalf("the wake's close = %q, closes %q; want an ask that binds it and no close", result, closes)
	}

	ck, s := r.loggedIn(t)
	g.replies = [][]string{{call(1, "close", closeLR)}, {say("I proposed it.")}}
	_, events, tokens := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"how is plan #51?"}})
	if len(tokens) != 1 || len(closes) != 0 || !strings.HasPrefix(events[0], `proposal {"arguments":`+closeLR) {
		t.Fatalf("the typed line's close: stream %q, closes %q; want one proposal and no close", events, closes)
	}
	_, events, _ = chatPost(t, r, ck, s, chatPath+"/proposals/"+tokens[0], nil)
	closed := "Closed plan #51: its open criteria are waived."
	equal(t, "the press", events, ran("close", closeLR, closed))
	equal(t, "the closes", closes, []string{`t-lr by sebastian: 2 waived with "moved to the rebuild"`})

	const closeBR = `{"task_id":"t-br","note":"done"}`
	g.replies = [][]string{{call(1, "close", closeBR)}, {say("Closed.")}}
	_, events, _ = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"close plan #50"}})
	equal(t, "the close of a plan with none open", events, []string{
		`tool {"arguments":` + closeBR + `,"duration_ms":0,"name":"close","result":"Closed plan #50."}`,
		`applied {"result":"Closed plan #50.","tool":"close"}`, `text {"text":"Closed."}`, `done {}`})
	equal(t, "the closes", closes, []string{`t-lr by sebastian: 2 waived with "moved to the rebuild"`, `t-br by sebastian: 0 waived with "done"`})
}
