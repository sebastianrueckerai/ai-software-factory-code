package console

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	esc := factoryd.BoardTask{Task: task("t-esc", "waiting-human", "direct"), Escalation: factoryd.AgentAsks + "which region?",
		EscalatedAt: now.Add(-2 * time.Hour), AskCase: 7}
	esc.IssueNumber = 12 // an answer goes on the issue
	me := factoryd.BoardTask{Task: task("t-me", "waiting-poster", "direct")}
	me.Author, me.GateSince = "sebastian", ago(3*time.Hour)
	other := factoryd.BoardTask{Task: task("t-other", "waiting-poster", "direct")}
	other.Author, other.GateSince = "alice", ago(5*time.Hour)
	finished := func(id, status string, d time.Duration) factoryd.BoardTask {
		k := factoryd.BoardTask{Task: task(id, status, "direct")}
		k.CreatedAt, k.FinishedAt = now.Add(-time.Hour), ago(d)
		return k
	}
	r.tasks.tasks = []factoryd.BoardTask{esc, me, other,
		{Task: kernel.Task{ID: "t-human", Kind: "human", Status: "queued", Repository: "sf/code", Objective: "rotate the key", CreatedAt: now.Add(-20 * time.Minute)}},
		{Task: task("t-queue", "queued", "direct")}, {Task: task("t-deps", "waiting-deps", "direct"), WaitingOn: "#9"},
		{Task: task("t-run", "running", "direct")}, {Task: task("t-close", "closing", "direct")}, {Task: task("t-rev", "in-review", "direct")},
		finished("t-done", "done", time.Minute), finished("t-fail", "failed", 2*time.Minute), finished("t-closed", "closed", 3*time.Minute),
		{Task: kernel.Task{ID: "t-elsewhere", Kind: "agent", Status: "running", Repository: "demo-app/demo-app", Objective: "elsewhere", CreatedAt: now}},
	}
	r.approvals.rows[0].CreatedAt = now.Add(-time.Hour)
	r.approvals.rows[1].CreatedAt = now.Add(-4 * time.Hour)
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
		"Queued":      {"t-queue", "t-deps"},
		"In progress": {"t-run", "t-close", "t-rev"},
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
		!strings.Contains(needs, `<input type="hidden" name="case_id" value="7004"><input type="hidden" name="action" value="approve_merge">`) {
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
		"Queued":    {"t-queue", "t-deps"},
	} {
		if got := columnItems(t, body, title); !slices.Equal(got, items) {
			t.Errorf("alice: %s holds %v, want %v", title, got, items)
		}
	}
	if !strings.Contains(body, `data-card="t-me" data-place="waiting-poster direct  false false 0 0"`) {
		t.Error("alice: t-me's place does not name Needs you")
	}
}

// Roadmap 244: a needs-you card shows the escalation's question and its
// state lines; the findings history the escalation carries for the issue
// is one pointer line, so the card stays a decision, not a transcript.
func TestNeedsYouCardShowsTheQuestionNotTheHistory(t *testing.T) {
	body := "the session cap is reached: every finding sent to the agent so far goes to a human\n" +
		"last: APIError: free headroom 0.00 EUR, below the minimum call (status 402)\n" +
		"- (15 earlier findings left out)\n" +
		"- session, attempt 15: ran a grep in workflow_stages.go (exit 0)\n" +
		"- session, attempt 15: ran a python splice on attempt2.diff (exit 0)"
	want := "the session cap is reached: every finding sent to the agent so far goes to a human\n" +
		"last: APIError: free headroom 0.00 EUR, below the minimum call (status 402)\n" +
		"- the findings history is on the issue"
	if got := cardReason(body); got != want {
		t.Errorf("cardReason = %q, want the question and state lines with the pointer", got)
	}
	// a body without bullets (an agent's ask) passes through whole, and a
	// bulletless body past the bound carries the rest pointer
	ask := factoryd.AgentAsks + "which region?\nWhy: the replica serves one.\nRecommendation: fsn1"
	if got := cardReason(ask); got != ask {
		t.Errorf("cardReason of an ask = %q, want it unchanged", got)
	}
	long := strings.Repeat("a", maxCardReason+500)
	if got := cardReason(long); !strings.HasPrefix(got, strings.Repeat("a", maxCardReason)) || !strings.HasSuffix(got, "- the rest is on the issue") {
		t.Error("cardReason of a long bulletless body lacks its cut at the bound and the rest pointer")
	}
	// the rendered card carries the compact reason, the lane card and the
	// drawer alike, and none of the history
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	now := time.Now()
	r.tasks.tasks = []factoryd.BoardTask{{Task: kernel.Task{ID: "t-cap", Kind: "agent", Status: "waiting-human",
		Track: "direct", Repository: "sf/code", Objective: "the card", CreatedAt: now, IssueNumber: 13},
		Escalation: body, EscalatedAt: now.Add(-2 * time.Hour)}}
	page := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-cap/drawer?tab=overview", nil), ck).Body.String()
	for _, want := range []string{"last: APIError: free headroom 0.00 EUR, below the minimum call (status 402)",
		"- the findings history is on the issue"} {
		if !strings.Contains(page, want) {
			t.Errorf("the drawer lacks %q", want)
		}
	}
	if strings.Contains(page, "attempt 15") {
		t.Error("the drawer shows the findings history")
	}
	if board := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(); strings.Contains(board, "last: APIError") {
		t.Error("the case face repeats the raw reason: the ask shows once")
	}
}

// The status line shows the project, its state word, how many work and how many need a human,
// and the day and month spend against their caps. The month spend is the factory's under the
// policy cap and the project's own under its budget, and another project's rows stay out.
func TestStatusLineFigures(t *testing.T) {
	r, ck := screenRig(t)
	withLinkshort(r)
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	r.chat.spend = []spendRow{{"demo-app/demo-app", month, 3, false}}
	r.ledger.enforced = policy.Enforced{Month: 5.5}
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
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: kernel.Task{ID: "t-ask", Kind: "agent", Status: "waiting-poster", Author: "sebastian", Repository: "demo-app/demo-app"}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-old", Kind: "agent", Status: "done", Repository: "linkshort/linkshort"}})
	r.tasks.tasks = slices.DeleteFunc(r.tasks.tasks, func(b factoryd.BoardTask) bool { return b.ID == "t-elsewhere" })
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
	r.tasks.tasks = planTasks()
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
	r.tasks.tasks = append(planTasks(),
		factoryd.BoardTask{Task: kernel.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "Add the column", IssueNumber: 20, PRNumber: 9}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-pr", Kind: "agent", Status: "in-review", Repository: "sf/code", Objective: "Draw the drawer", IssueNumber: 21, PRNumber: 31}})
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == "t-c4" {
			r.tasks.tasks[i].Objective = "Links API\n\nCard links-api of plan #1 (3 of 4), filed for sebastian. Written by the planner.\n\nBuild the links API.\nDepends on: #3"
		}
	}
	r.tasks.deps = map[string][]string{"t-c4": {"t-c3", "t-c5"}}
	r.tasks.plans = map[string][]factoryd.PlanRevision{"t-plan": {planRevision("t-plan", 1, "sha-1")}}
	r.objects["sessions/t-run/timeline.jsonl"] = []byte(`{"time":"2026-10-11T10:04:00Z","step":"checkin","session":"s-1","detector":"no_write","trip":"no write in 8 min","digest":"read console.css twice","decision":"redirect","guidance":"run the failing acceptance test","reason":"","called":true}
{"time":"2026-10-11T10:05:00Z","step":"session_end","started":"2026-10-11T10:00:00Z","attempt":1,"outcome":"pushed"}
{"time":"2026-10-11T10:06:00Z","step":"checkin","round":1,"decision":"reverify","reason":"","verdicts":{"a.go: x is missing":{"state":"dropped","evidence":"the test never ran","round":1}}}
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
	r.tasks.mu.Lock()
	for i, key := range map[string]string{"t-c2": "foundation", "t-c4": "links-api"} {
		for j := range r.tasks.tasks {
			if r.tasks.tasks[j].ID == i {
				r.tasks.tasks[j].PlanKey = key
			}
			if r.tasks.tasks[j].ID == "t-c4" {
				r.tasks.tasks[j].WaitingOn = "#3"
			}
		}
	}
	r.tasks.mu.Unlock()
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
	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].ID == "t-plan" {
			r.tasks.tasks[i].IssueNumber = 0
		}
	}
	if card := drawer(t, r, ck, "t-c4", "overview"); !strings.Contains(card, `<a href="#card=t-plan">open the plan's card</a>`) {
		t.Errorf("t-c4's overview does not link its plan without a number by its task id:\n%s", card)
	}

	merge := drawer(t, r, ck, "t-m", "overview")
	for _, want := range []string{
		`<dt>Model review</dt><dd>It approves the change. <span class="quote">adds the column safely</span><br>- a remark on a finding that stands: <span class="quote">a follow-up files the docs</span> The note: a style preference<br>- dropped: <span class="quote">internal/api.go: the handler leaks the client</span>, as handler.go:40 closes it on every path (grep finds the client closed in handler.go:40)</dd>`,
		`<dt>Earlier review 1</dt><dd>It has concerns. <span class="quote">the column lacks a default</span><br>- <span class="quote">0018_x.sql: add a default</span><br>- dropped: <span class="quote">0018_x.sql: add a default</span> (main already held the default)</dd>`,
		`<dt>Security audit</dt><dd>It found problems. The audit ran on <span class="mono">big</span>, <span class="mono">zai/glm-5.3</span>.<br>- <span class="quote">secret in the diff: private key</span>: <code>internal/x/x_test.go:14</code>`} {
		if !strings.Contains(merge, want) {
			t.Errorf("t-m's overview lacks %s:\n%s", want, merge)
		}
	}
	if strings.Contains(drawer(t, r, ck, "t-pr", ""), "<dt>Model review</dt>") {
		t.Error("a card without a pending merge shows reviews")
	}
}

// The Supervisor column shows the session supervisor's decision from the runner's checkin step.
// A review checkin keeps its plain row and leaves the column empty, in the Activity tab and on
// the timeline page alike.
func TestDrawerShowsTheCheckinDecision(t *testing.T) {
	r, ck := drawerRig(t)
	for _, body := range []string{
		drawer(t, r, ck, "t-run", "activity"),
		r.do(httptest.NewRequest(http.MethodGet, "/tasks/t-run/timeline", nil), ck).Body.String(),
	} {
		for _, want := range []string{
			`<td>checkin</td><td><strong>redirect</strong>: run the failing acceptance test</td>`,
			`<td>checkin</td><td></td>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("the steps lack %s:\n%s", want, body)
			}
		}
	}
}

// A running card opens on its Session tab with its newest session's steps
// in time order: a model call's reasoning and text, a tool's step on one
// row with one line of its input and of its result, the rest folded behind
// it, and the steers of the session's time. A planning session names its
// place in its run. A running session ends in its now line: the call in
// flight, else the model's thinking since the newest step with its
// context's tokens. The page's live copy reads the steps after its newest.
// A card whose session ended opens on Overview and shows its steps, and a
// card without a session says so.
func TestDrawerChat(t *testing.T) {
	r, ck := drawerRig(t)
	r.c.cfg.Steer = func(context.Context, string, string, string) error { return nil }
	r.objects["sessions/t-run/timeline.jsonl"] = []byte(`{"time":"2026-10-11T09:00:00Z","step":"session_start","session":"s-1","model":"coding-standard","attempt":1}
{"time":"2026-10-11T09:20:00Z","step":"session_end","session":"s-1","outcome":"failed"}
{"time":"2026-10-11T09:59:00Z","step":"plan_run","path":["repo-map","planner-spec","planner-criteria","planner-cards"]}
{"time":"2026-10-11T10:00:00Z","step":"session_start","session":"s-2","model":"big","attempt":2,"session_step":"planner-spec"}
`)
	steps := `{"time":"2026-10-11T10:01:00.5Z","kind":"model_call","detail":{"text":"Reading the cache first.","reasoning":"The key is the path.\nRead cache.go.","cost":0.01,"tokens":{"total":116000,"output":400}}}
{"time":"2026-10-11T10:01:20Z","kind":"tool_running","detail":{"call_id":"c2","tool":"read","args":{"filePath":"/workspace/repo/cache.go","offset":10,"limit":20}}}
{"time":"2026-10-11T10:01:30Z","kind":"tool_call","detail":{"call_id":"c2","tool":"read","status":"completed","args":{"filePath":"/workspace/repo/cache.go","offset":10,"limit":20},"result":"package cache","bytes":640}}
{"time":"2026-10-11T10:02:00Z","kind":"model_call","detail":{"cost":0.01}}
{"time":"2026-10-11T10:02:10Z","kind":"command","detail":{"call_id":"c3","command":"go vet ./...","exit":1,"output":"# cache\nvet: cache.go:12: unreachable code\n"}}
{"time":"2026-10-11T10:04:00Z","kind":"model_call","detail":{"text":"Done <b>here</b>.\nNext: the tests.","tokens":{"total":118500,"output":300}}}
`
	r.objects["sessions/t-run/s-2.jsonl"] = []byte(steps + `{"time":"2026-10-11T10:04:05Z","kind":"tool_running","detail":{"call_id":"c5","tool":"bash","args":{"command":"go test ./..."}}}
`)
	r.objects["sessions/t-pr/timeline.jsonl"] = []byte(`{"time":"2026-10-11T08:00:00Z","step":"session_start","session":"s-9","model":"small","attempt":1}
{"time":"2026-10-11T08:30:00Z","step":"session_end","session":"s-9","outcome":"pushed"}
`)
	r.objects["sessions/t-pr/s-9.jsonl"] = []byte(`{"time":"2026-10-11T08:10:00Z","kind":"model_call","detail":{"text":"Drawing it."}}
`)
	at := func(hhmm string) time.Time {
		v, _ := time.Parse(time.RFC3339, "2026-10-11T"+hhmm+":00Z")
		return v
	}
	for _, e := range []kernel.Event{
		{TaskID: "t-run", At: at("09:10"), Kind: kernel.EventCardSteered, Actor: "alice", Detail: map[string]any{"text": "to the first session"}},
		{TaskID: "t-run", At: at("10:03"), Kind: kernel.EventCardSteered, Actor: "sebastian", Detail: map[string]any{"text": "Rebase first."}},
		{TaskID: "t-run", At: at("10:03"), Kind: kernel.EventCardRetried, Actor: "sebastian"},
		{TaskID: "t-pr", At: at("08:20"), Kind: kernel.EventCardSteered, Actor: "sebastian", Detail: map[string]any{"text": "Use the grid."}},
		{TaskID: "t-pr", At: at("08:31"), Kind: kernel.EventCardSteered, Actor: "sebastian", Detail: map[string]any{"text": "too late"}},
	} {
		e.Repository, e.Via = "sf/code", kernel.ViaButton
		if _, err := r.events.Record(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	row4 := `
<details class="tool" data-n="4"><summary>🔧 bash · go vet ./... · exit 1, vet: cache.go:12: unreachable code</summary><pre>$ go vet ./...
# cache
vet: cache.go:12: unreachable code
</pre></details>`
	steer := `
<div class="msg you" data-key="e2"><span class="av" aria-hidden="true">S</span><p class="who"><span class="name">sebastian</span> <time datetime="2026-10-11T10:03:00Z" data-layout="01-02 15:04 MST">10-11 12:03 CEST</time></p><p class="said">Rebase first.</p></div>`
	row5 := `
<div class="msg agent" data-n="5"><span class="av" aria-hidden="true"></span><p class="who"><span class="name">agent</span> <time datetime="2026-10-11T10:04:00Z" data-layout="01-02 15:04 MST">10-11 12:04 CEST</time></p><p class="said">Done &lt;b&gt;here&lt;/b&gt;.
Next: the tests.</p></div>`
	later := row4 + steer + row5
	log := `<p class="meta">Session 2 · big · running</p>
<p class="meta">plan: step 2 of 4, spec</p>
<div id="session-log" class="session-log" role="log" aria-label="The steps of session 2" data-task="t-run" data-session="s-2" data-last="5">
<div class="msg agent" data-n="1"><span class="av" aria-hidden="true"></span><p class="who"><span class="name">agent</span> <time datetime="2026-10-11T10:01:00Z" data-layout="01-02 15:04 MST">10-11 12:01 CEST</time></p><pre class="tfold">The key is the path.
Read cache.go.</pre><p class="said">Reading the cache first.</p></div>
<details class="tool" data-n="2"><summary>🔧 read · cache.go 10-29 · package cache</summary><pre>args: {&#34;filePath&#34;:&#34;/workspace/repo/cache.go&#34;,&#34;limit&#34;:20,&#34;offset&#34;:10}
result: package cache</pre></details>` + later + `
</div>
`
	tail := `<span class="thinking">running go test ./...</span><div class="tfold" hidden></div></span></div>
</div>`
	running := drawer(t, r, ck, "t-run", "")
	for _, want := range []string{
		drawerTabMarkup("t-run", "overview", "Overview", false) + drawerTabMarkup("t-run", "chat", "Session", true) +
			drawerTabMarkup("t-run", "activity", "Activity", false) + drawerTabMarkup("t-run", "files", "Files", false) +
			drawerTabMarkup("t-run", "receipt", "Receipt", false) + `</nav>`,
		`<div id="drawer-panel" class="drawer-body" role="tabpanel">
<h2 class="dr-title" tabindex="-1">fix the cache</h2>
` + log + `<div class="now"><span class="turn-tail"><button type="button" class="tthink" data-think title="Show the thinking" aria-expanded="false" hidden></button>` + tail,
	} {
		if !strings.Contains(running, want) {
			t.Errorf("t-run's drawer lacks\n%s\nin\n%s", want, running)
		}
	}
	if got := drawer(t, r, ck, "t-run", "chat&after=2&session=s-2"); got != row4+row5 {
		t.Errorf("the steps after 2:\n%s\nwant\n%s", got, row4+row5)
	}
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-run/drawer?tab=chat&after=2&session=s-1", nil), ck); rec.Code != http.StatusConflict {
		t.Errorf("the steps after 2 of an older session = %d, want 409", rec.Code)
	}
	r.objects["sessions/t-run/s-2.jsonl"] = []byte(steps)
	if got, want := drawer(t, r, ck, "t-run", "chat"), log+`<div class="now" data-since="2026-10-11T10:04:00Z" data-tokens="118500"><span class="turn-tail">`+
		`<button type="button" class="tthink" data-think title="Show the thinking" aria-expanded="false" hidden></button><span class="thinking">thinking</span>`; !strings.Contains(got, want) {
		t.Errorf("a session between calls lacks\n%s\nin\n%s", want, got)
	}
	if ended := drawer(t, r, ck, "t-pr", ""); !strings.Contains(ended, drawerTabMarkup("t-pr", "overview", "Overview", true)) {
		t.Errorf("a card that runs no session does not open on Overview:\n%s", ended)
	}
	if got, want := drawer(t, r, ck, "t-pr", "chat"), `<p class="meta">Session 1 · small · pushed</p>
<div id="session-log" class="session-log" role="log" aria-label="The steps of session 1" data-task="t-pr" data-session="s-9" data-last="1">
<div class="msg agent" data-n="1"><span class="av" aria-hidden="true"></span><p class="who"><span class="name">agent</span> <time datetime="2026-10-11T08:10:00Z" data-layout="01-02 15:04 MST">10-11 10:10 CEST</time></p><p class="said">Drawing it.</p></div>
<div class="msg you" data-key="e4"><span class="av" aria-hidden="true">S</span><p class="who"><span class="name">sebastian</span> <time datetime="2026-10-11T08:20:00Z" data-layout="01-02 15:04 MST">10-11 10:20 CEST</time></p><p class="said">Use the grid.</p></div>
</div>
</div>`; !strings.Contains(got, want) {
		t.Errorf("the ended session's chat lacks\n%s\nin\n%s", want, got)
	}
	if got := drawer(t, r, ck, "t-c4", "chat"); !strings.Contains(got, `<p class="meta">No session yet</p>`) || strings.Contains(got, "session-log") {
		t.Errorf("a card without a session:\n%s", got)
	}
}

// "Tell the running session" is the one way a human steers it. The words are trimmed, a GitHub
// token reaches neither the session, the row nor the stream, and a card with no session neither
// offers the action nor accepts it. The Session tab holds no box of its own.
func TestTellTheRunningSession(t *testing.T) {
	r, _ := drawerRig(t)
	var steered []string
	r.c.cfg.Steer = func(_ context.Context, taskID, user, text string) error {
		steered = append(steered, taskID+" "+user+": "+text)
		return nil
	}
	r.objects["sessions/t-run/timeline.jsonl"] = []byte(`{"time":"2020-01-01T00:00:00Z","step":"session_start","session":"s-1","model":"big","attempt":1}
`)
	ck, s := r.loggedIn(t)
	send := answerForm(t, drawer(t, r, ck, "t-run", "overview"), factoryd.AnswerSteer)
	if send.Label != "Tell the running session" || send.Action != "/tasks/t-run/resolve" {
		t.Fatalf("the steer answer is %q to %s", send.Label, send.Action)
	}
	tell := func(text string) *httptest.ResponseRecorder {
		v := maps.Clone(send.Values)
		v.Set(factoryd.AnswerSteer+".note", text)
		return r.do(post(send.Action, v), ck)
	}
	before := r.events.count()
	rec := tell(" Rebase on main first. ")
	rows := r.events.all()[before:]
	if rec.Code != http.StatusSeeOther || len(rows) != 1 {
		t.Fatalf("the steer = %d, %d rows: %s", rec.Code, len(rows), rec.Body)
	}
	row := rows[0]
	if want := (kernel.Event{ID: row.ID, At: row.At, Repository: "sf/code", TaskID: "t-run", IssueNumber: 11, Kind: kernel.EventCardSteered,
		Actor: "sebastian", Via: kernel.ViaButton, Detail: map[string]any{"text": "Rebase on main first."}}); !reflect.DeepEqual(row, want) {
		t.Errorf("the steer's row = %+v, want %+v", row, want)
	}
	if !slices.Equal(steered, []string{"t-run sebastian: Rebase on main first."}) {
		t.Errorf("steered %q", steered)
	}
	if got := drawer(t, r, ck, "t-run", "chat"); !strings.Contains(got, `<div class="msg you" data-key="e`+strconv.FormatInt(row.ID, 10)+`">`) ||
		strings.Contains(got, "steer-form") || strings.Contains(got, "<textarea") {
		t.Errorf("the Session tab after the steer:\n%s", got)
	}

	const token = "ghp_A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"
	_, br := streamOf(t, r, "")
	rec = tell("Push with " + token + " now.")
	all := r.events.all()
	row = all[len(all)-1]
	if rec.Code != http.StatusSeeOther || row.Detail["text"] != "Push with [token] now." || steered[1] != "t-run sebastian: Push with [token] now." {
		t.Errorf("a steer with a token = %d, row %v, steered %q", rec.Code, row.Detail, steered)
	}
	if got := strings.Join(nextMessage(t, br), "\n"); !strings.Contains(got, `"detail":{"text":"Push with [token] now."}`) || strings.Contains(got, token) {
		t.Errorf("the stream carries %s", got)
	}

	before = r.events.count()
	if body := drawer(t, r, ck, "t-pr", "overview"); strings.Contains(body, `data-answer="`+factoryd.AnswerSteer+`"`) {
		t.Errorf("a card in review offers a word to its session:\n%s", body)
	}
	v := maps.Clone(send.Values)
	v.Set(factoryd.AnswerSteer+".note", "hello")
	if rec := r.do(post("/tasks/t-pr/resolve", v), ck); rec.Code != http.StatusBadRequest || len(steered) != 2 || r.events.count() != before {
		t.Errorf("a steer to a card in review = %d, steered %q, %d rows: %s", rec.Code, steered, r.events.count()-before, rec.Body)
	}
	if rec := r.do(post("/tasks/t-run/steer", url.Values{"csrf": {s.csrf}, "text": {"hello"}}), ck); rec.Code != http.StatusNotFound || len(steered) != 2 {
		t.Errorf("the Session tab's old door = %d, steered %q", rec.Code, steered)
	}
	r.c.clock = steerClock
	for err, want := range steerRefusals() {
		r.c.cfg.Steer = func(context.Context, string, string, string) error { return err }
		before = r.events.count()
		if rec := tell("hello"); rec.Code != http.StatusConflict ||
			strings.TrimSpace(rec.Body.String()) != want || r.events.count() != before {
			t.Errorf("a steer the session refuses with %v = %d, %d rows: %q, want 409 %q", err, rec.Code, r.events.count()-before, rec.Body, want)
		}
	}
}

// steerClock is the console's clock while steerRefusals meet a steer.
func steerClock() time.Time { return time.Date(2026, 11, 17, 17, 34, 30, 0, time.UTC) }

// steerRefusals are the session states a steer to card #11 meets, each
// with the refusal that names it: a start check-in begun at 17:31:24 UTC,
// 3 min before steerClock, no session, a session that ended.
func steerRefusals() map[error]string {
	return map[error]string{
		&factoryd.SessionStartingError{Since: time.Date(2026, 11, 17, 17, 31, 24, 0, time.UTC)}: "Card #11 is in its start check-in, which decides whether the agent starts; it began 3 min ago. Send it once the agent starts, or comment on the card.",
		factoryd.ErrNoLiveSession: "Card #11 is between sessions. Comment on the card, and the next session reads it.",
		harness.ErrNotRunning:     "Card #11's session just ended. Comment on the card, and the next session reads it.",
	}
}

// The drawer and its word to the session are its project's writers': 403
// to anyone else and to a word without the form token, 404 for an unknown
// card, 400 for an unknown tab.
func TestDrawerRefusals(t *testing.T) {
	r, ck := drawerRig(t)
	steered := 0
	r.c.cfg.Steer = func(context.Context, string, string, string) error { steered++; return nil }
	for path, code := range map[string]int{"/cards/t-nope/drawer": http.StatusNotFound, "/cards/t-run/drawer?tab=steps": http.StatusBadRequest} {
		if rec := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck); rec.Code != code {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, code)
		}
	}
	ak, _ := r.writerOf(t, "alice", "demo-app/demo-app")
	for _, tab := range []string{"overview", "activity", "files", "chat", "receipt"} {
		if rec := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-run/drawer?tab="+tab, nil), ak); rec.Code != http.StatusForbidden {
			t.Errorf("alice, no writer of the code project, opens %s: %d, want 403", tab, rec.Code)
		}
	}
	before := r.events.count()
	ak, as := memberLogin(t, r, "alice")
	word := url.Values{"action": {factoryd.AnswerSteer}, factoryd.AnswerSteer + ".note": {"hello"}}
	if rec := r.do(post("/tasks/t-run/resolve", url.Values{"csrf": {as.csrf}, "action": word["action"], factoryd.AnswerSteer + ".note": {"hello"}}), ak); rec.Code != http.StatusForbidden {
		t.Errorf("alice steers t-run: %d, want 403", rec.Code)
	}
	if rec := r.do(post("/tasks/t-run/resolve", word), ck); rec.Code != http.StatusForbidden {
		t.Errorf("a steer without the form token: %d, want 403", rec.Code)
	}
	if steered != 0 || r.events.count() != before {
		t.Errorf("refused steers reached the session %d times and left %d rows", steered, r.events.count()-before)
	}
}

// The approval cards' forms carry the board's filter and land on it, also for another project's
// merge. Each answer is its own send and the decision lands on the card. An approve that names
// another answer decides nothing.
func TestApprovalFormsKeepTheBoard(t *testing.T) {
	r := newRig(t)
	withLinkshort(r)
	ck, s := r.loggedIn(t)
	r.approvals.rows = append(r.approvals.rows, factoryd.ApprovalRequest{ID: 30, Kind: factoryd.ApprovalMerge, TaskID: "t-lm", Project: "linkshort/linkshort",
		PRNumber: 12, Status: "pending", Spec: json.RawMessage(`{"risk_class":"low","head_sha":"def456","review":{"verdict":"approve"}}`)})
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: kernel.Task{ID: "t-lm", Kind: "agent", Status: "in-review", Repository: "linkshort/linkshort", IssueNumber: 12}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-res", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 21}})
	ask := askBlockOf(t, r.do(httptest.NewRequest(http.MethodGet, "/cards/t-lm/drawer?project=linkshort", nil), ck).Body.String())
	filter := `<input type="hidden" name="csrf" value="` + s.csrf + `"><input type="hidden" name="project" value="linkshort">`
	if forms, got := strings.Count(ask, "<form "), strings.Count(ask, filter); forms != 3 || got != forms {
		t.Errorf("the merge card's %d answers carry the filter %d times, want 3 each once:\n%s", forms, got, ask)
	}
	before := r.events.count()
	if rec := r.do(post("/approvals/3/approve", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "action": {"deny"}}), ck); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "The answer deny is not one the card shows.") || r.approvals.get(3).Status != "pending" {
		t.Errorf("an approve naming deny = %d %q, request %q", rec.Code, rec.Body, r.approvals.get(3).Status)
	}
	for _, tc := range []struct {
		path string
		form url.Values
		want string
	}{
		{"/tasks/t-lm/resolve", url.Values{"project": {"linkshort"}, "case_id": {"7030"}, "action": {factoryd.ActApproveMerge}}, "/?project=linkshort"},
		{"/approvals/3/approve", url.Values{"project": {"ai-software-factory-code"}, "q": {"load"}}, "/?project=ai-software-factory-code&q=load"},
		{"/tasks/t-m/resolve", url.Values{"project": {"ai-software-factory-code"}, "case_id": {"7004"}, "action": {factoryd.ActDenyMerge}, "deny_merge.note": {"not now"}}, "/?project=ai-software-factory-code"},
	} {
		tc.form.Set("csrf", s.csrf)
		if rec := r.do(post(tc.path, tc.form), ck); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != tc.want {
			t.Errorf("POST %s = %d to %q, want 303 to %q: %s", tc.path, rec.Code, rec.Header().Get("Location"), tc.want, rec.Body)
		}
	}
	for id, want := range map[int64][2]string{
		30: {"approved", ""},
		3:  {"approved", "approved for the task"},
		4:  {"denied", "changes requested: not now"},
	} {
		if a := r.approvals.get(id); a.Status != want[0] || a.DecidedBy != "sebastian" || a.DecisionNote != want[1] {
			t.Errorf("approval %d = %q by %q, note %q, want %s by sebastian, note %q", id, a.Status, a.DecidedBy, a.DecisionNote, want[0], want[1])
		}
	}
	checkRows(t, r.events, before,
		wantRow{kind: kernel.EventMergeApproved, repo: "linkshort/linkshort", taskID: "t-lm", detail: map[string]any{"pr": int64(12)}},
		wantRow{kind: kernel.EventMergeApproved, repo: "sf/code", taskID: "t-res", detail: map[string]any{"approval": int64(3), "kind": "resource"}},
		wantRow{kind: kernel.EventMergeDenied, repo: "sf/code", taskID: "t-m",
			detail: map[string]any{"pr": int64(9), "action": "request_changes"}})
}

// The find narrows every column to its terms and the head reads "n of m". Words match the face,
// is:, status: and by: match the facts, and an emptied column says "none match". The Needs you
// amber follows the whole count, and the status panel keeps the whole project's figures.
func TestFindNarrowsTheColumns(t *testing.T) {
	r, ck := screenRig(t)
	page := func(q string) string {
		return r.do(httptest.NewRequest(http.MethodGet, "/?q="+url.QueryEscape(q), nil), ck).Body.String()
	}
	for _, c := range []struct {
		q, title string
		items    []string
		count    string
	}{
		{"t-run", "In progress", []string{"t-run"}, "<b>1</b> of 3"},
		{"t-run", "Queued", nil, "<b>0</b> of 2"},
		{"t-run", "Needs you", nil, "<b>0</b> of 6"},
		{"is:failed", "Done", []string{"t-fail"}, "<b>1</b> of 3"},
		{"is:blocked", "Queued", []string{"t-deps"}, "<b>1</b> of 2"},
		{"status:queued", "Queued", []string{"t-queue"}, "<b>1</b> of 2"},
		{"by:alice", "Needs you", []string{"t-other"}, "<b>1</b> of 6"},
		{"which region", "Needs you", []string{"t-esc"}, "<b>1</b> of 6"},
		{"rotate key", "Needs you", []string{"t-human"}, "<b>1</b> of 6"},
		{"nothing-here", "Done", nil, "<b>0</b> of 3"},
	} {
		body := page(c.q)
		if got := columnItems(t, body, c.title); !slices.Equal(got, c.items) {
			t.Errorf("q=%q: %s holds %v, want %v", c.q, c.title, got, c.items)
		}
		if !strings.Contains(body, ">"+c.title+` <span class="count">`+c.count+"</span></h3>") {
			t.Errorf("q=%q: the header of %s does not read %s", c.q, c.title, c.count)
		}
	}
	body := page("t-run")
	for _, want := range []string{`<section class="column lit" aria-labelledby="col-0" id="needs-you" data-holds="waiting-human waiting-poster">`,
		`data-query="?project=ai-software-factory-code&amp;q=t-run"`, findForm,
		`<input id="q" name="q" type="text" value="t-run" placeholder="Find: a word, #612, plan:558"`,
		`<a class="find-x" href="/?project=ai-software-factory-code" aria-label="Clear the find"`} {
		if !strings.Contains(body, want) {
			t.Errorf("under the find the board lacks %s", want)
		}
	}
	if n := strings.Count(body, `<p class="none-match">none match</p>`); n != 3 {
		t.Errorf("%d columns say none match, want 3", n)
	}
	// the panel keeps spend, provider, GitHub and the configuration
	// version (C9), under a find as without one
	for _, want := range []string{`<h3>Spend</h3>`, `<span class="fig">0.00 of 20.00 EUR day cap</span>`,
		`<h3>Factory</h3>`, `<p class="none">unknown</p>`,
		`<a class="lchip" href="https://git.example/sf/infra/src/commit/c9d98bb0aa11/factory" target="_blank" rel="noopener" data-tip="version 4 · c9d98bb0aa11">config</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("under the find the status panel lacks %s", want)
		}
	}
	asked := page("which region")
	for _, want := range []string{`<input type="hidden" name="q" value="which region">`} {
		if !strings.Contains(asked, want) {
			t.Errorf("the escalation's forms lack %s", want)
		}
	}
	// without a find the × is in place for the box's text to show it (CSS)
	plain := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	for _, want := range []string{findForm, `<input id="q" name="q" type="text" value="" placeholder="Find: a word, #612, plan:558"`,
		`<a class="find-x" href="/?project=ai-software-factory-code" aria-label="Clear the find"`, `>Needs you <span class="count">6</span></h3>`} {
		if !strings.Contains(plain, want) {
			t.Errorf("without a find the board lacks %s", want)
		}
	}
	for _, none := range []string{"none match", " of "} {
		if strings.Contains(col(t, plain, "Done"), none) {
			t.Errorf("without a find the board shows %q", none)
		}
	}
}

// findForm is the find's form: as you type it swaps the board around
// itself; console.js writes its query into the URL.
const findForm = `<form class="find" id="find" role="search" method="get" action="/" hx-get="/" hx-trigger="input changed delay:250ms" hx-target="#board" hx-select="#board" hx-swap="outerHTML" hx-preserve>`

// The Done column reads its finished cards a page at a time, 50 of the week, then a form for
// the next page. A page starts after the card the one before ended with, so a card finishing
// meanwhile repeats none. The head counts them all, and a find or a show reads them all.
func TestDonePagesItsFinishedCards(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	now := time.Now()
	// t-d000 to t-d329 finish in threes a minute apart, t-d000 newest:
	// t-d048, t-d049 and t-d050 share a stamp across the first page's end
	fin := func(i int) *time.Time { at := now.Add(-time.Duration(i/3) * time.Minute); return &at }
	task := func(id, status string, finished *time.Time) factoryd.BoardTask {
		return factoryd.BoardTask{Task: kernel.Task{ID: id, Kind: "agent", Status: status, Track: "direct", Repository: "sf/code", Objective: id,
			CreatedAt: now.Add(-3 * time.Hour), FinishedAt: finished}}
	}
	ids := func(n, m int) []string {
		var out []string
		for i := n; i < m; i++ {
			out = append(out, fmt.Sprintf("t-d%03d", i))
		}
		return out
	}
	for i := range 330 {
		r.tasks.tasks = append(r.tasks.tasks, task(fmt.Sprintf("t-d%03d", i), "done", fin(i)))
	}
	old := now.AddDate(0, 0, -8)
	elsewhere := task("t-elsewhere", "done", fin(0))
	elsewhere.Repository = "demo-app/demo-app"
	r.tasks.tasks = append(r.tasks.tasks, task("t-f", "failed", fin(600)), task("t-old", "done", &old), elsewhere, task("t-run", "running", nil))
	get := func(target string) (int, string) {
		rec := r.do(httptest.NewRequest(http.MethodGet, target, nil), ck)
		return rec.Code, rec.Body.String()
	}
	form := func(i, shown int) string {
		return `<form class="more" method="get" action="/" hx-get="/board/finished" hx-trigger="submit, intersect once" hx-swap="outerHTML">` +
			`<input type="hidden" name="project" value="ai-software-factory-code"><input type="hidden" name="col" value="done">` +
			`<input type="hidden" name="after" value="` + fin(i).UTC().Format(time.RFC3339Nano) + `"><input type="hidden" name="after-id" value="` + fmt.Sprintf("t-d%03d", i) + `">` +
			`<input type="hidden" name="done-shown" value="` + strconv.Itoa(shown) + `"><button type="submit" id="more-done" aria-label="Load more of Done">Load more</button></form>`
	}
	page := func(after, shown int) string {
		return fmt.Sprintf("/board/finished?project=ai-software-factory-code&col=done&after=%s&after-id=t-d%03d&done-shown=%d",
			url.QueryEscape(fin(after).UTC().Format(time.RFC3339Nano)), after, shown)
	}
	cards := func(body string) []string {
		var out []string
		for _, m := range regexp.MustCompile(`data-card="([^"]+)"`).FindAllStringSubmatch(body, -1) {
			out = append(out, m[1])
		}
		return out
	}

	_, body := get("/")
	if got := columnItems(t, body, "Done"); !slices.Equal(got, ids(0, 50)) {
		t.Fatalf("Done holds %v, want t-d000 to t-d049", got)
	}
	if p := regexp.MustCompile(`<p class="problem"[^>]*>[^<]*`).FindAllString(body, -1); len(p) > 0 {
		t.Errorf("the board says %q", p)
	}
	for _, want := range []string{`data-finished="done"><h3 id="col-3">Done <span class="count">331</span></h3>`, form(49, 100) + "</div>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the board lacks %s", want)
		}
	}

	// t-new finishes while the viewer reads; the next page goes on after t-d049
	r.tasks.mu.Lock()
	later := now.Add(time.Second)
	r.tasks.tasks = append(r.tasks.tasks, task("t-new", "done", &later))
	r.tasks.mu.Unlock()
	code, body := get(page(49, 100))
	if code != http.StatusOK || !slices.Equal(cards(body), ids(50, 100)) || !strings.HasPrefix(body, `<article class="card face final d-done" data-card="t-d050"`) ||
		!strings.HasSuffix(body, form(99, 150)) {
		t.Fatalf("the page after t-d049 = %d %v, want the cards t-d050 to t-d099 and the form after t-d099:\n%s", code, cards(body), body)
	}
	if _, body = get(page(299, 350)); !slices.Equal(cards(body), append(ids(300, 330), "t-f")) || strings.Contains(body, `class="more"`) {
		t.Fatalf("the last page = %v, want t-d300 to t-d329 and t-f without a form", cards(body))
	}

	// the board asked to show 100 (a reload, a swap, the button without script)
	_, body = get("/?done-shown=100")
	if got := columnItems(t, body, "Done"); !slices.Equal(got, append([]string{"t-new"}, ids(0, 99)...)) || !strings.Contains(body, form(98, 150)) ||
		!strings.Contains(body, `Done <span class="count">332</span>`) {
		t.Errorf("Done showing 100 holds %v, want t-new and t-d000 to t-d098, the form after t-d098 and the count 332", got)
	}
	for _, c := range []struct{ query, count string }{{"?q=t-f", "<b>1</b> of 332"}, {"?done-only=failed", "<b>1</b> of 332"}} {
		_, body = get("/" + c.query)
		if got := columnItems(t, body, "Done"); !slices.Equal(got, []string{"t-f"}) || strings.Contains(body, `class="more"`) ||
			!strings.Contains(body, `Done <span class="count">`+c.count+`</span>`) {
			t.Errorf("%s: Done holds %v, want t-f of all 332 and no form", c.query, got)
		}
	}
	if _, body = get("/?done=oldest"); !slices.Equal(columnItems(t, body, "Done")[:5], []string{"t-f", "t-d327", "t-d328", "t-d329", "t-d324"}) ||
		len(columnItems(t, body, "Done")) != 50 {
		t.Errorf("Done oldest first holds %v, want t-f, t-d327 to t-d329, then t-d324, 50 in all", columnItems(t, body, "Done"))
	}

	for _, target := range []string{
		"/board/finished?col=done",                                                  // after no card
		"/board/finished?col=done&after-id=t-d049",                                  // no arrival
		"/board/finished?col=done&after=yesterday&after-id=t-d049",                  // no time
		"/board/finished?col=done&after=2026-10-15T00:00:00Z&after-id=t-d049&q=t-f", // a find reads them all
		"/board/finished?col=failed&after=2026-10-15T00:00:00Z&after-id=t-d049",     // Done holds failed
	} {
		if code, body := get(target); code != http.StatusBadRequest {
			t.Errorf("%s = %d %q, want 400", target, code, body)
		}
	}
}

// countingTasks wraps the task store and counts the whole board's reads.
type countingTasks struct {
	*fakeTasks
	mu    sync.Mutex
	reads map[string]int
}

func (s *countingTasks) note(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reads == nil {
		s.reads = map[string]int{}
	}
	s.reads[what]++
}

func (s *countingTasks) BoardTasks(ctx context.Context, repository string) ([]factoryd.BoardTask, error) {
	s.note("BoardTasks")
	return s.fakeTasks.BoardTasks(ctx, repository)
}

func (s *countingTasks) FinishedTasks(ctx context.Context, q factoryd.FinishedQuery) ([]factoryd.BoardTask, int, error) {
	s.note("FinishedTasks")
	return s.fakeTasks.FinishedTasks(ctx, q)
}

// countingApprovals wraps the approval requests.
type countingApprovals struct {
	*fakeApprovals
	mu    sync.Mutex
	reads int
}

func (a *countingApprovals) ApprovalRequests(ctx context.Context, status string) ([]factoryd.ApprovalRequest, error) {
	a.mu.Lock()
	a.reads++
	a.mu.Unlock()
	return a.fakeApprovals.ApprovalRequests(ctx, status)
}

// A page of finished cards reads only its column: the column's page after
// the cursor, not the open cards or the approval requests a whole board
// read takes (roadmap 270).
func TestFinishedPageReadsItsColumnAlone(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	now, at := time.Now(), time.Now().Add(-time.Hour)
	r.tasks.mu.Lock()
	for i := range 60 {
		r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: kernel.Task{
			ID: fmt.Sprintf("t-d%02d", i), Kind: "agent", Status: "done", Track: "direct", Repository: "sf/code",
			Objective: "a done card", CreatedAt: now.Add(-2 * time.Hour), FinishedAt: &at}})
	}
	r.tasks.mu.Unlock()
	tasks, approvals := &countingTasks{fakeTasks: r.tasks}, &countingApprovals{fakeApprovals: r.approvals}
	cfg := r.c.cfg
	cfg.Tasks, cfg.Approvals = tasks, approvals
	page, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	get := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		page.ServeHTTP(rec, req)
		return rec
	}
	rec := get("/board/finished?project=ai-software-factory-code&col=done&after=" +
		url.QueryEscape(at.UTC().Format(time.RFC3339Nano)) + "&after-id=t-d00")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-card="t-d50"`) {
		t.Fatalf("the page = %d %s", rec.Code, rec.Body.String())
	}
	if n := tasks.reads["BoardTasks"]; n != 0 {
		t.Errorf("the page read the open cards %d time(s)", n)
	}
	if approvals.reads != 0 {
		t.Errorf("the page read the approval requests %d time(s)", approvals.reads)
	}
	if n := tasks.reads["FinishedTasks"]; n != 1 {
		t.Errorf("the page read its column %d time(s), want 1", n)
	}
	// the whole board still reads all of it
	if rec := get("/?project=ai-software-factory-code"); rec.Code != http.StatusOK {
		t.Fatalf("the board = %d", rec.Code)
	}
	if tasks.reads["BoardTasks"] != 1 || approvals.reads != 1 {
		t.Errorf("the board read the open cards %d and the approvals %d time(s), want 1 each",
			tasks.reads["BoardTasks"], approvals.reads)
	}
}

// A running card frozen on a named provider limit splits its clocks into working time and
// frozen time. Its flag carries the provider's words and the named reset as a moment.
func TestCardFrozenOnAProviderLimitSplitsItsClocks(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	// the console's clock is pinned, so the face's minutes hold however
	// long the render takes
	now := time.Date(2026, 11, 20, 14, 30, 45, 0, time.UTC)
	r.c.clock = func() time.Time { return now }
	admitted := now.Add(-10 * time.Hour)
	r.tasks.set("", kernel.Task{ID: "t-frozen", Kind: "agent", Status: "running", Track: "direct", Repository: "sf/code",
		Objective: "t-frozen", CreatedAt: admitted, AdmittedAt: &admitted})
	refused := admitted.Add(192 * time.Minute) // 3 h 12 m into the stage, 07:42:45 UTC
	line, err := json.Marshal(map[string]any{"step": "provider_refused", "time": refused.UTC().Format(time.RFC3339Nano),
		"status": 429, "backoff_s": 25200, "words": "rate limit exceeded"})
	if err != nil {
		t.Fatal(err)
	}
	r.objects["sessions/t-frozen/timeline.jsonl"] = append([]byte(`{"step":"session_start","attempt":1}
{"step":"session_end","attempt":1,"outcome":"provider_refused"}
`), append(line, '\n')...)
	until := `<span class="it flag">frozen until <time datetime="2026-11-20T14:42:45Z" data-layout="15:04 MST">15:42 CET</time>: rate limit exceeded</span>`
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if face, want := faceOf(t, body, "t-frozen"), `building</span> 3 h 12 min, frozen 6 h 48 min</span> `+until; !strings.Contains(face, want) {
		t.Errorf("the face lacks %s:\n%s", want, face)
	}
	// the opened card's clock splits the same way, and its life records
	// the frozen interval with the provider's words and its length, the
	// 25200 s backoff
	drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-frozen/drawer?tab=overview", nil), ck).Body.String()
	for _, want := range []string{
		`<span class="it">3 h 12 min, frozen 6 h 48 min</span> ` + until,
		`<span class="tnote">frozen on the provider limit for 7 h 0 min: rate limit exceeded</span>`,
	} {
		if !strings.Contains(drawer, want) {
			t.Errorf("the drawer lacks %s", want)
		}
	}
}
