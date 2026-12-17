package console

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// cases.FaceOf is the face of card id: the first card article in section that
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

// The card's money nets the gateway's holds, the figure its caps and
// floor count: 4.50 settled and 0.40 held of 5.00 warns on the face and
// on the opened card's head, and its life shows 4.90 spent.
func TestBoardLeftNetsHolds(t *testing.T) {
	r := fundRig(t)
	r.set(t, "", kernel.Task{ID: "t-e", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 13, Objective: "Use a replica?",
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

func humanAsk(id string, issue int64, choices ...cases.QuestionChoice) cardfaces.BoardTask {
	return cardfaces.BoardTask{Task: kernel.Task{ID: id, Kind: "human", Status: "waiting-human", Repository: "sf/code", IssueNumber: issue,
		Objective: "Which store?"},
		Escalation: "Which store keeps the snapshots?",
		Question: &cases.HumanQuestion{Ask: "Which store keeps the snapshots?", Why: "Two stores fit.", Info: "Postgres is shared, SQLite is local.",
			Recommendation: "Postgres", Source: "the agent", Choices: choices}}
}
