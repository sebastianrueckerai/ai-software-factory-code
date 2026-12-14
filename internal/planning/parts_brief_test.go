package planning_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// briefWorld files linkPlan with one question, answered as recommended,
// through the plan's confirmation, and ends its foundation card with a
// summary of its agent's.
func briefWorld(t *testing.T) (*world, map[string]kernel.Task) {
	t.Helper()
	w := partsWorld(t)
	p := linkPlan()
	p.cards.Questions = []answers.Question{{Text: "Does a link expire after a day?", Choices: []string{"yes", "no"},
		Changes: []string{"links get a ttl", "links stay"}, Recommended: "no", Grounds: "nobody asked for expiry"}}
	w.fileFirstPath(p)
	w.askOnly()
	ctx := context.Background()
	if err := w.pg.AnswerPlanQuestion(ctx, "t-plan", 1, 1, "", "no", "sebastian"); err != nil {
		t.Fatal(err)
	}
	cards := w.confirmAt(2)
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, cards["foundation"].ID); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.SetAgentSummary(ctx, cards["foundation"].ID, "I laid out cmd/server. TestEndToEndHealth covers it."); err != nil {
		t.Fatal(err)
	}
	return w, cards
}

// The brief of a plan's third card holds its place in the plan, the plan's
// cards with their states, its outcome and glossary, the answered question and
// what the cards it depends on delivered: the foundation, done, and not
// links-api, still queued.
func TestCardBriefOfAPlanChild(t *testing.T) {
	w, cards := briefWorld(t)
	got, err := w.pg.CardBrief(context.Background(), cards["redirects"].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text.Title != "Redirects and clicks" || got.Text.Why != "So a short link takes its visitor to the long one." ||
		got.Text.Summary != "A slug answers 302 and counts a click. A test follows one redirect." {
		t.Errorf("text = %+v", got.Text)
	}
	if want := []factoryd.PlanItem{{Criterion: "redirect_302", Text: "GET /abc answers 302"}}; !reflect.DeepEqual(got.Acceptance, want) {
		t.Errorf("acceptance = %+v, want %+v", got.Acceptance, want)
	}
	if len(got.Criteria) != 1 || got.Criteria[0].ID != "redirect_302" {
		t.Errorf("criteria = %+v, want the one the item cites", got.Criteria)
	}
	n := func(key string) int { return int(cards[key].IssueNumber) }
	foundation := factoryd.CardRef{Issue: n("foundation"), Title: "Foundation of layout, contract and schema", State: "done"}
	linksAPI := factoryd.CardRef{Issue: n("links-api"), Title: "Links API", State: "queued"}
	slices.SortFunc(got.DependsOn, func(a, b factoryd.CardRef) int { return a.Issue - b.Issue })
	if want := []factoryd.CardRef{foundation, linksAPI}; !reflect.DeepEqual(got.DependsOn, want) {
		t.Errorf("depends on = %+v, want the foundation the plan adds and links-api %+v", got.DependsOn, want)
	}
	if want := []factoryd.DeliveredCard{{Card: foundation, Summary: "I laid out cmd/server. TestEndToEndHealth covers it."}}; !reflect.DeepEqual(got.Delivered, want) {
		t.Errorf("delivered = %+v, want %+v", got.Delivered, want)
	}
	pl := got.Plan
	if pl == nil {
		t.Fatal("the brief holds no plan")
	}
	if pl.Task != "t-plan" || pl.Issue != 1 || pl.Name != "Link shortener" || pl.Key != "redirects" || pl.Role != "feature" || pl.Index != 3 || pl.Of != 4 {
		t.Errorf("place = %+v, want card redirects, feature, 3 of 4 of t-plan #1", pl)
	}
	if pl.Outcome != "A link shortener: links with slugs that redirect and count clicks." || !reflect.DeepEqual(pl.Glossary, []string{"slug: the short key a link gets"}) ||
		pl.Summary != "The foundation first, then links and redirects, then the acceptance tests." {
		t.Errorf("outcome, glossary or summary = %+v", pl)
	}
	if want := []factoryd.CardRef{foundation, linksAPI, {Issue: n("redirects"), Title: "Redirects and clicks", State: "queued"},
		{Issue: n("integration"), Title: "Integration through acceptance tests", State: "queued"}}; !reflect.DeepEqual(pl.Cards, want) {
		t.Errorf("plan cards = %+v, want %+v", pl.Cards, want)
	}
	if want := []factoryd.AnsweredQuestion{{Question: "Does a link expire after a day?", Answer: "no"}}; !reflect.DeepEqual(pl.Answers, want) {
		t.Errorf("answers = %+v, want %+v", pl.Answers, want)
	}
	if pl.Brief != (factoryd.BriefText{Title: "Link shortener", Body: "Build a link shortener."}) {
		t.Errorf("the plan's own brief = %+v", pl.Brief)
	}
}

// The gateway reads a session's card brief at POST /internal/brief: the
// AgentText of the body's task, 404 for a card the store does not hold,
// 400 for a body that names none.
func TestCardBriefHandlerAnswersTheAgentText(t *testing.T) {
	w := partsWorld(t)
	w.create(kernel.Task{ID: "t-h", Kind: "agent", Track: policy.TrackDirect, Repository: repo, IssueNumber: 9, Objective: "Tidy the docs\n\nTidy them.", Why: "They drift."})
	h := factoryd.CardBriefHandler(w.pg)
	for body, want := range map[string]struct {
		status int
		text   string
	}{
		`{"task_id":"t-h"}`:    {http.StatusOK, `{"text":"Tidy the docs\n\nWhy: They drift.\n\nTidy them."}` + "\n"},
		`{"task_id":"t-none"}`: {http.StatusNotFound, "card t-none: not found\n"},
		`{}`:                   {http.StatusBadRequest, "the body names no task_id\n"},
	} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/internal/brief", strings.NewReader(body)))
		if rr.Code != want.status || rr.Body.String() != want.text {
			t.Errorf("%s: %d %q, want %d %q", body, rr.Code, rr.Body.String(), want.status, want.text)
		}
	}
}
