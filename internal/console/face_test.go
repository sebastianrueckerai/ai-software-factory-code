package console

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// faceOf is the face of card id: the first card article in section that
// carries its id. An escalation article shares the face's data-card, so
// the face's own match is the one with a place.
func faceOf(t *testing.T, section, id string) string {
	t.Helper()
	i := strings.Index(section, `data-card="`+id+`" data-place="`)
	if i < 0 {
		i = strings.Index(section, `data-card="`+id+`"`)
	}
	if i < 0 {
		t.Fatalf("card %s missing:\n%s", id, section)
	}
	start := strings.LastIndex(section[:i], "<article")
	return section[start : i+strings.Index(section[i:], "</article>")]
}

// From 80 percent of its budget, to the cent, a card's foot warns with the
// sign and the words; below it, and without a budget, the foot shows no
// money, which the card's life holds.
func TestCardFaceSpend(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set("",
		kernel.Task{ID: "t-low", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "low", BudgetEUR: 10, SpentEUR: 7.99},
		kernel.Task{ID: "t-at", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "at 80", BudgetEUR: 10, SpentEUR: 8},
		kernel.Task{ID: "t-cents", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "at 80 in floats", BudgetEUR: 3, SpentEUR: 2.4},
		kernel.Task{ID: "t-none", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "no budget"})
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	const near = `<span class="it flag">⚠ near its budget</span>`
	for _, id := range []string{"t-at", "t-cents"} {
		if face := faceOf(t, body, id); !strings.Contains(face, near) {
			t.Errorf("%s lacks %s:\n%s", id, near, face)
		}
	}
	for _, id := range []string{"t-low", "t-none"} {
		if face := faceOf(t, body, id); strings.Contains(face, "near its budget") || strings.Contains(face, "€") {
			t.Errorf("%s shows money on its face:\n%s", id, face)
		}
	}
	if drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-low/drawer?tab=overview", nil), ck).Body.String(); !strings.Contains(drawer, `<span class="mono">7.99 of 10.00 EUR, 80 percent</span></p>`) {
		t.Errorf("the card's life lacks the spend under 80 percent:\n%s", drawer)
	}
}

// The near-budget flag counts the holds: 3.80 settled of 5.00 is 76
// percent, under the 80 percent line, and 3.80 with a 0.40 hold is 84
// percent, over it.
func TestNearBudgetNetsHolds(t *testing.T) {
	r := newRig(t)
	held := kernel.Task{ID: "t-held", Kind: "agent", Status: "running", Repository: "sf/code", BudgetEUR: 5, SpentEUR: 3.8, HeldEUR: 0.4}
	settled := held
	settled.ID, settled.HeldEUR = "t-settled", 0
	if !r.c.card(held).NearBudget {
		t.Error("4.20 of 5.00 with the hold is not near its budget")
	}
	if r.c.card(settled).NearBudget {
		t.Error("3.80 of 5.00 with no hold is near its budget")
	}
}

// The card's money nets the gateway's holds, the figure its caps and
// floor count: 4.50 settled and 0.40 held of 5.00 warns on the face and
// on the opened card's head, and its life shows 4.90 spent.
func TestBoardLeftNetsHolds(t *testing.T) {
	r := fundRig(t)
	r.tasks.set("", kernel.Task{ID: "t-e", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 13, Objective: "Use a replica?",
		BudgetEUR: 5, SpentEUR: 4.5, HeldEUR: 0.4, ModelAlias: "factory/small"})
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if face, want := faceOf(t, body, "t-e"), `<span class="it flag">⚠ near its budget</span>`; !strings.Contains(face, want) {
		t.Errorf("the face lacks %s:\n%s", want, face)
	}
	drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-e/drawer?tab=overview", nil), ck).Body.String()
	for _, want := range []string{`<span class="it flag">⚠ near its budget</span>`, `<span class="mono">4.90 of 5.00 EUR, 98 percent</span> ⚠ near its budget`} {
		if !strings.Contains(drawer, want) {
			t.Errorf("the opened card lacks %s:\n%s", want, drawer)
		}
	}
}

// Checks n/n from the newest checks step of the card's timeline, read for
// a card with a pull request that is not final; a final card and one
// without a pull request show none.
func TestCardFaceChecks(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	timeline := []byte(`{"step":"session_start","attempt":1}
{"step":"checks","state":"failure","jobs":[{"name":"test","status":"failure"},{"name":"vet","status":"success"}]}
{"step":"checks","state":"failure","jobs":[{"name":"test","status":"success"},{"name":"vet","status":"success"},{"name":"lint","status":"failure"}]}
{"step":"model_review","verdict":"approve"}
`)
	for _, id := range []string{"t-pr", "t-done", "t-nopr"} {
		r.objects["sessions/"+id+"/timeline.jsonl"] = timeline
	}
	r.objects["sessions/t-skip/timeline.jsonl"] = []byte(`{"step":"checks","state":"success","jobs":[{"name":"test","status":"success"},{"name":"docs","status":"skipped"},{"name":"vet","status":"success"}]}
`)
	r.tasks.set("",
		kernel.Task{ID: "t-pr", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "a pr", PRNumber: 4},
		kernel.Task{ID: "t-done", Kind: "agent", Status: "done", Repository: "sf/code", Objective: "merged", PRNumber: 5},
		kernel.Task{ID: "t-nopr", Kind: "agent", Status: "running", Repository: "sf/code", Objective: "no pr yet"},
		kernel.Task{ID: "t-skip", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "a skipped job", PRNumber: 6})
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if face := faceOf(t, body, "t-pr"); !strings.Contains(face, `<span class="it">2/3 checks</span>`) {
		t.Errorf("the card in review lacks 2/3 checks:\n%s", face)
	}
	if face := faceOf(t, body, "t-skip"); !strings.Contains(face, `<span class="it">2/2 checks</span>`) {
		t.Errorf("the card with a skipped job lacks 2/2 checks:\n%s", face)
	}
	for _, id := range []string{"t-done", "t-nopr"} {
		if face := faceOf(t, body, id); strings.Contains(face, "checks</span>") {
			t.Errorf("%s shows checks:\n%s", id, face)
		}
	}
}

// The face's checks count names the head it judged: a newer push the checks never
// ran on drops the earlier counts, and they return once checks run on that head.
func TestCardFaceChecksNameTheHeadTheyJudged(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	fiveOf := func(commit string) string {
		return `{"step":"checks","commit":"` + commit + `","state":"success","jobs":[` +
			`{"name":"build","status":"success"},{"name":"vet","status":"success"},{"name":"race","status":"success"},` +
			`{"name":"lint","status":"success"},{"name":"docs","status":"success"}]}`
	}
	push := func(commit string) string {
		return `{"step":"pushed","session":"s","branch":"b","commit":"` + commit + `"}`
	}
	start := `{"step":"session_start","attempt":1}`
	r.objects["sessions/t-stale/timeline.jsonl"] = []byte(start + "\n" + push("aaa") + "\n" + fiveOf("aaa") + "\n" + push("bbb") + "\n")
	r.objects["sessions/t-caught-up/timeline.jsonl"] = []byte(start + "\n" + push("aaa") + "\n" + fiveOf("aaa") + "\n" + push("bbb") + "\n" + fiveOf("bbb") + "\n")
	r.objects["sessions/t-no-push/timeline.jsonl"] = []byte(start + "\n" + fiveOf("aaa") + "\n")
	r.tasks.set("",
		kernel.Task{ID: "t-stale", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "a newer push", PRNumber: 4},
		kernel.Task{ID: "t-caught-up", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "checked again", PRNumber: 5},
		kernel.Task{ID: "t-no-push", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "checks only", PRNumber: 6})
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if face := faceOf(t, body, "t-stale"); strings.Contains(face, "checks</span>") {
		t.Errorf("a push the checks never ran on still wears their counts:\n%s", face)
	}
	if face := faceOf(t, body, "t-caught-up"); !strings.Contains(face, `<span class="it">5/5 checks</span>`) {
		t.Errorf("the checks on the newest head lack their 5/5:\n%s", face)
	}
	if face := faceOf(t, body, "t-no-push"); !strings.Contains(face, `<span class="it">5/5 checks</span>`) {
		t.Errorf("checks with no push to be stale against lack their 5/5:\n%s", face)
	}
}

// A waiting card's small card asks the question it waits on, as a
// sentence, never its newest event: in Needs you and in the opened card.
func TestCardFaceWaitingReason(t *testing.T) {
	r, ev := newRigWithEvents(t)
	ck, _ := r.loggedIn(t)
	r.tasks.set(factoryd.AgentAsks+"use a replica or a shard?",
		kernel.Task{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code", Objective: "add the feed", IssueNumber: 12})
	r.openCases = map[string][]factoryd.Case{"t-e": {{ID: 1, TaskID: "t-e", Kind: factoryd.CaseAgentEscalate, Status: factoryd.CaseAtHuman, Problem: "use a replica or a shard?",
		Facts: map[string]any{factoryd.FactAsked: factoryd.AskFacts{Question: "use a replica or a shard?"}}}}}
	if _, err := ev.Record(context.Background(), kernel.Event{Repository: "sf/code", TaskID: "t-e", Kind: kernel.EventCardRetried,
		Actor: "sebastian", Via: kernel.ViaButton, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	five := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if face := faceOf(t, five, "t-e"); !strings.Contains(face, `<strong class="title">Use a replica or a shard?</strong>`) || strings.Contains(face, "card_retried") {
		t.Errorf("Needs you: the waiting card's ask is not its question:\n%s", face)
	}
	if row := escalationOf(t, r, ck, "t-e"); !strings.Contains(row, `<p class="o-question">Use a replica or a shard?</p>`) || strings.Contains(row, "card_retried") {
		t.Errorf("the opened card's ask is not its question:\n%s", row)
	}
}

// Edit the brief: a writer's press answers 303 and stores the why line and summary
// in one row, a title edit changes the issue body alone, and a refused or unchanged
// brief answers 400 and a non-writer 403.
func TestBriefPost(t *testing.T) {
	r, ev := newRigWithEvents(t)
	ck, s := r.loggedIn(t)
	r.tasks.set("", kernel.Task{ID: "t-1", Kind: "agent", Status: "queued", Repository: "sf/code", Objective: "Fix the cache. Then the tests.",
		IssueNumber: 1, BriefUnchecked: true})
	const mark = `<span class="it unchecked">brief not checked</span>`
	if face := faceOf(t, r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(), "t-1"); !strings.Contains(face, mark) {
		t.Fatalf("an unchecked brief shows no mark:\n%s", face)
	}
	brief := func(why, summary string) *httptest.ResponseRecorder {
		return r.do(post("/tasks/t-1/resolve", url.Values{"csrf": {s.csrf}, "action": {"edit_brief"}, "edit_brief.title": {"Fix the cache. Then the tests."},
			"edit_brief.why": {why}, "edit_brief.summary": {summary}}), ck)
	}
	stored := func() kernel.Task {
		k, _, _ := r.tasks.Task(t.Context(), "t-1")
		return k
	}
	before := ev.count()
	if rec := brief("So the board loads at once.", "The cache keeps its entries. A test reads them back."); rec.Code != http.StatusSeeOther || ev.count()-before != 1 {
		t.Fatalf("a brief = %d with %d rows, want 303 with one: %s", rec.Code, ev.count()-before, rec.Body)
	}
	if k := stored(); k.Why != "So the board loads at once." || k.Summary != "The cache keeps its entries. A test reads them back." || k.BriefUnchecked {
		t.Fatalf("stored %q, %q, unchecked %v", k.Why, k.Summary, k.BriefUnchecked)
	}
	mirror := `/api/v1/repos/sf/code/issues/1 {"body":"Why: So the board loads at once.\n\nSummary: The cache keeps its entries. A test reads them back.\n\n---\n\nIt drops entries."}`
	if !slices.Equal(r.fg.patched, []string{mirror}) {
		t.Fatalf("a title as it stands patched %q, want the issue's body alone, opening with the why line and the summary", r.fg.patched)
	}
	if face := faceOf(t, r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(), "t-1"); strings.Contains(face, mark) {
		t.Fatalf("a checked brief still shows the mark:\n%s", face)
	}
	if rec := brief("So the board loads at once.", "The cache keeps its entries. A test reads them back."); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "The edit changes nothing") {
		t.Fatalf("an edit that changes nothing = %d: %s", rec.Code, rec.Body)
	}
	before = ev.count()
	rec := brief("So a plan closes. The waiver goes.", "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "The why line gives the reason in one sentence: who needs this, or which problem it removes.") || ev.count() != before {
		t.Fatalf("a refused brief = %d with %d rows: %s", rec.Code, ev.count()-before, rec.Body)
	}
	if k := stored(); k.Why != "So the board loads at once." {
		t.Fatalf("a refused brief stored the why line %q", k.Why)
	}
	r.repoWriters["sf/code"] = nil
	r.forgetWriters()
	if rec := brief("So it is mine.", ""); rec.Code != http.StatusForbidden || ev.count() != before {
		t.Fatalf("a non-writer's brief = %d with %d rows, want 403 and none", rec.Code, ev.count()-before)
	}
}

// A card in Needs you whose brief was filed unchecked says so in its
// small card's band.
func TestCaseFaceMarksAnUncheckedBrief(t *testing.T) {
	r := newRig(t)
	caseCard(r)
	ck, _ := r.loggedIn(t)
	const mark = `<span class="unchecked">brief not checked</span>`
	if c := faceOf(t, r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(), "t-e"); strings.Contains(c, mark) {
		t.Fatalf("a checked brief's case wears the mark:\n%s", c)
	}
	r.tasks.mu.Lock()
	r.tasks.tasks[0].BriefUnchecked = true
	r.tasks.mu.Unlock()
	if c := faceOf(t, r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(), "t-e"); !strings.Contains(c, `<span class="ref">#13</span> <span class="unchecked">brief not checked</span>`) {
		t.Fatalf("an unchecked brief's case lacks the mark in its band:\n%s", c)
	}
}

// escalationOf is the ask block of card id's opened card.
func escalationOf(t *testing.T, r *rig, ck *http.Cookie, id string) string {
	t.Helper()
	return askBlockOf(t, drawer(t, r, ck, id, "overview"))
}

// askBlockOf is the ask block of the opened card in drawer body.
func askBlockOf(t *testing.T, body string) string {
	t.Helper()
	_, ask, ok := strings.Cut(body, `<section class="o-ask"`)
	if !ok {
		t.Fatalf("the opened card holds no ask:\n%s", body)
	}
	ask, _, _ = strings.Cut(ask, "</section>")
	return ask
}

// otherActionsOf is the fold of other actions of the opened card in drawer
// body.
func otherActionsOf(t *testing.T, body string) string {
	t.Helper()
	_, more, ok := strings.Cut(body, `<details class="fold" data-sec="more">`)
	if !ok {
		t.Fatalf("the opened card holds no other actions:\n%s", body)
	}
	more, _, _ = strings.Cut(more, "</details>")
	return more
}

// A needs-you card offers one answer per agent choice, each a form to the resolve
// endpoint, and none without choices. A click is one answer: the choice posted on
// the issue as the human, one row, and a 303 to the filtered board.
func TestNeedsYouCardAnswersWithAChoice(t *testing.T) {
	r, ev := newRigWithEvents(t)
	r.tasks.tasks = []factoryd.BoardTask{
		{Task: kernel.Task{ID: "t-ch", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13, Objective: "add the feed"},
			Escalation: "The agent asks: a replica or a shard?", Choices: []string{"a replica", "a shard", "both"}},
		{Task: kernel.Task{ID: "t-plain", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 14, Objective: "pick a port"},
			Escalation: "The agent asks: which port?"},
	}
	ck, s := r.loggedIn(t)
	board := r.do(httptest.NewRequest(http.MethodGet, "/?project=ai-software-factory-code", nil), ck).Body.String()
	if face := faceOf(t, board, "t-ch"); !strings.Contains(face, `<strong class="title">A replica or a shard?</strong>`) ||
		!strings.Contains(face, `<a class="others" href="#card=ai-software-factory-code/13">5 answers ›</a>`) || strings.Contains(face, "<form") {
		t.Errorf("the small card of t-ch =\n%s\nwant its ask and the five answers on its page behind the open: three choices, the wait and the card's end", face)
	}
	esc := escalationOf(t, r, ck, "t-ch")
	if !strings.Contains(esc, `<p class="o-question">A replica or a shard?</p>`) {
		t.Errorf("the escalation of t-ch lacks its question:\n%s", esc)
	}
	for _, choice := range []string{"a replica", "a shard", "both"} {
		want := `<form method="post" action="/tasks/t-ch/resolve" hx-post="/tasks/t-ch/resolve" class="answer" data-answer="say:` + choice + `" data-to="running">` +
			`<input type="hidden" name="csrf" value="` + s.csrf + `"><input type="hidden" name="case_id" value="1"><input type="hidden" name="action" value="say:` + choice + `">` +
			"\n" + `<button type="submit" class="pick">` + choice + `</button>`
		if !strings.Contains(esc, want) {
			t.Errorf("the escalation of t-ch lacks the answer %q as its own send:\n%s", choice, esc)
		}
	}
	if n := strings.Count(esc, `name="action" value="say:`); n != 3 {
		t.Errorf("t-ch offers %d answers of the agent, want 3", n)
	}
	if plain := escalationOf(t, r, ck, "t-plain"); strings.Contains(plain, `value="say:`) ||
		!strings.Contains(plain, `data-press="continue/own_words">Answer in my words</button>`) ||
		!strings.Contains(plain, `name="continue/own_words.note" rows="2" maxlength="4000" placeholder="The answer the agent needs" required hx-preserve>`) {
		t.Errorf("the escalation of t-plain =\n%s\nwant no answer of the agent, and the human's own words", plain)
	}

	before := ev.count()
	rec := r.do(post("/tasks/t-ch/resolve", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "q": {"shard"},
		"case_id": {"1"}, "action": {"say:a shard"}}), ck)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?project=ai-software-factory-code&q=shard" {
		t.Fatalf("the choice = %d to %q, want 303 to the filtered board", rec.Code, rec.Header().Get("Location"))
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/13/comments"]; got != "a shard" {
		t.Fatalf("the comment = %q, want the choice", got)
	}
	checkRows(t, ev, before, wantRow{kind: kernel.EventQuestionAnswered, repo: "sf/code", taskID: "t-ch",
		detail: map[string]any{"action": factoryd.ActContinue, "answer": "a shard", "case_id": int64(1), "comment": int64(1)}})
}

// A shaped question's small card holds the case's ask and suggested answer, never
// the raw question. The opened card holds the answers, and a run that has not
// taken them shows a warning above.
func TestNeedsYouCardRendersTheShapedQuestion(t *testing.T) {
	question := &factoryd.HumanQuestion{
		Ask:            "The call cap is reached: 4 calls of 4, 1.50 EUR of 6.00 EUR left. Which way on?",
		Why:            "the session cap is reached: every finding sent to a human returns unacted",
		Info:           "A grant buys one more session on this card. Park holds the card for a person to work with.",
		Recommendation: "Grant one session",
		Source:         "the factory question",
		Choices: []factoryd.QuestionChoice{
			{Value: "grant", Label: "Grant one session"},
			{Value: "park", Label: "Park it"},
			{Value: "close", Label: "Close the card"},
		},
	}
	page := func(bt factoryd.BoardTask, url string, held bool) string {
		r, _ := newRigWithEvents(t)
		r.tasks.tasks = []factoryd.BoardTask{bt}
		r.openCases = map[string][]factoryd.Case{}
		if held {
			r.openCases = map[string][]factoryd.Case{"t-q": {{ID: 1, TaskID: "t-q", Kind: factoryd.CaseSessionCap, Status: factoryd.CaseAtHuman, Problem: question.Ask,
				Facts: roomyFacts(nil)}}}
			r.caseAsks = map[int64]factoryd.CaseAsk{1: {At: time.Now(), Detail: map[string]any{"recommendation": question.Recommendation, "recommended_by": "the factory question",
				"preselected": map[string]any{"action": factoryd.ActExtend}}}}
		}
		ck, _ := r.loggedIn(t)
		return r.do(httptest.NewRequest(http.MethodGet, url, nil), ck).Body.String()
	}
	bt := factoryd.BoardTask{Task: kernel.Task{ID: "t-q", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 15, Objective: "add the feed"},
		Escalation: "the session cap is reached: every finding sent to a human returns unacted", Question: question}
	// the small card asks the register's ask and suggests its pick, which
	// asks how many sessions, so it opens the card rather than sends
	face := faceOf(t, page(bt, "/?project=ai-software-factory-code", true), "t-q")
	for _, want := range []string{
		`<strong class="title">The card used all 3 sessions. How should it go on?</strong>`,
		`<a class="pick-link" href="#card=ai-software-factory-code/15:press=extend">Give more room</a>`,
		`<span class="by">factory question&#39;s pick</span><span class="others">or <a href="#card=ai-software-factory-code/15">2 others ›</a></span>`,
	} {
		if !strings.Contains(face, want) {
			t.Errorf("the small card lacks %q:\n%s", want, face)
		}
	}
	for _, bulky := range []string{"<form", `<pre class="reason detail">`, "every finding sent to a human returns unacted", "Grant one session"} {
		if strings.Contains(face, bulky) {
			t.Errorf("the small card carries %q, which belongs to the opened card:\n%s", bulky, face)
		}
	}
	esc := askBlockOf(t, page(bt, "/cards/t-q/drawer?tab=overview", true))
	for _, want := range []string{
		`<p class="o-question">The card used all 3 <span class="term">sessions</span>. How should it go on?</p>`,
		`class="answer suggested" data-answer="extend" data-to="running">`,
		`<p class="o-by">suggested by the factory question: <span class="quote">Grant one session</span></p>`,
		`data-press="extend">Give more room</button>`,
		`data-press="note">Not now</button>`,
		`data-press="close">End the card</button>`,
	} {
		if !strings.Contains(esc, want) {
			t.Errorf("the opened card lacks %q:\n%s", want, esc)
		}
	}
	if strings.Contains(esc, `name="answer" value=`) || strings.Contains(esc, `name="value"`) || strings.Contains(esc, "Park it") {
		t.Errorf("the case's card offers the old choices as buttons:\n%s", esc)
	}
	// a card no case holds asks nothing on its opened card: the factory
	// writes no ask without its case, so a stored question there is no ask
	drawer := page(bt, "/cards/t-q/drawer?tab=overview", false)
	if strings.Contains(drawer, `class="o-ask"`) || strings.Contains(drawer, "/tasks/t-q/answer") || strings.Contains(drawer, "Park it") {
		t.Errorf("the opened card of a card no case holds asks:\n%s", drawer)
	}

	bt.AnswersPending = 2
	held := page(bt, "/cards/t-q/drawer?tab=overview", true)
	if !strings.Contains(held, `<p class="o-sent liveness" role="status">This card holds answers its run has not taken.`) {
		t.Errorf("the card with pending answers carries no liveness warning:\n%s", held)
	}
	if esc := askBlockOf(t, held); !strings.Contains(esc, `name="action" value="note"`) {
		t.Errorf("the card with pending answers lost its answers:\n%s", esc)
	}
}

// A card that asks closes without a browser confirm: its small card holds
// no close, and End the card on the opened card is an answer of its own,
// whose Send closes the card with the note, if any.
func TestAskingCardClosesOnANoteWithoutAConfirm(t *testing.T) {
	r, _ := newRigWithEvents(t)
	r.tasks.tasks = []factoryd.BoardTask{
		{Task: kernel.Task{ID: "t-idle", Kind: "human", Status: "waiting-human", Repository: "sf/code", IssueNumber: 41, Objective: "Pick the next work."},
			Escalation: "The board is idle and main is green. What should I start or improve next?"},
		{Task: kernel.Task{ID: "t-q", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 42, Objective: "the feed"},
			Escalation: "the session cap is reached",
			Question: &factoryd.HumanQuestion{Ask: "The call cap is reached. Which way on?", Why: "the session cap is reached",
				Choices: []factoryd.QuestionChoice{{Value: "park", Label: "Park it"}, {Value: "close", Label: "End the card"}}}},
	}
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project=ai-software-factory-code", nil), ck).Body.String()
	for _, id := range []string{"t-idle", "t-q"} {
		if face := faceOf(t, body, id); strings.Contains(face, "hx-confirm") || strings.Contains(face, "/close") {
			t.Errorf("the small card of %s carries a close:\n%s", id, face)
		}
	}
	if q := escalationOf(t, r, ck, "t-q"); !strings.Contains(q, `<input type="hidden" name="action" value="close">`+"\n"+
		`<button type="button" class="pick" aria-expanded="false" aria-controls="f-t-q-1-close-note-set" data-press="close">End the card</button>`) {
		t.Errorf("the question's End the card is no answer of its own:\n%s", q)
	}
	for _, id := range []string{"t-idle", "t-q"} {
		drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/"+id+"/drawer?tab=overview", nil), ck).Body.String()
		if strings.Contains(drawer, "hx-confirm") {
			t.Errorf("the drawer of %s asks the browser to confirm a close:\n%s", id, drawer)
		}
	}
}

// The shaped buttons route by value: park or keep waiting settles the case with the
// label posted as the answer, and a typed answer that repeats a button's words takes its route.
func TestNeedsYouCardRoutesTheValue(t *testing.T) {
	question := func() *factoryd.HumanQuestion {
		return &factoryd.HumanQuestion{
			Ask:  "The card's spend is above the policy's bound: 0.90 EUR of the 6.00 EUR budget. Which way on?",
			Why:  "the card's spend is above the policy's bound: sessions bought on now would overrun the card's budget",
			Info: "Fund raises the card's budget. Park holds it. Keep waiting holds it and waits for the budget's next window.",
			Choices: []factoryd.QuestionChoice{
				{Value: "fund", Label: "Fund the card"},
				{Value: "park", Label: "Park it"},
				{Value: "keep_waiting", Label: "Wait for the window"},
			},
		}
	}
	setup := func(t *testing.T) (*rig, *fakeEvents, *http.Cookie, *session) {
		r, ev := newRigWithEvents(t)
		r.tasks.tasks = []factoryd.BoardTask{{Task: kernel.Task{ID: "t-q", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 15, Objective: "add the feed"},
			Escalation: "the card's spend is above the policy's bound", Question: question()}}
		ck, s := r.loggedIn(t)
		return r, ev, ck, s
	}
	before := 0
	r, ev, ck, s := setup(t)
	before = ev.count()
	rec := r.do(post("/tasks/t-q/answer", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"},
		"answer": {"Park it"}, "value": {"park"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the park = %d %q, want 303", rec.Code, rec.Body.String())
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/15/comments"]; got != "Park it" {
		t.Fatalf("the park posted %q, want the label as the answer", got)
	}
	checkRows(t, ev, before, wantRow{kind: kernel.EventQuestionAnswered, repo: "sf/code", taskID: "t-q",
		detail: map[string]any{"action": factoryd.ActSettle, "answer": "Park it", "case_id": int64(1), "comment": int64(1)}})
	got, _ := actedOnce(t, r)
	equal(t, "the park", got.Res, factoryd.Resolution{Action: factoryd.ActSettle, Args: map[string]any{"park": factoryd.AnswerPark}, Note: "Park it"})

	r, ev, ck, s = setup(t)
	before = ev.count()
	if rec := r.do(post("/tasks/t-q/answer", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"},
		"answer": {"Wait for the window"}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the typed label = %d %q, want 303", rec.Code, rec.Body.String())
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/15/comments"]; got != "Wait for the window" {
		t.Fatalf("the typed label posted %q, want the label as the answer", got)
	}
	checkRows(t, ev, before, wantRow{kind: kernel.EventQuestionAnswered, repo: "sf/code", taskID: "t-q",
		detail: map[string]any{"action": factoryd.ActSettle, "answer": "Wait for the window", "case_id": int64(1), "comment": int64(1)}})
	got, _ = actedOnce(t, r)
	equal(t, "the typed label", got.Res, factoryd.Resolution{Action: factoryd.ActSettle, Args: map[string]any{"park": factoryd.AnswerKeepWaiting}, Note: "Wait for the window"})

	r, ev, ck, s = setup(t)
	before = ev.count()
	if rec := r.do(post("/tasks/t-q/answer", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"},
		"answer": {"hold the card until the roadmap names it"}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the typed answer = %d %q, want 303", rec.Code, rec.Body.String())
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/15/comments"]; got != "hold the card until the roadmap names it" {
		t.Fatalf("the typed answer posted %q", got)
	}
	checkRows(t, ev, before, wantRow{kind: kernel.EventQuestionAnswered, repo: "sf/code", taskID: "t-q",
		detail: map[string]any{"action": factoryd.ActContinue, "answer": "hold the card until the roadmap names it", "case_id": int64(1), "comment": int64(1)}})

	// past a raised cap the fund answer posts like any answer, the label
	// retrying the card; the card holds no budget refusal here
	r, ev, ck, s = setup(t)
	before = ev.count()
	if rec := r.do(post("/tasks/t-q/answer", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"},
		"answer": {"Fund one more session"}}), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the fund answer = %d %q, want 303", rec.Code, rec.Body.String())
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/15/comments"]; got != "Fund one more session" {
		t.Fatalf("the fund answer posted %q", got)
	}
	checkRows(t, ev, before, wantRow{kind: kernel.EventQuestionAnswered, repo: "sf/code", taskID: "t-q",
		detail: map[string]any{"action": factoryd.ActContinue, "answer": "Fund one more session", "case_id": int64(1), "comment": int64(1)}})
}

// A typed answer that matches no choice is not an answer: its words go to the
// human's chat as a user row naming the card, nothing is posted on the issue, and
// the human lands on the chat page.
func TestNeedsYouFreeAnswerGoesToTheChat(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.tasks.tasks = []factoryd.BoardTask{{Task: kernel.Task{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 13, Objective: "Use a replica?"},
		Question: &factoryd.HumanQuestion{Ask: "The session hit its cap. Which way on?", Choices: []factoryd.QuestionChoice{
			{Value: "fund", Label: "Fund one more session"}, {Value: "park", Label: "Park it"}}}}}
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{say("I read the card and answer with my own judgement.")}}
	rec := r.do(post("/tasks/t-e/answer", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"},
		"answer": {"use your own judgement on the replica"}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the typed answer = %d %q, want 303", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != chatPath {
		t.Fatalf("the typed answer lands on %q, want the chat %q", got, chatPath)
	}
	if got := r.fg.comments["/api/v1/repos/sf/code/issues/13/comments"]; got != "" {
		t.Fatalf("the typed answer posted %q, want no comment", got)
	}
	var msgs []factoryd.ChatMessage
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		chat.mu.Lock()
		msgs = slices.Clone(chat.msgs["sf/code "+s.user])
		chat.mu.Unlock()
		if len(msgs) >= 2 {
			break
		}
	}
	if len(msgs) < 2 {
		t.Fatalf("the chat holds %d rows, want the member's words and the turn's answer: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[0].Content != "About card #13 (t-e): use your own judgement on the replica" {
		t.Fatalf("the member's row = %+v", msgs[0])
	}
	if msgs[1].Role != "assistant" {
		t.Fatalf("the turn's row = %+v", msgs[1])
	}
}

func humanAsk(id string, issue int64, choices ...factoryd.QuestionChoice) factoryd.BoardTask {
	return factoryd.BoardTask{Task: kernel.Task{ID: id, Kind: "human", Status: "waiting-human", Repository: "sf/code", IssueNumber: issue,
		Objective: "Which store?"},
		Escalation: "Which store keeps the snapshots?",
		Question: &factoryd.HumanQuestion{Ask: "Which store keeps the snapshots?", Why: "Two stores fit.", Info: "Postgres is shared, SQLite is local.",
			Recommendation: "Postgres", Source: "the agent", Choices: choices}}
}

// A human card's go and done choices take it off the board and post to
// the answer route; park keeps it.
func TestAHumanCardChoicesLeaveTheBoardOrStay(t *testing.T) {
	r := newRig(t)
	r.tasks.tasks = []factoryd.BoardTask{humanAsk("t-hq", 51, factoryd.QuestionChoice{Value: "go", Label: "Have the factory do it"},
		factoryd.QuestionChoice{Value: "park", Label: "Wait for it"}, factoryd.QuestionChoice{Value: factoryd.AnswerDone, Label: "I did it"})}
	ck, _ := r.loggedIn(t)
	esc := escalationOf(t, r, ck, "t-hq")
	for value, to := range map[string]string{"go": ` data-to="off"`, factoryd.AnswerDone: ` data-to="off"`, "park": ""} {
		if want := `<form method="post" action="/tasks/t-hq/answer" hx-post="/tasks/t-hq/answer" class="answer" data-answer="choice:` + value + `"` + to + `>`; !strings.Contains(esc, want) {
			t.Errorf("the choice %s lacks %s:\n%s", value, want, esc)
		}
	}
	if strings.Contains(esc, `action="/tasks/t-hq/close"`) {
		t.Errorf("a choice posts to the close route:\n%s", esc)
	}
}

// seatApprovalFixture seats the approval fixture of one asking kind on the
// rig: its card on the board, its approval request pending with the spec
// its case's facts carry, a minute old so its wait reads the same on every
// render. The fixture's ask restates the ask its face builds from the
// spec, so the render proves the face shows the ask the request carries.
func seatApprovalFixture(t *testing.T, r *rig, name string) factoryd.Fixture {
	t.Helper()
	fx, err := factoryd.LoadFixture(filepath.Join(boardFixtures, name))
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	c := fx.Card
	status := "in-review"
	if fx.Asks[0].CaseKind == factoryd.ApprovalResource {
		status = "waiting-human"
	}
	task := kernel.Task{ID: c.TaskID, Kind: cmp.Or(c.Kind, "agent"), Track: cmp.Or(c.Track, "direct"), Status: status,
		Repository: c.Repository, IssueNumber: c.Issue, Objective: c.Objective,
		BudgetEUR: c.BudgetEUR, CeilingEUR: c.CeilingEUR, CreatedAt: time.Now().Add(-time.Minute)}
	spec, err := json.Marshal(fx.Cases[0].Facts)
	if err != nil {
		t.Fatalf("marshal %s's spec: %v", name, err)
	}
	q := factoryd.ApprovalRequest{ID: 41, Kind: fx.Asks[0].CaseKind, TaskID: task.ID, Project: task.Repository,
		Status: "pending", Spec: spec, CreatedAt: time.Now().Add(-time.Minute)}
	if q.Kind == factoryd.ApprovalMerge {
		q.PRNumber = 31
	}
	if m, ok := fx.Cases[0].Facts["monthly_eur"].(float64); ok {
		q.MonthlyEUR = &m
	}
	r.tasks.set("", task)
	r.approvals.rows = append(r.approvals.rows, q)
	return fx
}

// approvalFaceOf is the ask and the full brief of card id's opened card in
// body, where its approval is decided and its evidence shown.
func approvalFaceOf(t *testing.T, body, id string) string {
	t.Helper()
	if !strings.Contains(body, `data-opened="`+id+`"`) {
		t.Fatalf("the opened card %s is missing:\n%s", id, body)
	}
	_, brief, _ := strings.Cut(body, `<details class="fold" data-sec="brief">`)
	// the fold ends with its body: a criterion's artifact is a fold inside it
	brief, _, _ = strings.Cut(brief, "</div></details>")
	return askBlockOf(t, body) + brief
}

// The merge and resource requests ask on the opened card: the register's question
// and why, one send per answer, no fund, and the evidence in the full brief.
func TestMergeAndResourceRequestsAskOnTheOpenedCard(t *testing.T) {
	for _, tc := range []struct {
		name, kind, ask, evidence string
		answers                   map[string]string
	}{
		{"board-merge.json", factoryd.ApprovalMerge, "Merge “Shard the feed cache”?",
			`<dt>Model review</dt><dd><span class="quote">adds the shard without changing a read</span></dd>`,
			map[string]string{factoryd.ActApproveMerge: "/tasks/t-board-merge/resolve", factoryd.ActDenyMerge: "/tasks/t-board-merge/resolve",
				factoryd.ActDenyMerge + "/reject": "/tasks/t-board-merge/resolve"}},
		{"board-resource.json", factoryd.ApprovalResource, "Rent a cx33 server for 5 hours at about 0.07 EUR?",
			`<h4>The server</h4><p>cx33, for load-test the feed cache.`,
			map[string]string{factoryd.AnswerApprove: "/approvals/41/approve", factoryd.AnswerDeny: "/approvals/41/deny"}},
	} {
		r, _ := newRigWithEvents(t)
		fx := seatApprovalFixture(t, r, tc.name)
		id := fx.Card.TaskID
		ck, _ := r.loggedIn(t)
		page := drawer(t, r, ck, id, "overview")
		esc := approvalFaceOf(t, page, id)
		if want := `<p class="o-question">` + tc.ask + `</p>`; !strings.Contains(esc, want) {
			t.Errorf("%s: the ask lacks %q:\n%s", tc.name, want, esc)
		}
		if !strings.Contains(esc, tc.evidence) {
			t.Errorf("%s: the full brief lacks %q:\n%s", tc.name, tc.evidence, esc)
		}
		for key, post := range tc.answers {
			if got := answerForm(t, page, key).Action; got != post {
				t.Errorf("%s: the answer %s posts to %s, want %s", tc.name, key, got, post)
			}
		}
		for what, want := range map[string]int{
			`<form `:                len(tc.answers),
			`<span class="effect">`: len(tc.answers),
			"fund":                  0,
			`hx-confirm`:            0,
		} {
			if got := strings.Count(askBlockOf(t, page), what); got != want {
				t.Errorf("%s: %s appears %d times in the ask, want %d", tc.name, what, got, want)
			}
		}
		// the fixture's review carries no verdict, so no one suggests the merge
		if strings.Contains(esc, "suggested") {
			t.Errorf("%s: the ask suggests what no one recommended:\n%s", tc.name, esc)
		}
		key := factoryd.AnswerApprove
		if tc.kind == factoryd.ApprovalMerge {
			key = factoryd.ActApproveMerge
		}
		approve := answerForm(t, page, key)
		if rec := r.do(post(approve.Action, approve.Values), ck); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: the approve = %d: %s", tc.name, rec.Code, rec.Body)
		}
		if a := r.approvals.get(41); a.Status != "approved" {
			t.Errorf("%s: the request is %s, want approved", tc.name, a.Status)
		}
		if tc.kind == factoryd.ApprovalMerge && !slices.Contains(r.fg.calls, "POST /api/v1/repos/sf/code/pulls/31/reviews Bearer access-1") {
			t.Errorf("%s: the approval posted no review: %q", tc.name, r.fg.calls)
		}
	}

	// The same two kinds on the board's case path, seated as production
	// holds them: a merge request's case at the human, once its climb
	// faced it, asks the merge on the case; the store opens no case of its
	// own for a resource request, so the request leads the asks of a card
	// that holds another case.
	for _, tc := range []struct {
		name, ask, post string
	}{
		{"board-merge.json", "Merge “Shard the feed cache”?", `action="/tasks/t-board-merge/resolve"`},
		{"board-resource.json", "Rent a cx33 server for 5 hours at about 0.07 EUR?", `action="/approvals/41/approve"`},
	} {
		r := newRig(t)
		fx := seatApprovalFixture(t, r, tc.name)
		id := fx.Card.TaskID
		kc := factoryd.Case{ID: 1, TaskID: id, Repository: fx.Card.Repository, Status: factoryd.CaseAtHuman, OpenedAt: time.Now().Add(-70 * time.Second)}
		if q := r.approvals.get(41); q.Kind == factoryd.ApprovalMerge {
			k, err := factoryd.RequestCase(q)
			if err != nil {
				t.Fatal(err)
			}
			kc.Kind, kc.Problem, kc.Facts = k.Kind, k.Problem, k.Facts
		} else {
			kc.Kind, kc.Problem, kc.Facts = factoryd.CaseOther, "The run waits on its server.", map[string]any{}
		}
		r.openCases = map[string][]factoryd.Case{id: {kc}}
		ck, _ := r.loggedIn(t)
		face := escalationOf(t, r, ck, id)
		if want := `<p class="o-question">` + tc.ask + `</p>`; !strings.Contains(face, want) || !strings.Contains(face, tc.post) {
			t.Errorf("%s: the case path's ask lacks %q or %s:\n%s", tc.name, want, tc.post, face)
		}
		for _, none := range []string{`<p class="o-question"></p>`, "The case is the", "fund"} {
			if strings.Contains(face, none) {
				t.Errorf("%s: the case path's ask shows %q:\n%s", tc.name, none, face)
			}
		}
	}
}

// A resource request's approve that names another action is refused rather
// than approving, and leaves the request pending; a merge's deny goes
// through its case's door, where it sends the change request.
func TestTheDecideSendRefusesWhatItCannotLand(t *testing.T) {
	r, _ := newRigWithEvents(t)
	fx := seatApprovalFixture(t, r, "board-merge.json")
	ck, s := r.loggedIn(t)
	for _, action := range []string{"deny", "request_changes", "close"} {
		if code := r.do(post("/approvals/3/approve", url.Values{"csrf": {s.csrf}, "action": {action}, "note": {"the shard leaks"}}), ck).Code; code != http.StatusBadRequest {
			t.Errorf("an approve naming %s = %d, want 400", action, code)
		}
	}
	if a := r.approvals.get(3); a.Status != "pending" {
		t.Fatalf("a refused approve left the request %s", a.Status)
	}
	if code := r.do(post("/tasks/"+fx.Card.TaskID+"/resolve", askForm(s.csrf, 41, factoryd.ActDenyMerge, "note", "the shard leaks")), ck).Code; code != http.StatusSeeOther {
		t.Errorf("the deny = %d, want it to send the change request", code)
	}
}

// A factory pull request's merge ask keeps a human's way to close it: its one deny
// is Reject and close, and its send closes the pull request and its card.
func TestFactoryMergeFaceKeepsTheClose(t *testing.T) {
	r, _ := newRigWithEvents(t)
	fx := seatApprovalFixture(t, r, "board-merge.json")
	facts := map[string]any{"factory": true}
	for k, v := range fx.Cases[0].Facts {
		facts[k] = v
	}
	spec, err := json.Marshal(facts)
	if err != nil {
		t.Fatalf("marshal the factory spec: %v", err)
	}
	for i, row := range r.approvals.rows {
		if row.ID == 41 {
			r.approvals.rows[i].Spec = spec
		}
	}
	ck, _ := r.loggedIn(t)
	page := drawer(t, r, ck, fx.Card.TaskID, "overview")
	esc := askBlockOf(t, page)
	if !strings.Contains(esc, `data-press="deny_merge/reject">Reject and close it</button> <span class="effect">Closes the pull request. The card ends.</span>`) {
		t.Errorf("the factory merge ask lacks its close:\n%s", esc)
	}
	if strings.Contains(esc, "Send it back") || strings.Contains(esc, "to its agent") {
		t.Errorf("the factory merge ask offers sending it back to an agent it has not:\n%s", esc)
	}
	reject := answerForm(t, page, "deny_merge/reject")
	reject.Values.Set("deny_merge/reject.note", "the shard leaks")
	if rec := r.do(post(reject.Action, reject.Values), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("the close = %d: %s", rec.Code, rec.Body)
	}
	if !slices.ContainsFunc(r.fg.calls, func(c string) bool {
		return strings.HasPrefix(c, "SIGNAL changes_requested t-board-merge #31 by ")
	}) {
		t.Errorf("the close never reached the pull request: %q", r.fg.calls)
	}
}
