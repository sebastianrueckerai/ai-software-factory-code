package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// withLinkshort adds the project linkshort, which follows process spec, to
// the rig's projects.
func withLinkshort(r *rig) {
	r.projects.rows = append(r.projects.rows, kernel.Project{Name: "linkshort", Repository: "linkshort/linkshort", MergeRule: "human",
		Objects: "factory", Agents: "coder", File: true, GitToken: "t", Process: "spec", Tracks: testProcesses()["spec"].Tracks})
}

// col is the section of the board's column title: from its heading to the
// column's end.
func col(t *testing.T, body, title string) string {
	t.Helper()
	start := strings.Index(body, ">"+title+" <span")
	if start < 0 {
		t.Fatalf("column %q missing", title)
	}
	return body[start : start+strings.Index(body[start:], "</section>")]
}

// as logs user, a writer of the factory's project, in as a further
// session of the rig.
func (r *rig) as(t *testing.T, user string) (*http.Cookie, *session) {
	t.Helper()
	r.fg.mu.Lock()
	r.fg.user = user
	r.fg.mu.Unlock()
	if !slices.Contains(r.repoWriters["sf/code"], user) {
		r.repoWriters["sf/code"] = append(r.repoWriters["sf/code"], user)
		r.forgetWriters()
	}
	return r.loggedIn(t)
}

// planTasks are a spec's plan on linkshort, done (#1), with its cards: #2
// and #3 queued, #4 waiting on #3 and #5, #5 done; a second spec (#6)
// queued on the plan track; and two cards of the code project, #11
// running and #12 queued.
func planTasks() []cardfaces.BoardTask {
	child := func(id string, n int64, status string) kernel.Task {
		return kernel.Task{ID: id, Kind: "agent", Status: status, Track: "direct", Process: "spec", Objective: fmt.Sprintf("card %d", n),
			Repository: "linkshort/linkshort", IssueNumber: n, Source: kernel.SourcePlan, Parent: "t-plan", PlanKey: fmt.Sprintf("k%d", n)}
	}
	return []cardfaces.BoardTask{
		{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Track: "plan", Process: "spec", Objective: "Link shortener",
			Repository: "linkshort/linkshort", IssueNumber: 1}},
		{Task: child("t-c2", 2, "queued")},
		{Task: child("t-c3", 3, "queued")},
		{Task: child("t-c4", 4, "waiting-deps"), WaitingOn: "#3, #5", Dependencies: []cases.DepFact{{TaskID: "t-c3"}, {TaskID: "t-c5"}}},
		{Task: child("t-c5", 5, "done")},
		{Task: kernel.Task{ID: "t-spec2", Kind: "agent", Status: "queued", Track: "plan", Process: "spec", Objective: "Another spec",
			Repository: "linkshort/linkshort", IssueNumber: 6}},
		{Task: kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Track: "direct", Process: "maintenance", Objective: "fix the cache",
			Repository: "sf/code", IssueNumber: 11}},
		{Task: kernel.Task{ID: "t-b", Kind: "agent", Status: "queued", Track: "direct", Process: "maintenance", Objective: "an improvement",
			Repository: "sf/code", IssueNumber: 12}},
	}
}

// planRevision is a stored plan of three cards; factoryd's edges make the
// links API depend on the foundation and the integration on both.
func planRevision(task string, n int, sha string) plans.PlanRevision {
	plan, _ := json.Marshal(plans.Plan{Summary: "Foundation first, then the API, then the acceptance tests.", Cards: []plans.PlanCard{
		{Key: "integration", Role: "integration", Title: "Acceptance tests"},
		{Key: "foundation", Role: "foundation", Title: "Foundation"},
		{Key: "links-api", Role: "feature", Title: "Links API"},
	}})
	return plans.PlanRevision{TaskID: task, Revision: n, Plan: plan, SHA256: sha}
}

// failedCard is card #7 of plan t-plan, failed.
func failedCard() cardfaces.BoardTask {
	return cardfaces.BoardTask{Task: kernel.Task{ID: "t-c7", Kind: "agent", Status: "failed", Track: "direct", Process: "spec", Objective: "card 7",
		Repository: "linkshort/linkshort", IssueNumber: 7, Source: kernel.SourcePlan, Parent: "t-plan", PlanKey: "k7"}}
}

// Retry, by an approver, files the replacement, which starts once a work slot is free. A
// refusal answers 409 with its sentence, and a writer who is no approver gets 403.
func TestRetryFilesTheReplacement(t *testing.T) {
	r := newRig(t)
	withLinkshort(r)
	r.cards(t, append(planTasks(), failedCard())...)
	r.repoWriters["linkshort/linkshort"] = append(r.repoWriters["linkshort/linkshort"], "alice")
	r.forgetWriters()
	ck, s := r.loggedIn(t)
	ak, as := r.as(t, "alice")
	retry := func(ck *http.Cookie, csrf string) *httptest.ResponseRecorder {
		req := post("/tasks/t-c7/resolve", url.Values{"csrf": {csrf}, "action": {cases.ActRetry}})
		req.Header.Set("HX-Request", "true")
		return r.do(req, ck)
	}
	r.fg.calls = nil
	if rec := retry(ak, as.csrf); rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != "Only the approvers of project linkshort may retry a card." ||
		len(r.retried) != 0 || len(r.fg.calls) != 0 {
		t.Fatalf("alice retries: %d %q, retried %v, forgejo %v", rec.Code, rec.Body, r.retried, r.fg.calls)
	}
	rec := retry(ck, s.csrf)
	if !pressRefreshes(rec) {
		t.Fatalf("retry: %d %.400s", rec.Code, rec.Body)
	}
	if !slices.Equal(r.retried, []string{"t-c7 by sebastian"}) || len(r.fg.labelled) != 0 {
		t.Errorf("RetryCard calls %v, labelled %v; want one call and no label", r.retried, r.fg.labelled)
	}
	r.retryErr = factoryd.ErrNoRetry("Card #7 was already retried.")
	if rec := retry(ck, s.csrf); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != "Card #7 was already retried." {
		t.Errorf("a refused retry: %d %q", rec.Code, rec.Body)
	}
	r.retryErr = errors.New("the retry of t-c7 as t-x stopped at filing its issue: forgejo 502")
	if rec := retry(ck, s.csrf); rec.Code != http.StatusInternalServerError ||
		strings.TrimSpace(rec.Body.String()) != "The card could not be retried: the retry of t-c7 as t-x stopped at filing its issue: forgejo 502. Press Retry again, or replan the card when it keeps failing." {
		t.Errorf("a failed retry: %d %q", rec.Code, rec.Body)
	}
}

// The go choice of a card that waits on a person hands its work to the factory, notes the
// new issue on the card's issue and closes it. A card whose question does not offer it, and
// a card already closed, refuse and file nothing.
func TestGoHandsTheWaitingCardOver(t *testing.T) {
	r := newRig(t)
	waiting := humanAsk("t-wait", 15, cases.QuestionChoice{Value: "go", Label: "Have the factory do it"}, cases.QuestionChoice{Value: "close", Label: "Done"})
	waiting.Objective, waiting.Source = "Bump the weekly numbers.", kernel.SourceRoutine
	nogo := humanAsk("t-nogo", 17, cases.QuestionChoice{Value: "close", Label: "Done"})
	r.cards(t, planTasks()...)
	ck, s := r.loggedIn(t)
	hand := func(id, csrf string) *httptest.ResponseRecorder {
		req := post("/tasks/"+id+"/answer", url.Values{"csrf": {csrf}, "value": {"go"}})
		req.Header.Set("HX-Request", "true")
		return r.do(req, ck)
	}
	rn := newRealAct(t, "t-nogo", 17, kernel.SourceRoutine, *nogo.Question, policy.AutonomyManual)
	rn.wire(r, "t-nogo", false)
	// the real Act refuses a value the question does not offer, before any work runs
	if rec := hand("t-nogo", s.csrf); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != "answer card #17 with one of its choices, with your note beside it: Done (close)" || len(r.handed) != 0 {
		t.Fatalf("the card that offers no go: %d %q, handed %v", rec.Code, rec.Body, r.handed)
	}
	// the card's case is the real store's, and the real Act judges each go
	ra := newRealAct(t, "t-wait", 15, kernel.SourceRoutine, *waiting.Question, policy.AutonomyManual)
	ra.wire(r, "t-wait", false)
	r.goErr = factoryd.ErrNoGo("Card #15 was already handed over.")
	if rec := hand("t-wait", s.csrf); rec.Code != http.StatusConflict || strings.TrimSpace(rec.Body.String()) != "Card #15 was already handed over." {
		t.Errorf("a refused go: %d %q", rec.Code, rec.Body)
	}
	r.goErr = errors.New("the go of t-wait stopped at filing its issue: forgejo 502")
	if rec := hand("t-wait", s.csrf); rec.Code != http.StatusInternalServerError ||
		strings.TrimSpace(rec.Body.String()) != "The card could not be handed to the factory: the go of t-wait stopped at filing its issue: forgejo 502. Try again in a moment." {
		t.Errorf("a failed go: %d %q", rec.Code, rec.Body)
	}
	if k := ra.caseNow(t); k.Status != cases.CaseAtHuman || len(r.fg.patched) != 0 {
		t.Fatalf("after two failed goes the case is %s and the issue patched %v; want it at the human and open", k.Status, r.fg.patched)
	}
	r.goErr, r.handed = nil, nil
	rec := hand("t-wait", s.csrf)
	if !pressRefreshes(rec) {
		t.Fatalf("the go: %d %.400s", rec.Code, rec.Body)
	}
	if !slices.Equal(r.handed, []string{"t-wait by sebastian"}) {
		t.Errorf("GoCard calls %v", r.handed)
	}
	if got := r.fg.comments["/api/v1/repos/"+raRepo+"/issues/15/comments"]; got != "The factory runs it as #16." {
		t.Errorf("the close note = %q", got)
	}
	if !slices.Equal(r.fg.patched, []string{"/api/v1/repos/" + raRepo + "/issues/15 {\"state\":\"closed\"}"}) {
		t.Errorf("the issue stays open: %v", r.fg.patched)
	}
	if k := ra.caseNow(t); k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.Action != cases.AnswerGo {
		t.Errorf("the case after the go = %s %+v, want it resolved by the go", k.Status, k.Resolution)
	}
	// the first go resolved the case, so a second finds it ended and hands nothing
	if rec := hand("t-wait", s.csrf); rec.Code != http.StatusConflict || len(r.handed) != 1 {
		t.Errorf("the second go: %d %q, handed %v", rec.Code, rec.Body, r.handed)
	}
}

// stagedT0 is when the staged plan's first stage starts.
var stagedT0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// stagedPlan is plan #30 on sf/code of three stages, the second running:
// core is done (core-api #31 done, core-ui #32 cut into a done successor,
// and old-x #35, filed in core's window and closed, which the newest
// revision no longer holds), polish runs since stagedT0+24h (polish-bar
// #33 running, polish-int #34 queued), and sharing is ahead. Ledger rows,
// in EUR and session, at hours after stagedT0:
//
//	plan t-sp       0.50 s-p1 at 0:10, 0.30 s-p2 at 25:00, 0.02 none at 25:30
//	prover          0.40 s-pr1 at 2:00, 0.10 s-pr2 at 30:00
//	#31 t-s1        1.00 s-1 at 3:00, 0.20 s-1b at 5:00
//	#32 t-s2        0.60 s-2 at 4:00, its successor 0.40 s-2b at 6:00
//	#33 t-s3        0.70 s-3 at 26:00, its screening 0.05 none at 25:50
//	#35 t-s5        0.10 s-5 at 1:30
//	the chat        0.30 none at 3:30, a call that names no card, which no
//	                account counts
//
// and case steps: 0.09 on a case of #31 at 4:00, 0.06 on a case of the
// plan at 27:00, 0.50 on a case of the chat.
func stagedPlan(t *testing.T, r *rig) {
	t.Helper()
	card := func(id string, n int64, status, key, source, parent string) cardfaces.BoardTask {
		return cardfaces.BoardTask{Task: kernel.Task{ID: id, Kind: "agent", Status: status, Track: policy.TrackDirect, Process: "spec",
			Objective: fmt.Sprintf("card %d", n), Repository: "sf/code", IssueNumber: n, Source: source, Parent: parent, PlanKey: key}}
	}
	successor := activityio.SuccessorID("t-s2")
	r.cards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-sp", Kind: "agent", Status: "in-review", Track: policy.TrackPlan, Process: "spec",
			Objective: "A whiteboard", Repository: "sf/code", IssueNumber: 30}},
		card("t-s1", 31, "done", "core-api", kernel.SourcePlan, "t-sp"),
		card("t-s2", 32, "closed", "core-ui", kernel.SourcePlan, "t-sp"),
		card(successor, 36, "done", "core-ui", kernel.SourceSuccessor, "t-sp"),
		card("t-s3", 33, "running", "polish-bar", kernel.SourcePlan, "t-sp"),
		card("t-s4", 34, "queued", "polish-int", kernel.SourcePlan, "t-sp"),
		card("t-s5", 35, "closed", "old-x", kernel.SourcePlan, "t-sp"),
		card("t-sp-prove", 0, "done", "", kernel.SourceProver, "t-sp"),
		card("t-s3-screen", 0, "done", "", kernel.SourceScreening, "t-s3"))
	r.patch(t, "t-s5", `created_at = $2`, stagedT0.Add(time.Hour))
	plan, err := json.Marshal(plans.Plan{Summary: "A whiteboard in three stages.", Stage: "polish", OrderWhy: "The board comes before its looks.",
		Stages: []plans.Stage{
			{ID: "core", Title: "The board and its API", Summary: "Notes on a board, stored and served."},
			{ID: "polish", Title: "Polish the toolbar", Summary: "The toolbar's tools and undo.", After: []string{"core"}},
			{ID: "sharing", Title: "Share a board", Summary: "A link that opens a board read-only.", After: []string{"polish"}}},
		Cards: []plans.PlanCard{
			{Key: "core-api", Role: "foundation", Title: "Board API", Stage: "core"},
			{Key: "core-ui", Role: "feature", Title: "Board page", Stage: "core"},
			{Key: "polish-bar", Role: "feature", Title: "Toolbar", Stage: "polish"},
			{Key: "polish-int", Role: "integration", Title: "Acceptance tests", Stage: "polish"}}})
	if err != nil {
		t.Fatal(err)
	}
	r.plan(t, "t-sp", plan, "57a6")
	at := func(h, m int) time.Time {
		return stagedT0.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
	}
	r.sql(t, `INSERT INTO events (at, repository, task_id, issue_number, kind, actor, via, detail) VALUES ($1, 'sf/code', 't-sp', 30, $2, 'factory', 'factoryd', '{"stage":"polish","revision":1}')`,
		nil, at(24, 0), kernel.EventStageStarted)
	chat, err := r.pg.EnsureChatTask(context.Background(), "ai-software-factory-code", "sf/code", 100, stagedT0)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct {
		task    string
		at      time.Time
		eur     float64
		session string
	}{
		{"t-sp", at(0, 10), 0.50, "s-p1"}, {"t-sp", at(25, 0), 0.30, "s-p2"}, {"t-sp", at(25, 30), 0.02, ""},
		{"t-sp-prove", at(2, 0), 0.40, "s-pr1"}, {"t-sp-prove", at(30, 0), 0.10, "s-pr2"},
		{"t-s1", at(3, 0), 1.00, "s-1"}, {"t-s1", at(5, 0), 0.20, "s-1b"},
		{"t-s2", at(4, 0), 0.60, "s-2"}, {successor, at(6, 0), 0.40, "s-2b"},
		{"t-s3", at(26, 0), 0.70, "s-3"}, {"t-s3-screen", at(25, 50), 0.05, ""},
		{"t-s5", at(1, 30), 0.10, "s-5"},
		{chat.ID, at(3, 30), 0.30, ""},
	} {
		r.sql(t, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at, session) VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date, 'model', 'big', $3, $2, $4)`,
			nil, l.task, l.at, l.eur, l.session)
	}
	for _, c := range []struct {
		task string
		at   time.Time
		eur  float64
	}{{"t-s1", at(4, 0), 0.09}, {"t-sp", at(27, 0), 0.06}, {chat.ID, at(4, 0), 0.50}} {
		r.sql(t, `WITH c AS (INSERT INTO cases (task_id, repository, kind, state_key, status, problem) VALUES ($1, 'sf/code', 'merge_approval', 'k', 'resolved', 'p') RETURNING id)
			INSERT INTO case_steps (case_id, rung, actor, started_at, ended_at, cost_eur, outcome) SELECT id, 2, 'factory-chat', $2, $2, $3, 'resolved' FROM c`,
			nil, c.task, c.at, c.eur)
	}
}

// A plan card's opened card holds the plan's account in its plan fold: a
// row per stage and the total, summed by hand from stagedPlan's rows.
// core: 0.50 + 0.40 + 1.00 + 0.20 + 0.60 + 0.40 + 0.10 + the case's 0.09
// = 3.29 EUR in 7 sessions (s-p1, s-pr1, s-1, s-1b, s-2, s-2b, s-5), 3
// cards filed (core-api, core-ui, old-x) of which 2 done. polish: 0.30 +
// 0.02 + 0.10 + 0.70 + 0.05 + the case's 0.06 = 1.23 EUR in 3 sessions
// (s-p2, s-pr2, s-3), 2 cards filed, none done. sharing: nothing. The
// total: 3.29 + 1.23 = 4.52 EUR in 10 sessions, 5 cards, 2 done, and 0.09
// + 0.06 = 0.15 on cases; the chat's 0.30 and its case's 0.50 count
// nowhere.
func TestThePlanCardShowsItsAccountByStage(t *testing.T) {
	r := newRig(t)
	stagedPlan(t, r)
	ck, _ := r.loggedIn(t)
	body := drawer(t, r, ck, "t-sp", "overview")
	want := accountTableRow("1. The board and its API", "3.29", "7", "3", "2", "0.09", "0.00") + accountTableRow("2. Polish the toolbar", "1.23", "3", "2", "0", "0.06", "0.00") +
		accountTableRow("3. Share a board", "0.00", "0", "0", "0", "0.00", "0.00") + accountTableRow("Total", "4.52", "10", "5", "2", "0.15", "0.00")
	if !strings.Contains(body, `<tbody>`+want+`</tbody>`) {
		t.Errorf("the plan card's account lacks\n%s\nin\n%s", want, body)
	}
	if note := `<p class="meta">EUR includes the cost of cases and of check-ins. Not counted: the card editor's briefs and chat turns outside a case.</p>`; !strings.Contains(body, note) {
		t.Errorf("the plan card's account lacks its note %s", note)
	}
}

// accountTableRow is a row of the plan card's account table.
func accountTableRow(name, eur, sessions, filed, done, cases, checkins string) string {
	return `<tr><th scope="row">` + name + `</th><td class="num">` + eur + `</td><td class="num">` + sessions + `</td><td class="num">` +
		filed + `</td><td class="num">` + done + `</td><td class="num">` + cases + `</td><td class="num">` + checkins + `</td></tr>`
}

// The plan's account counts the check-ins of its cards, which the
// project's chat pays and whose rows name the card, as a part of their
// stage's EUR. Over stagedPlan: a check-in of #31 at 3:30 for 0.12 makes
// core 3.29 + 0.12 = 3.41 with 0.12 on check-ins; one of #33 at 26:10 for
// 0.08 and one of the plan's own card at 25:10 for 0.05 make polish 1.23 +
// 0.08 + 0.05 = 1.36 with 0.13 on check-ins. #31's rung 1 check-in of
// 0.04 counts through its case's step alone, and #33's brief of 0.03 is no
// check-in. The total: 3.41 + 1.36 = 4.77, 0.15 on cases, 0.12 + 0.13 =
// 0.25 on check-ins; the sessions stay 7, 3 and 10.
func TestAPlansAccountCountsTheCheckinsOfItsCards(t *testing.T) {
	r := newRig(t)
	stagedPlan(t, r)
	chat, err := r.pg.EnsureChatTask(context.Background(), "ai-software-factory-code", "sf/code", 100, stagedT0)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct {
		card, ref string
		at        time.Duration
		eur       float64
		caseID    int64
	}{
		{"t-s1", "checkin/big", 3*time.Hour + 30*time.Minute, 0.12, 0},
		{"t-s3", "checkin/big", 26*time.Hour + 10*time.Minute, 0.08, 0},
		{"t-sp", "checkin/big", 25*time.Hour + 10*time.Minute, 0.05, 0},
		{"t-s1", "checkin/big", 4 * time.Hour, 0.04, 7},
		{"t-s3", "brief/big", 26 * time.Hour, 0.03, 0},
	} {
		r.sql(t, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at, card, case_id) VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date, 'model', $3, $4, $2, $5, $6)`,
			nil, chat.ID, stagedT0.Add(l.at), l.ref, l.eur, l.card, l.caseID)
	}
	ck, _ := r.loggedIn(t)
	body := drawer(t, r, ck, "t-sp", "overview")
	want := accountTableRow("1. The board and its API", "3.41", "7", "3", "2", "0.09", "0.12") + accountTableRow("2. Polish the toolbar", "1.36", "3", "2", "0", "0.06", "0.13") +
		accountTableRow("3. Share a board", "0.00", "0", "0", "0", "0.00", "0.00") + accountTableRow("Total", "4.77", "10", "5", "2", "0.15", "0.25")
	if !strings.Contains(body, `<tbody>`+want+`</tbody>`) {
		t.Errorf("the plan card's account lacks\n%s\nin\n%s", want, body)
	}
}

// A stage_started row whose stage the newest revision no longer holds
// opens no window: the prover's 0.40 at 2:00, after the row of gone at
// 1:45, stays in core, so core keeps stagedPlan's 3.29 and the stages
// still sum to the total of 4.52.
func TestAStageTheRevisionDroppedOpensNoWindow(t *testing.T) {
	r, g := newReadsRig(t)
	stagedPlan(t, r)
	r.sql(t, `INSERT INTO events (at, repository, task_id, issue_number, kind, actor, via, detail) VALUES ($1, 'sf/code', 't-sp', 30, $2, 'factory', 'factoryd', '{"stage":"gone","revision":1}')`,
		nil, stagedT0.Add(105*time.Minute), kernel.EventStageStarted)
	got := reads(t, r, g, "plan", `{"task_id":"t-sp"}`)[0]
	for _, want := range []string{"\n- core: 3.29 EUR, 7 sessions,", "\n- polish: 1.23 EUR,", "\n- total: 4.52 EUR,"} {
		if !strings.Contains(got, want) {
			t.Errorf("the plan read lacks %q in\n%s", want, got)
		}
	}
}

// The total is the sum of the stage lines as they show, each to the
// cent: 0.004 more in core and in polish make 3.294 and 1.234, shown as
// 3.29 and 1.23, so the total shows 4.52, not the 4.53 of 4.528.
func TestAPlansAccountTotalIsTheSumOfItsLines(t *testing.T) {
	r, g := newReadsRig(t)
	stagedPlan(t, r)
	for _, l := range []struct {
		at      time.Duration
		session string
	}{{20 * time.Minute, "s-p1"}, {25*time.Hour + 40*time.Minute, "s-p2"}} {
		r.sql(t, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at, session) VALUES ('t-sp', ($1::timestamptz AT TIME ZONE 'UTC')::date, 'model', 'big', 0.004, $1, $2)`,
			nil, stagedT0.Add(l.at), l.session)
	}
	got := reads(t, r, g, "plan", `{"task_id":"t-sp"}`)[0]
	for _, want := range []string{"\n- core: 3.29 EUR,", "\n- polish: 1.23 EUR,", "\n- total: 4.52 EUR, 10 sessions,"} {
		if !strings.Contains(got, want) {
			t.Errorf("the plan read lacks %q in\n%s", want, got)
		}
	}
}

// The board stands stagedPlan's stages as ghosts at the foot of their
// columns, with no button: the done stage core under Done with its 2
// cards (core-api done, core-ui done through its successor; old-x is no
// card of the newest revision), the running polish under In progress with
// 0 of its 2 cards done, the dot of running work, and sharing ahead under
// Queued with its summary. Done's failed-only filter hides the done ghost.
// Once a stage_started row names sharing, its turn is planned: core and
// polish are done, sharing has no ghost and the plan's card names it.
func TestTheBoardShowsAPlansStagesAsGhosts(t *testing.T) {
	r := newRig(t)
	stagedPlan(t, r)
	ck, _ := r.loggedIn(t)
	board := func(query string) string {
		return r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name+query, nil), ck).Body.String()
	}
	chip := `<a class="ref-link" href="#card=ai-software-factory-code/30">A whiteboard</a>`
	ghost := func(key, title, why string, foot ...string) string {
		out := `<article class="card face ghost" data-stage="t-sp/` + key + `" data-place="stage t-sp/` + key + `">` + "\n" +
			`<p class="para"><strong class="title">` + title + `</strong>.`
		if why != "" {
			out += ` <span class="why">` + why + `</span>`
		}
		out += "</p>\n" + `<p class="foot">`
		for i, it := range foot {
			if i > 0 {
				out += " "
			}
			out += it
		}
		return out + "</p>\n</article>"
	}
	core := ghost("core", "Stage 1 of 3 · The board and its API", "", `<span class="it">done</span>`, `<span class="it">2 cards</span>`,
		`<span class="it">promises met or waived</span>`, `<span class="it">`+chip+`</span>`)
	polish := ghost("polish", "Stage 2 of 3 · Polish the toolbar", "", `<span class="it run"><i class="dot" aria-hidden="true"></i>building</span>`,
		`<span class="it">0 of 2 cards done</span>`, `<span class="it">`+chip+`</span>`)
	sharing := ghost("sharing", "Stage 3 of 3 · Share a board", "A link that opens a board read-only.", `<span class="it">not planned yet</span>`,
		`<span class="it">`+chip+`</span>`)
	body := board("")
	for title, want := range map[string]string{"Done": core, "In progress": polish, "Queued": sharing} {
		if got := col(t, body, title); !strings.Contains(got, want) {
			t.Errorf("%s lacks\n%s\nin\n%s", title, want, got)
		}
	}
	if got := col(t, board("&done-only=failed"), "Done"); strings.Contains(got, `data-stage=`) {
		t.Errorf("Done under failed only holds a stage's ghost:\n%s", got)
	}
	r.sql(t, `INSERT INTO events (at, repository, task_id, issue_number, kind, actor, via, detail) VALUES ($1, 'sf/code', 't-sp', 30, $2, 'factory', 'factoryd', '{"stage":"sharing","revision":1}')`,
		nil, stagedT0.Add(48*time.Hour), kernel.EventStageStarted)
	body = board("")
	if got := col(t, body, "Done"); !strings.Contains(got, `data-stage="t-sp/core"`) || !strings.Contains(got, `data-stage="t-sp/polish"`) {
		t.Errorf("Done lacks the ghosts of core and polish:\n%s", got)
	}
	if strings.Contains(body, `data-stage="t-sp/sharing"`) {
		t.Errorf("the board holds a ghost of sharing, whose turn is planned:\n%s", body)
	}
	if face := faceOf(t, body, "t-sp"); !strings.Contains(face, ` · stage 3 of 3 · Share a board · planning</span>`) {
		t.Errorf("the plan's card does not name the stage planned:\n%s", face)
	}
}

// The stream compares the board's faces with stagedPlan's stage ghosts on
// it: a stage ghost changes with the plan's events alone, so the faces
// hold no line of it, as they hold the routines' ghosts.
func TestTheStreamComparesABoardWithStageGhosts(t *testing.T) {
	r := newRig(t)
	stagedPlan(t, r)
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	f := urlFilter(req)
	f.Project = labCodeProject.Name
	d, err := r.c.boardOf(req, f, button(req))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(d.Columns[colQueued].Ghosts, func(g faceView) bool { return g.Stage != nil }) {
		t.Fatalf("Queued holds no stage's ghost: %+v", d.Columns[colQueued].Ghosts)
	}
	if got := d.faces(); strings.Contains(got, "ghost") {
		t.Errorf("the faces hold a stage's ghost:\n%s", got)
	}
}

// A plan's card is done while its stage builds, so it stands in Done, and
// under Done's failed-only filter it is not on the board at all. Its open
// stages stay: polish under In progress and sharing under Queued, both of
// whose columns show all.
func TestAPlansStagesStandWithoutItsCard(t *testing.T) {
	r := newRig(t)
	stagedPlan(t, r)
	r.patch(t, "t-sp", `status = 'done', finished_at = $2`, stagedT0.Add(25*time.Hour))
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name+"&done-only=failed", nil), ck).Body.String()
	if strings.Contains(body, `data-card="t-sp"`) {
		t.Fatalf("the plan's done card is on the board under failed only:\n%s", body)
	}
	for title, key := range map[string]string{"In progress": "t-sp/polish", "Queued": "t-sp/sharing"} {
		if got := col(t, body, title); !strings.Contains(got, `data-stage="`+key+`"`) {
			t.Errorf("%s lacks the ghost of %s:\n%s", title, key, got)
		}
	}
}

// A plan filed before stages that a replan gives one stage, sharing, is
// a plan of two stages: its cards with no stage build as the first, and
// sharing stands ahead under Queued. No stage_started row names a stage
// of it.
func TestAPlanWithCardsBeforeStagesShowsItsStageAhead(t *testing.T) {
	r := newRig(t)
	stagedPlan(t, r)
	plan, err := json.Marshal(plans.Plan{Summary: "A whiteboard, then sharing.",
		Stages: []plans.Stage{{ID: "sharing", Title: "Share a board", Summary: "A link that opens a board read-only."}},
		Cards: []plans.PlanCard{
			{Key: "polish-bar", Role: "feature", Title: "Toolbar"},
			{Key: "polish-int", Role: "integration", Title: "Acceptance tests"}}})
	if err != nil {
		t.Fatal(err)
	}
	r.plan(t, "t-sp", plan, "57a7")
	r.sql(t, `DELETE FROM events WHERE task_id = 't-sp' AND kind = $1`, nil, kernel.EventStageStarted)
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String()
	for title, want := range map[string]string{
		"In progress": `data-stage="t-sp/"`,
		"Queued":      `<strong class="title">Stage 2 of 2 · Share a board</strong>`,
	} {
		if got := col(t, body, title); !strings.Contains(got, want) {
			t.Errorf("%s lacks %s:\n%s", title, want, got)
		}
	}
}

// A stage_started row of a stage the newest revision no longer holds
// starts no turn: polish still builds under In progress, sharing stands
// ahead under Queued, and the plan's card names no stage in planning.
func TestAStageTheRevisionDroppedPlansNoTurn(t *testing.T) {
	r := newRig(t)
	stagedPlan(t, r)
	r.sql(t, `INSERT INTO events (at, repository, task_id, issue_number, kind, actor, via, detail) VALUES ($1, 'sf/code', 't-sp', 30, $2, 'factory', 'factoryd', '{"stage":"gone","revision":1}')`,
		nil, stagedT0.Add(48*time.Hour), kernel.EventStageStarted)
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String()
	for title, key := range map[string]string{"In progress": "t-sp/polish", "Queued": "t-sp/sharing"} {
		if got := col(t, body, title); !strings.Contains(got, `data-stage="`+key+`"`) {
			t.Errorf("%s lacks the ghost of %s:\n%s", title, key, got)
		}
	}
	if face := faceOf(t, body, "t-sp"); strings.Contains(face, "planning") {
		t.Errorf("the plan's card names a stage in planning:\n%s", face)
	}
}

// A prover that waits for a place is a step of its plan, never a card, so
// its end stands on the plan's opened card: Close of the proof writing,
// posted to the prover's own task, beside the plan's own Close.
func TestAQueuedProversCloseStandsOnItsPlansDrawer(t *testing.T) {
	r := newRig(t)
	r.cards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-sp", Kind: "agent", Status: "in-review", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 30, Objective: "A whiteboard"}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-sp-prove", Kind: "agent", Status: "queued", Track: policy.TrackDirect, Source: kernel.SourceProver, Parent: "t-sp", Repository: "sf/code", Objective: "Write the proofs"}})
	ck, sess := r.loggedIn(t)
	body := drawer(t, r, ck, "t-sp", "overview")
	for _, want := range []string{"End the proof writing", `/tasks/t-sp-prove/resolve`, `/tasks/t-sp/resolve`} {
		if !strings.Contains(body, want) {
			t.Errorf("the plan's drawer lacks %q", want)
		}
	}
	rec := r.do(post("/tasks/t-sp-prove/resolve", url.Values{"action": {"close/prover"}, "csrf": {sess.csrf}}), ck)
	if rec.Code != http.StatusSeeOther || !slices.Equal(r.closed, []string{"t-sp-prove by sebastian"}) {
		t.Errorf("pressing it = %d, closed %v; want a redirect and the prover closed as the human", rec.Code, r.closed)
	}
}

// While the running stage ends, the plan read's line of it and its ghost
// say so in place of running and building, and a restart of the plan is
// refused with nothing closed or filed.
func TestAStagesEndStandsOnTheReadTheBoardAndTheRestart(t *testing.T) {
	r, g := newReadsRig(t)
	stagedPlan(t, r)
	r.patch(t, "t-sp", `status = 'done', finished_at = $2`, stagedT0.Add(25*time.Hour))
	ck, s := r.loggedIn(t)
	for _, tc := range []struct{ phase, read, foot, refusal string }{
		{"", "running", "building", ""},
		{factoryd.StageJudging, "every card has ended and the factory judges the stage's criteria now", "the factory judges its promises",
			"Every card of stage 2 of plan #30 has ended, and the factory judges the stage's criteria now. It starts stage 3 by itself once every criterion is met or waived, and asks about a criterion that is not met. Read the plan again in a few minutes."},
		{factoryd.StageSettled, "every criterion is met or waived and the factory goes on by itself now", "promises met or waived",
			"Every criterion of stage 2 of plan #30 is met or waived, and the factory starts stage 3 by itself now. Read the plan again in a few minutes."},
	} {
		r.stageEnd = factoryd.StageEnd{Phase: tc.phase, Plan: 30, At: 2, Of: 3}
		got := reads(t, r, g, "plan", `{"task_id":"t-sp"}`)[0]
		if want := "\n- polish, " + tc.read + ": Polish the toolbar (2 cards, 0 done)."; !strings.Contains(got, want) {
			t.Errorf("phase %q: the plan read lacks %q:\n%s", tc.phase, want, got)
		}
		body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String()
		if got, want := col(t, body, "In progress"), `<i class="dot" aria-hidden="true"></i>`+tc.foot+`</span>`; !strings.Contains(got, want) {
			t.Errorf("phase %q: In progress lacks %q:\n%s", tc.phase, want, got)
		}
		if tc.refusal == "" {
			continue
		}
		plan, _, err := r.pg.Task(t.Context(), "t-sp")
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.c.restartPlan(t.Context(), actor{s: s, repository: "sf/code", via: kernel.ViaConsole}, plan, "one card per page")
		var no *refusal
		if !errors.As(err, &no) || no.status != http.StatusConflict || no.msg != tc.refusal {
			t.Errorf("phase %q: the restart: %v, want %q", tc.phase, err, tc.refusal)
		}
	}
	if got := writesOf(r.fg); len(got) != 0 {
		t.Errorf("Forgejo writes %q, want none", got)
	}
}
