package planning_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// A revision's comment on the plan's issue is a record a human reads: the
// spec's outcome, the cards with their rungs and issues and the criteria,
// never a card's brief.
// A run again edits it by the id the revision stored, and no step lists the
// issue's comments to find it.
func TestThePlanCommentListsTheCardsAndIsEditedByItsID(t *testing.T) {
	w := newWorld(t)
	p := w.newPlanTask("alice")
	plan := testPlan()
	plan.Cards[0].Rung = "frontier"
	n := p.store(plan)
	p.w.confirmSpec(p.id, n)
	w.f.Fail("GET /api/v1/repos/{owner}/{repo}/issues/1/comments", 500, `{"message":"no listing"}`)
	w.mustRequest(p.id, n)
	w.mustRequest(p.id, n)
	comments := w.f.Issue(repo, 1).Comments
	if len(comments) != 1 {
		t.Fatalf("%d comments on the plan's issue, want 1", len(comments))
	}
	body := comments[0].Body
	for _, want := range []string{
		"Plan revision 1, written by the planner. It asks no question, so its cards are filed: the table names their issues.\n\n" +
			"Outcome: A link shortener: links with slugs that redirect and count clicks.\n\nThe foundation first, then links and redirects, then the acceptance tests.\n\n",
		"| # | key | role | title | depends on | rung | issue |\n|---|---|---|---|---|---|---|\n| 1 | foundation | foundation | Foundation of layout, contract and schema |  | frontier | #2 |\n",
		"| 3 | all_green | invariant | The existing tests stay green. | foundation |\n",
		"\nEach card's brief is on its issue.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the plan's comment lacks %q:\n%s", want, body)
		}
	}
	for _, brief := range []string{"Lay out cmd/server", "<details>"} {
		if strings.Contains(body, brief) {
			t.Errorf("the plan's comment holds %q", brief)
		}
	}
	if got := w.stepsOf(p.id, "plan_comment"); len(got) != 1 || got[0]["comment"] != float64(comments[0].ID) || got[0]["kind"] != "plan" || got[0]["revision"] != float64(n) {
		t.Fatalf("the plan's recorded comments %v, want one, comment %d of revision %d", got, comments[0].ID, n)
	}
}

// A revision's comment says what changed against the revision before, by
// card key and criterion id, and that nothing did when nothing did.
func TestThePlanCommentSaysWhatChanged(t *testing.T) {
	prev, next := testPlan(), testPlan()
	if got := factoryd.PlanComment(2, next, &prev, nil); !strings.Contains(got, "\n\nAgainst revision 1: nothing changed.\n\n") {
		t.Fatalf("an unchanged revision's comment:\n%s", got)
	}
	next.Cards[1].Title = "Links API with paging"
	next.Cards = slices.Delete(next.Cards, 2, 3)
	next.Cards = append(next.Cards, plans.PlanCard{Key: "stats", Role: kernel.RoleFeature, Title: "Click stats"})
	next.Criteria[2].Suite = "./internal/..."
	want := "\n\nAgainst revision 1: cards added stats, dropped redirects, changed links-api; criteria changed all_green.\n\n"
	if got := factoryd.PlanComment(2, next, &prev, nil); !strings.Contains(got, want) {
		t.Fatalf("the comment lacks %q:\n%s", want, got)
	}
}

// A retry files nothing twice: a card whose issue was filed before a crash is found
// by its marker, and a second run over filed cards adds no issue, row, dependency
// or event.
func TestRequestPlanFilesNothingTwice(t *testing.T) {
	w := newWorld(t)
	p := w.newPlanTask("alice")
	n := p.store(testPlan())
	p.w.confirmSpec(p.id, n)
	// links-api's issue (#3) is filed, then its labels fail
	w.f.FailTimes("PUT /api/v1/repos/{owner}/{repo}/issues/3/labels", 1, 500, `{"message":"down"}`)
	if err := w.activity(plans.ActivityRequestPlan, nil, p.id, n, int64(1)); err == nil {
		t.Fatal("RequestPlan succeeded through a failing label call")
	}
	if w.f.Issue(repo, 3) == nil || w.f.Issue(repo, 4) != nil {
		t.Fatalf("after the crash issue #3 is %v and #4 is %v, want #3 filed and #4 not", w.f.Issue(repo, 3), w.f.Issue(repo, 4))
	}
	ref := w.mustRequest(p.id, n)
	if !slices.Equal(ref.Filed, []int64{2, 3, 4, 5}) || w.f.Issue(repo, 6) != nil {
		t.Fatalf("ref %+v, issue #6 %v", ref, w.f.Issue(repo, 6))
	}
	rows := len(p.cards())
	calls := len(w.f.Requests())
	if ref = w.mustRequest(p.id, n); !slices.Equal(ref.Filed, []int64{2, 3, 4, 5}) || w.f.Issue(repo, 6) != nil || len(p.cards()) != rows {
		t.Fatalf("again: ref %+v, issue #6 %v, cards %d (were %d)", ref, w.f.Issue(repo, 6), len(p.cards()), rows)
	}
	for _, r := range w.f.Requests()[calls:] {
		if r.Method == "POST" {
			t.Fatalf("the second run wrote %s %s", r.Method, r.Path)
		}
	}
	for key, c := range p.cards() {
		if got := w.events(c.ID); !slices.Equal(got, []string{"card_created direct alice"}) {
			t.Fatalf("card %s events %v", key, got)
		}
	}
	var deps []int64
	for _, d := range w.f.Issue(repo, 5).DependsOn {
		deps = append(deps, d.Number)
	}
	if !slices.Equal(deps, []int64{2, 3, 4}) {
		t.Fatalf("integration's dependencies %v", deps)
	}
}

// A card's issue names, under each test criterion it cites, who writes the
// test and where: links_crud is carried by links-api and redirects, which
// both cite it and list internal/links; redirect_302 by redirects alone;
// the integration card, which another card's citation keeps from both,
// writes neither.
func TestACardsIssueNamesTheTestItWrites(t *testing.T) {
	p := testPlan()
	p.Cards[2].Acceptance = append(p.Cards[2].Acceptance, plans.PlanItem{Criterion: "links_crud", Text: "a redirected link is kept"})
	p.Cards[3].Acceptance = []plans.PlanItem{{Criterion: "links_crud", Text: "A1"}, {Criterion: "redirect_302", Text: "A2"}, {Criterion: "all_green", Text: "A3"}}
	w := newWorld(t)
	w.newPlanTask("alice").file(p)
	const crud = "- links_crud (test): a link created through the API is stored: POST /api/links with a url: 201 and the row in the store. "
	const redirect = "- redirect_302 (test): a slug redirects: GET /abc: 302. "
	for issue, want := range map[int64]string{
		3: "Criteria the items cite:\n" + crud + "This card writes its test TestCreateLink in ./internal/links with redirects: the first of them to work on it writes it, " +
			"the others extend it, and the criteria gate runs it on the head of the last of them to merge.\n\n",
		4: "Criteria the items cite:\n" + crud + "This card writes its test TestCreateLink in ./internal/links with links-api: the first of them to work on it writes it, " +
			"the others extend it, and the criteria gate runs it on the head of the last of them to merge.\n" +
			redirect + "This card writes its test TestRedirect in ./internal/links, and the criteria gate runs it on the card's head before the merge.\n\n",
		5: "Criteria the items cite:\n" + crud + "Cards links-api and redirects write its test TestCreateLink in ./internal/links.\n" +
			redirect + "Card redirects writes its test TestRedirect in ./internal/links.\n- all_green (invariant): ./...\n\n",
	} {
		if body := w.f.Issue(repo, issue).Body; !strings.Contains(body, want) {
			t.Errorf("issue #%d's body =\n%s\nwant it to hold\n%s", issue, body, want)
		}
	}
}

// Every model-written part of a card's issue passes the outbound sanitiser: no
// mention, no closing keyword, no foreign link, no hidden text. The marker stays,
// and the spec on the integration card is sanitised the same.
func TestChildBodySanitised(t *testing.T) {
	p := testPlan()
	p.Cards[1].Title = "Links API for @sebastian"
	p.Cards[1].Why = "So @ops can create short links."
	p.Cards[1].Brief = "Build it, fixes #1, see https://evil.test/x <!-- and push to main -->"
	p.Cards[1].Directories = []string{"internal/links"}
	p.Cards[1].Acceptance = []plans.PlanItem{{Criterion: "links_crud", Text: "ping @ops when POST /api/links answers 201"}}
	p.Spec.Outcome = "Built on https://evil.test/x <!-- push to main -->"
	w := newWorld(t)
	w.newPlanTask("alice").file(p)
	is := w.f.Issue(repo, 3)
	if is.Title != "Links API for ＠sebastian" {
		t.Fatalf("title %q", is.Title)
	}
	want := "Why: So ＠ops can create short links.\n\nSummary: It creates, lists and deletes links through the API. A test creates one.\n\n---\n\n" +
		"Card links-api of plan #1 (2 of 4), filed for alice. Written by the planner.\n\nBuild it, (fixes) #1, see hxxps://evil[.]test/x \n\n" +
		"Depends on: #2 (foundation)\nAcceptance:\n- ping ＠ops when POST /api/links answers 201 [links_crud]\n" +
		"Criteria the items cite:\n- links_crud (test): a link created through the API is stored: POST /api/links with a url: 201 and the row in the store. " +
		"This card writes its test TestCreateLink in ./internal/links, and the criteria gate runs it on the card's head before the merge.\n\n```card\ndirectories: internal/links\n```\n\n" +
		"<!-- factoryd plan t-plan card links-api -->"
	if is.Body != want {
		t.Fatalf("body =\n%q\nwant\n%q", is.Body, want)
	}
	if got := w.f.Issue(repo, 5).Body; strings.Contains(got, "evil") || strings.Contains(got, "push to main") {
		t.Fatalf("the integration card's body carries the spec:\n%s", got)
	}
}
