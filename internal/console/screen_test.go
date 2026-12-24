package console

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// columnItems are the cards of the column titled title, in order: each
// small card's data-card, an approval request's its task's.
func columnItems(t *testing.T, body, title string) []string {
	t.Helper()
	var out []string
	for _, m := range regexp.MustCompile(`data-card="([^"]+)"`).FindAllStringSubmatch(col(t, body, title), -1) {
		out = append(out, m[1])
	}
	return out
}

// screenRig is the code project with a card in every status, two pending
// approval requests and a card of another project; the final cards
// finished one, two and three minutes ago. Needs you holds, for every
// viewer, oldest waiting first: t-other waiting on alice as its author
// (5 h), approval 4 (4 h), t-me waiting on sebastian (3 h), the escalated
// t-esc (2 h), approval 3 (1 h) and the human task t-human (20 min).
func screenRig(t *testing.T) (*rig, *http.Cookie) {
	t.Helper()
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	now := time.Now()
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	task := func(id, status, track string) kernel.Task {
		return kernel.Task{ID: id, Kind: "agent", Status: status, Track: track, Repository: "sf/code", Objective: id, CreatedAt: now}
	}
	esc := cardfaces.BoardTask{Task: task("t-esc", "waiting-human", "direct"), Escalation: sessionfacts.AgentAsks + "which region?",
		EscalatedAt: now.Add(-2 * time.Hour), AskCase: 7}
	esc.IssueNumber = 12 // an answer goes on the issue
	me := cardfaces.BoardTask{Task: task("t-me", "waiting-poster", "direct")}
	me.Author, me.GateSince = "sebastian", ago(3*time.Hour)
	other := cardfaces.BoardTask{Task: task("t-other", "waiting-poster", "direct")}
	other.Author, other.GateSince = "alice", ago(5*time.Hour)
	finished := func(id, status string, d time.Duration) cardfaces.BoardTask {
		k := cardfaces.BoardTask{Task: task(id, status, "direct")}
		k.CreatedAt, k.FinishedAt = now.Add(-time.Hour), ago(d)
		return k
	}
	r.replaceCards(t, esc, me, other,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-human", Kind: "human", Status: "queued", Repository: "sf/code", Objective: "rotate the key", CreatedAt: now.Add(-20 * time.Minute)}},
		cardfaces.BoardTask{Task: task("t-queue", "queued", "direct")}, cardfaces.BoardTask{Task: task("t-deps", "waiting-deps", "direct"), WaitingOn: "#9"},
		cardfaces.BoardTask{Task: task("t-run", "running", "direct")}, cardfaces.BoardTask{Task: task("t-close", "closing", "direct")}, cardfaces.BoardTask{Task: task("t-rev", "in-review", "direct")},
		finished("t-done", "done", time.Minute), finished("t-fail", "failed", 2*time.Minute), finished("t-closed", "closed", 3*time.Minute),
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-elsewhere", Kind: "agent", Status: "running", Repository: "demo-app/demo-app", Objective: "elsewhere", CreatedAt: now}})
	for id, at := range map[int64]time.Time{3: now.Add(-time.Hour), 4: now.Add(-4 * time.Hour)} {
		q := r.approval(t, id)
		q.CreatedAt = at
		r.request(t, q)
	}
	return r, ck
}

// The four columns are a view over the task states. Every status lands in exactly one column,
// and Needs you also holds the human lane, oldest waiting first, with forms on the opened cards.
// The headers count the column. Another project's card is on no column.
func TestFourColumnsPlaceEveryStatus(t *testing.T) {
	r, ck := screenRig(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	want := map[string][]string{
		"Needs you":   {"t-other", "t-m", "t-me", "t-esc", "t-res", "t-human"},
		"Queued":      {"t-deps", "t-queue"},
		"In progress": {"t-close", "t-rev", "t-run"},
		"Done":        {"t-done", "t-fail", "t-closed"},
	}
	counts := map[string]string{"Needs you": "6", "Queued": "2", "In progress": "3", "Done": "3"}
	for title, items := range want {
		if got := columnItems(t, body, title); !slices.Equal(got, items) {
			t.Errorf("%s holds %v, want %v", title, got, items)
		}
		// the head, then the menu on the three columns that have one (C13),
		// then the body that alone scrolls (never sideways)
		next := "<div class=\"cards\">"
		if title != "Needs you" {
			next = `<details class="col-menu">`
		}
		if !strings.Contains(body, ">"+title+` <span class="count">`+counts[title]+"</span></h3>\n"+next) || !strings.Contains(col(t, body, title), `<div class="cards">`) {
			t.Errorf("the header of %s lacks the count %s, its menu or its body", title, counts[title])
		}
		for _, id := range items {
			// a card's face carries a place, which names one column; the
			// resource request's own face, t-res's, carries none
			if id != "t-res" && strings.Count(body, `data-card="`+id+`" data-place="`) != 1 {
				t.Errorf("%s shows %d times, want once", id, strings.Count(body, `data-card="`+id+`" data-place="`))
			}
		}
	}
	if strings.Contains(body, "t-elsewhere") || strings.Contains(body, `id="human-lane"`) || strings.Contains(body, `data-lane=`) {
		t.Error("the five columns show another project's card, the human lane or a lane column")
	}
	needs := col(t, body, "Needs you")
	if want := `<section class="column lit" aria-labelledby="col-0" id="needs-you" data-holds="waiting-human waiting-poster">`; !strings.Contains(body, want) {
		t.Errorf("the board lacks %s", want)
	}
	// the one ask here that suggests an answer is the merge its model
	// review approved: Needs you holds that press alone, the other answers
	// are the opened cards'
	if strings.Count(needs, "<form") != 1 || !strings.Contains(needs, `action="/tasks/t-m/resolve"`) ||
		!strings.Contains(needs, fmt.Sprintf(`<input type="hidden" name="case_id" value="%d"><input type="hidden" name="action" value="approve_merge">`, r.ownCase(t, "t-m", casekinds.CaseMergeApproval).ID)) {
		t.Errorf("Needs you holds a form other than the merge's press:\n%s", needs)
	}
	if !strings.Contains(drawer(t, r, ck, "t-esc", "overview"), `action="/tasks/t-esc/resolve"`) {
		t.Error("t-esc's opened card lacks its answer form")
	}
	// the place names the column, so a card that changes column swaps the
	// board
	for _, id := range []string{"t-me", "t-other"} {
		if !strings.Contains(body, `data-card="`+id+`" data-place="waiting-poster direct  false false 0 0"`) {
			t.Errorf("%s's place does not name Needs you", id)
		}
	}

	r.repoWriters["sf/code"] = append(r.repoWriters["sf/code"], "alice")
	r.forgetWriters()
	ak, _ := r.as(t, "alice")
	body = r.do(httptest.NewRequest(http.MethodGet, "/", nil), ak).Body.String()
	// alice is not t-me's author, and t-me still needs a person
	for title, items := range map[string][]string{
		"Needs you": {"t-other", "t-m", "t-me", "t-esc", "t-res", "t-human"},
		"Queued":    {"t-deps", "t-queue"},
	} {
		if got := columnItems(t, body, title); !slices.Equal(got, items) {
			t.Errorf("alice: %s holds %v, want %v", title, got, items)
		}
	}
	if !strings.Contains(body, `data-card="t-me" data-place="waiting-poster direct  false false 0 0"`) {
		t.Error("alice: t-me's place does not name Needs you")
	}
}

// The status line shows the project, its state word, how many work and how many need a human,
// and the day and month spend against their caps. The month spend is the factory's under the
// policy cap and the project's own under its budget, and another project's rows stay out.
func TestStatusLineFigures(t *testing.T) {
	r, ck := screenRig(t)
	withLinkshort(r)
	month := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	r.c.clock = func() time.Time { return month.AddDate(0, 0, 14) }
	r.spend(t, "demo-app/demo-app", month, 3, false)
	// the factory's month: demo-app's 3 and the code project's 2.5, none of it today
	r.spend(t, "sf/code", month, 2.5, false)
	r.ledger.monthCaps = map[string]float64{"demo-app": 12}
	line := func(query string) string {
		t.Helper()
		body := r.do(httptest.NewRequest(http.MethodGet, "/"+query, nil), ck).Body.String()
		start := strings.Index(body, `<details id="status-line" class="status" aria-label="Status"><summary class="strip">`)
		if start < 0 {
			t.Fatalf("board%s has no status strip", query)
		}
		return body[start : start+strings.Index(body[start:], `</summary>
<div class="sp"`)]
	}
	title := func(pct int) string {
		return fmt.Sprintf(`title="spend this UTC month, %d percent of the month cap: the project file's when it sets one, else the factory's, holds included"`, pct)
	}
	gauge := func(pct int) string {
		return fmt.Sprintf(`<span class="gauge"><meter min="0" max="100" value="%d" aria-label="Spend of the month cap">%d percent</meter></span>`, pct, pct)
	}
	day := `<span class="cell spend" title="spend this UTC day, 0 percent of the day cap, holds included"><span><span class="of">today</span> <b class="n">0.00</b> <span class="of">/ 20.00 EUR</span></span>` +
		`<span class="gauge"><meter min="0" max="100" value="0" aria-label="Spend of the day cap">0 percent</meter></span></span>` + "\n"
	code := `<details id="status-line" class="status" aria-label="Status"><summary class="strip">
<span class="cell state" data-state="waiting on you"><i class="dot" aria-hidden="true"></i>waiting on you</span>
<span class="cell"><span><b class="n">2</b> working</span></span>
<a href="#needs-you" class="cell needs on"><span><b class="n">6</b> need you</span></a>
` + day + `<span class="cell spend" ` + title(11) + `><a href="/costs"><span><b class="n">5.50</b> <span class="of">/ 50.00 EUR</span></span>` + gauge(11) + `</a></span>
`
	if got := line(""); got != code {
		t.Errorf("board: status line\n%s\nwant\n%s", got, code)
	}
	r.drop(t, "t-elsewhere")
	r.cards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-ask", Kind: "agent", Status: "waiting-poster", Author: "sebastian", Repository: "demo-app/demo-app"}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-old", Kind: "agent", Status: "done", Repository: "linkshort/linkshort"}})
	if got, want := line("?project=demo-app"), `<details id="status-line" class="status" aria-label="Status"><summary class="strip">
<span class="cell state" data-state="waiting on you"><i class="dot" aria-hidden="true"></i>waiting on you</span>
<span class="cell"><span><b class="n">0</b> working</span></span>
<a href="#needs-you" class="cell needs on"><span><b class="n">1</b> need you</span></a>
`+day+`<span class="cell spend" `+title(25)+`><a href="/costs"><span><b class="n">3.00</b> <span class="of">/ 12.00 EUR</span></span>`+gauge(25)+`</a></span>
`; got != want {
		t.Errorf("demo-app: status line\n%s\nwant\n%s", got, want)
	}
	if got, want := line("?project=linkshort"), `<details id="status-line" class="status" aria-label="Status"><summary class="strip">
<span class="cell state" data-state="idle"><i class="dot" aria-hidden="true"></i>idle</span>
<span class="cell"><span><b class="n">0</b> working</span></span>
<a href="#needs-you" class="cell needs"><span><b class="n">0</b> need you</span></a>
`+day+`<span class="cell spend" `+title(11)+`><a href="/costs"><span><b class="n">5.50</b> <span class="of">/ 50.00 EUR</span></span>`+gauge(11)+`</a></span>
`; got != want {
		t.Errorf("linkshort: status line\n%s\nwant\n%s", got, want)
	}
}

// One project at a time: the board shows the first project the viewer
// writes, the select offers the projects they write and the one shown,
// never every project; a viewer who writes none sees why.
func TestBoardShowsOneProjectTheViewerWrites(t *testing.T) {
	r := newRig(t)
	withLinkshort(r)
	r.replaceCards(t, planTasks()...)
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	for _, want := range []string{`<select id="project-filter" name="project">
<option value="ai-software-factory-code" selected>ai-software-factory-code</option>
<option value="demo-app">demo-app</option>
<option value="linkshort">linkshort</option>
</select>`, `data-project="ai-software-factory-code"`, `data-card="t-run"`} {
		if !strings.Contains(body, want) {
			t.Errorf("sebastian's board lacks %s", want)
		}
	}
	if strings.Contains(body, "every project") || strings.Contains(body, `data-card="t-c2"`) {
		t.Error("sebastian's board offers every project or shows linkshort's card")
	}
	// alice writes linkshort alone and reads the code project's repository
	r.repoWriters["linkshort/linkshort"] = []string{"sebastian", "alice"}
	r.c.cfg.HTTP = &http.Client{Transport: readerForgejo{http.DefaultTransport}}
	ak, _ := memberLogin(t, r, "alice")
	body = r.do(httptest.NewRequest(http.MethodGet, "/", nil), ak).Body.String()
	if !strings.Contains(body, `<select id="project-filter" name="project">
<option value="linkshort" selected>linkshort</option>
</select>`) || !strings.Contains(body, `data-card="t-c2"`) {
		t.Error("alice's board is not linkshort's alone")
	}
	body = r.do(httptest.NewRequest(http.MethodGet, "/?project=ai-software-factory-code", nil), ak).Body.String()
	if !strings.Contains(body, `<option value="linkshort">linkshort</option>
<option value="ai-software-factory-code" selected>ai-software-factory-code</option>
</select>`) || !strings.Contains(body, `data-card="t-run"`) || strings.Contains(body, `/tasks/t-run/brief"`) {
		t.Error("alice reading the code project: the select lacks it, or the board lacks its card or offers her its forms")
	}
	// her board follows the stream read-only and opens no drawer
	if face := faceOf(t, body, "t-run"); !strings.Contains(body, `<div id="board" data-project="ai-software-factory-code" data-query="?project=ai-software-factory-code"`) ||
		!strings.Contains(face, `<strong class="title">fix the cache</strong>`) || strings.Contains(face, `class="open"`) {
		t.Errorf("alice reading the code project does not follow its stream, or a card offers her its drawer:\n%s", face)
	}
	// bob writes the infra project alone, which runs no agents: his board
	// is its board
	r.repoWriters["sf/infra"] = []string{"bob"}
	bk, _ := memberLogin(t, r, "bob")
	body = r.do(httptest.NewRequest(http.MethodGet, "/", nil), bk).Body.String()
	if !strings.Contains(body, `<select id="project-filter" name="project">
<option value="ai-software-factory-infra" selected>ai-software-factory-infra</option>
</select>`) || !strings.Contains(body, `data-project="ai-software-factory-infra"`) || !strings.Contains(body, "status-line") {
		t.Error("bob's board is not the infra project's alone")
	}
	// carol writes only the repository of a project whose registration has
	// not run, which factoryd does not work on yet
	r.projects.rows = append(r.projects.rows, kernel.Project{Name: "unborn", Repository: "unborn/unborn", MergeRule: "human", Objects: "factory", Agents: "coder", File: true})
	r.repoWriters["unborn/unborn"] = []string{"carol"}
	cc, _ := memberLogin(t, r, "carol")
	body = r.do(httptest.NewRequest(http.MethodGet, "/", nil), cc).Body.String()
	if !strings.Contains(body, `<p class="problem" role="alert">You write none of the projects factoryd works on.</p>`) ||
		!strings.Contains(body, `data-project=""`) || strings.Contains(body, "status-line") || strings.Contains(body, "data-card") {
		t.Error("carol, who writes none of the projects factoryd works on, does not see why her board is empty")
	}
}

// drawerRig is linkshort's plan with card #4 waiting on #3 (and on #5,
// done), a planned objective and the plan's revision; the code project's
// running t-run with a timeline, t-m whose merge request 4 waits, and
// t-pr with pull request 31.
func drawerRig(t *testing.T) (*rig, *http.Cookie) {
	t.Helper()
	r := newRig(t)
	withLinkshort(r)
	r.replaceCards(t, append(planTasks(),
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "Add the column", IssueNumber: 20, PRNumber: 9}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-pr", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "Draw the drawer", IssueNumber: 21, PRNumber: 31}})...)
	r.patch(t, "t-c4", `objective = $2`, "Links API\n\nCard links-api of plan #1 (3 of 4), filed for sebastian. Written by the planner.\n\nBuild the links API.\nDepends on: #3")
	r.plan(t, "t-plan", planRevision("t-plan", 1, "sha-1").Plan, "sha-1")
	r.objects["sessions/t-run/timeline.jsonl"] = []byte(`{"time":"2026-10-11T10:04:00Z","step":"checkin","session":"s-1","detector":"no_write","trip":"no write in 8 min","digest":"read console.css twice","decision":"redirect","guidance":"run the failing acceptance test","reason":"","called":true}
{"time":"2026-10-11T10:05:00Z","step":"session_end","started":"2026-10-11T10:00:00Z","attempt":1,"outcome":"pushed"}
{"time":"2026-10-11T10:06:00Z","step":"checkin","round":1,"decision":"reverify","reason":""}
`)
	ck, _ := r.loggedIn(t)
	return r, ck
}

// drawer is card id's drawer on tab ("" the default).
func drawer(t *testing.T, r *rig, ck *http.Cookie, id, tab string) string {
	t.Helper()
	path := "/cards/" + id + "/drawer"
	if tab != "" {
		path += "?tab=" + tab
	}
	rec := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// drawerTabMarkup is the drawer's tab name of card id, selected when on.
func drawerTabMarkup(id, name, title string, on bool) string {
	return `<button type="button" role="tab" aria-selected="` + strconv.FormatBool(on) + `" aria-controls="drawer-panel" hx-get="/cards/` + id +
		`/drawer?tab=` + name + `" hx-target="#drawer" hx-swap="innerHTML">` + title + `</button>`
}

// The drawer's Overview is the opened card: the tabs, title, brief body, the live state of
// the cards it waits on, its plan with this card marked, the full timeline, and for a pending
// merge the reviews and audit.
func TestDrawerOverview(t *testing.T) {
	r, ck := drawerRig(t)
	// the plan's rows name the children by key, and the board's waiting
	// line names the dependencies not done, as the store reads them
	for id, key := range map[string]string{"t-c2": "foundation", "t-c4": "links-api"} {
		r.patch(t, id, `plan_key = $2`, key)
	}
	tab := drawerTabMarkup
	card := drawer(t, r, ck, "t-c4", "")
	for _, want := range []string{
		`<div class="drawer-content" data-drawer="t-c4" data-link="linkshort/4">`,
		`<nav class="tabs" role="tablist" aria-label="The card's tabs">` + tab("t-c4", "overview", "Overview", true) +
			tab("t-c4", "chat", "Session", false) + tab("t-c4", "activity", "Activity", false) + tab("t-c4", "files", "Files", false) +
			tab("t-c4", "receipt", "Receipt", false) + `</nav>`,
		`<h2 class="o-title" tabindex="-1">Links API.</h2>`,
		`<span class="it place"><a class="ref-link" href="#card=linkshort/1">Link shortener</a> 2/3</span>`,
		`<summary>The full brief<span class="hint">waits on 1 card</span></summary>`,
		`<div class="o-body"><p>Card links-api of plan <a class="ref-link" href="#card=linkshort/1">#1</a> <span class="ref-of">(Link shortener, 0 of 3 cards done)</span> (3 of 4), ` +
			`filed for sebastian. Written by the planner.</p>` + "\n" +
			`<p>Build the links API.` + "\n" + `Depends on: <a class="ref-link" href="#card=linkshort/3">#3</a> <span class="ref-of">(card 3, queued)</span></p>`,
		`<h4>It waits on</h4><ul><li><a class="ref-link" href="#card=linkshort/3">#3</a> <span class="ref-of">(card 3, queued)</span></li></ul>`,
		`<ol class="plan-rows"><li><a class="ref-link" href="#card=linkshort/2">#2</a> <span class="ref-of">(card 2, queued)</span></li>` +
			`<li class="this" aria-current="true"><a class="ref-link" href="#card=linkshort/4">#4</a> <span class="ref-of">(Links API, queued)</span> <span class="meta">this card</span></li>` +
			`<li>Acceptance tests <span class="meta">not filed yet</span></li></ol>`,
		`<a href="#card=linkshort/1">open the plan's card</a>`,
		`<a href="/tasks/t-c4/timeline">the full timeline</a>`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("t-c4's overview lacks %s:\n%s", want, card)
		}
	}
	if strings.Contains(card, "#card=linkshort/5") {
		t.Errorf("t-c4 waits on its done #5:\n%s", card)
	}

	plan := drawer(t, r, ck, "t-plan", "overview")
	for _, want := range []string{`<h2 class="o-title" tabindex="-1">Link shortener.</h2>`, `<span class="it place">plan of 3 cards</span>`,
		`<summary>The plan<span class="hint">Link shortener, 3 cards, 0 ended</span></summary>`,
		`<li><a class="ref-link" href="#card=linkshort/2">#2</a> <span class="ref-of">(card 2, queued)</span></li>`,
	} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan's overview lacks %s:\n%s", want, plan)
		}
	}
	if strings.Contains(plan, "open the plan's card") || strings.Contains(plan, `class="this"`) {
		t.Errorf("the plan's own card links itself or marks a card as this one:\n%s", plan)
	}
	// a plan whose issue is not filed yet is linked by its task id
	r.patch(t, "t-plan", `issue_number = 0`)
	if card := drawer(t, r, ck, "t-c4", "overview"); !strings.Contains(card, `<a href="#card=t-plan">open the plan's card</a>`) {
		t.Errorf("t-c4's overview does not link its plan without a number by its task id:\n%s", card)
	}

	merge := drawer(t, r, ck, "t-m", "overview")
	for _, want := range []string{
		`<dt>Model review</dt><dd>It approves the change. <span class="quote">adds the column safely</span></dd>`,
		`<dt>Earlier review 1</dt><dd>It has concerns. <span class="quote">the column lacks a default</span><br>- <span class="quote">0018_x.sql: add a default</span></dd>`,
		`<dt>Security audit</dt><dd>It found problems. The audit ran on <span class="mono">big</span>, <span class="mono">zai/glm-5.3</span>.<br>- <span class="quote">secret in the diff: private key</span>: <code>internal/x/x_test.go:14</code>`} {
		if !strings.Contains(merge, want) {
			t.Errorf("t-m's overview lacks %s:\n%s", want, merge)
		}
	}
	if strings.Contains(drawer(t, r, ck, "t-pr", ""), "<dt>Model review</dt>") {
		t.Error("a card without a pending merge shows reviews")
	}
}

// The drawer answers 404 for an unknown card and 400 for an unknown tab.
func TestDrawerRefusals(t *testing.T) {
	r, ck := drawerRig(t)
	for path, code := range map[string]int{"/cards/t-nope/drawer": http.StatusNotFound, "/cards/t-run/drawer?tab=steps": http.StatusBadRequest} {
		if rec := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck); rec.Code != code {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, code)
		}
	}
}

// A card whose criteria gate waits for its plan's proofs, its case held at
// rung 0 with what it waits for, stays in progress, out of Needs you, and
// its line says what it waits for.
func TestACardWhoseGateWaitsForProofsSaysWhatItWaitsFor(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	ctx := context.Background()
	k := kernel.Task{ID: "t-integ", Kind: "agent", Status: "in-review", Track: "direct", Repository: "sf/code", Objective: "the stage's integration",
		CreatedAt: time.Now(), Gate: gateresults.GateCriteria}
	r.replaceCards(t, cardfaces.BoardTask{Task: k})
	v, _, _ := r.ledger.CurrentPolicy(ctx)
	c, err := factoryd.TripCase(k, factoryd.CardFacts(k, v, ""), cases.TripInput{TaskID: k.ID, Reason: "the prover stores 4 more proofs", Kind: casekinds.CaseOther},
		func(s string) string { return s })
	if err != nil {
		t.Fatal(err)
	}
	if c, _, err = r.pg.OpenCase(ctx, c); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Minute)
	if err := r.pg.SetCaseFact(ctx, c.ID, cases.FactWaitsFor, "waits for the prover's 4 of the plan's 12 proofs"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.SetCaseWake(ctx, c.ID, 0, nil, &until); err != nil {
		t.Fatal(err)
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if got := columnItems(t, body, "In progress"); !slices.Contains(got, "t-integ") {
		t.Fatalf("In progress holds %v, want t-integ among them", got)
	}
	if got := columnItems(t, body, "Needs you"); slices.Contains(got, "t-integ") {
		t.Errorf("Needs you holds %v, want no t-integ", got)
	}
	if !strings.Contains(col(t, body, "In progress"), "waits for the prover&#39;s 4 of the plan&#39;s 12 proofs") {
		t.Errorf("the card's face lacks its wait: %s", col(t, body, "In progress"))
	}
}
