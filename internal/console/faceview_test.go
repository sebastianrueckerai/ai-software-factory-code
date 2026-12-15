package console

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"golang.org/x/net/html"
)

// nodeText is the text n shows.
func nodeText(n *html.Node) string {
	var b strings.Builder
	for d := range n.Descendants() {
		if d.Type == html.TextNode {
			b.WriteString(d.Data)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func hasClass(n *html.Node, name string) bool {
	return slices.Contains(strings.Fields(htmlAttr(n, "class")), name)
}

// within says whether n sits inside an element that match holds for,
// short of stop.
func within(n, stop *html.Node, match func(*html.Node) bool) bool {
	for p := n.Parent; p != nil && p != stop; p = p.Parent {
		if p.Type == html.ElementNode && match(p) {
			return true
		}
	}
	return false
}

// smallCard is the board's small card of card id on the code project.
func smallCard(t *testing.T, r *rig, ck *http.Cookie, id string) string {
	t.Helper()
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String()
	return faceOf(t, body, id)
}

// A queued card names the card it waits for with its title and state. A human's bare issue shows
// its title and state with no why line, and a merged card's state is where its chain stands, linked
// to the run.
func TestTheFootSaysWhereACardStands(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	now := time.Now()
	r.tasks.tasks = []factoryd.BoardTask{
		{Task: kernel.Task{ID: "t-a", Kind: "agent", Status: "waiting-deps", Repository: "sf/code", IssueNumber: 7, Source: kernel.SourceWebhook, CreatedAt: now,
			Objective: "Show the export\n\nShow it."}, WaitingOn: "#8"},
		{Task: kernel.Task{ID: "t-b", Kind: "agent", Status: "queued", Repository: "sf/code", IssueNumber: 8, Source: kernel.SourceWebhook, CreatedAt: now,
			Objective: "Write the export\n\nWrite it."}},
		{Task: kernel.Task{ID: "t-c", Kind: "agent", Status: "merged", Repository: "sf/code", IssueNumber: 9, Source: kernel.SourceWebhook, CreatedAt: now,
			PRNumber: 40, FinishedAt: &now, Objective: "Ship the export\n\nShip it."}, ChainRun: 812, ChainState: "running"},
	}
	if face := smallCard(t, r, ck, "t-a"); !strings.Contains(face, `<span class="it waits">waits for <a class="ref-link" href="#card=ai-software-factory-code/8">#8</a> <span class="ref-of">(Write the export, queued)</span></span>`) {
		t.Errorf("the waiting card does not name #8 with its title and state:\n%s", face)
	}
	face := smallCard(t, r, ck, "t-b")
	if !strings.Contains(face, `<p class="para"><strong class="title">Write the export</strong>.</p>`) || strings.Contains(face, `class="why"`) {
		t.Errorf("the bare issue's paragraph is not its title alone:\n%s", face)
	}
	if !strings.Contains(face, `<i class="dot" aria-hidden="true"></i>queued</span>`) {
		t.Errorf("the bare issue shows no state:\n%s", face)
	}
	if face := smallCard(t, r, ck, "t-c"); !strings.Contains(face, `/sf/code/actions/runs/812" target="_blank" rel="noopener">chain run 812</a></span>`) {
		t.Errorf("the merged card's state is not its chain's run:\n%s", face)
	}
}

// closeAsk records the factory's withdrawal of an ask of card id with its
// reason and moments, then a task_status row of each status.
func closeAsk(t *testing.T, r *rig, id, reason string, moments kernel.Moments, statuses ...string) {
	t.Helper()
	rows := []kernel.Event{
		{Kind: kernel.EventQuestionAsked, Actor: kernel.FactoryDecider, Detail: map[string]any{"question": "q"}},
		{Kind: kernel.EventQuestionWithdrawn, Actor: kernel.FactoryDecider, Detail: map[string]any{"reason": reason, "moments": moments}},
	}
	for _, s := range statuses {
		rows = append(rows, kernel.Event{Kind: kernel.EventTaskStatus, Actor: kernel.FactoryDecider, Detail: map[string]any{"status": s}})
	}
	for _, e := range rows {
		e.TaskID, e.Repository, e.Via = id, "sf/code", kernel.ViaFactoryd
		if _, err := r.events.Record(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
}

// A human card the factory closed by closing its ask reads why in place of
// "done" or "closed: <reason>"; an agent card keeps its state word.
func TestAFactoryCardInDoneSaysWhyItClosed(t *testing.T) {
	const reason = "sebastian reset the month's count at 07:30 UTC, so the cap card closes"
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	now := time.Now()
	card := func(id, kind, status string, n int64) factoryd.BoardTask {
		return factoryd.BoardTask{Task: kernel.Task{ID: id, Kind: kind, Status: status, Repository: "sf/code", IssueNumber: n, Source: kernel.SourceWebhook,
			CreatedAt: now, FinishedAt: &now, ClosingReason: "closed by sebastian", Objective: "Raise the month cap\n\nRaise it."}}
	}
	r.tasks.tasks = []factoryd.BoardTask{card("t-human", "human", "done", 1), card("t-bare", "human", "done", 2),
		card("t-agent", "agent", "done", 3), card("t-shut", "human", "closed", 4)}
	for _, id := range []string{"t-human", "t-agent", "t-shut"} {
		closeAsk(t, r, id, reason, nil, "done")
	}
	state := func(id string) string {
		face := r.do(httptest.NewRequest(http.MethodGet, "/cards/"+id, nil), ck).Body.String()
		_, st, _ := strings.Cut(face, `<span class="it st">`)
		st, _, _ = strings.Cut(st, "</span>")
		return htmlText(template.HTML(st))
	}
	for id, want := range map[string]string{
		"t-human": "needed you no more: " + reason,
		"t-bare":  "done",
		"t-agent": "done",
		"t-shut":  "needed you no more: " + reason,
	} {
		if got := state(id); got != want {
			t.Errorf("%s reads %q, want %q", id, got, want)
		}
	}
}
