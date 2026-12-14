package projects_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// templateCards are the ids of pull request #1's cards, newest first.
func (r *templateRig) cards() []string {
	r.t.Helper()
	cards, err := r.pg.TasksByPR(context.Background(), templateRepo, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for _, c := range cards {
		ids = append(ids, c.ID)
	}
	return ids
}

func (r *templateRig) task(id string) kernel.Task {
	r.t.Helper()
	task, ok, err := r.pg.Task(context.Background(), id)
	if err != nil || !ok {
		r.t.Fatalf("task %s: %v %v", id, ok, err)
	}
	return task
}

// failCard fails pull request #1's card id as its run does: it ends the
// card, and Finish closes the pull request as the bot; reviewed says
// whether the run took it to in-review first.
func (r *templateRig) failCard(id string, reviewed bool) {
	r.t.Helper()
	ctx := context.Background()
	if reviewed {
		if _, err := r.pg.Record(ctx, kernel.Event{TaskID: id, Repository: templateRepo, Kind: factoryd.EventTaskStatus, Detail: map[string]any{"status": "in-review", "gate": factoryd.GateApproval}}); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := r.pg.TransitionTask(ctx, id, []string{"queued"}, "failed"); err != nil {
		r.t.Fatal(err)
	}
	r.fj.Close(templateRepo, 1, r.fj.BotUser)
}

// refuse is the final line of card id's timeline, as the policy gate wrote
// it for a change to a class forbidden to agents.
func (r *templateRig) refuse(id string) {
	r.t.Helper()
	if err := r.reg.Timeline.Append(context.Background(), id, "final", map[string]any{"state": "failed",
		"reason": "policy: policy version 656: risk class forbidden is forbidden to agents: .forgejo/workflows/ci.yml"}); err != nil {
		r.t.Fatal(err)
	}
}

// closedByFactoryd reports whether card id's close was recorded as factoryd's
// and confirmed.
func (r *templateRig) closedByFactoryd(id string) (recorded, confirmed bool) {
	r.t.Helper()
	ctx := context.Background()
	events, err := r.pg.IntakeEvents(ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	recorded = slices.ContainsFunc(events, func(e factoryd.IntakeEvent) bool { return e.Kind == factoryd.IntakeFactoryClosed })
	open, err := r.pg.UnconfirmedFactoryCloses(ctx, 0, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	return recorded, !slices.ContainsFunc(open, func(e factoryd.IntakeEvent) bool { return e.TaskID == id })
}

func TestTheOpeningPassFilesACardForTheOpenedPullRequestAndStartsItsRun(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	cards := r.cards()
	if len(cards) != 1 {
		t.Fatalf("cards %v, want the opening pass's one", cards)
	}
	row := r.task(cards[0])
	if row.Source != factoryd.SourceTemplateUpdate || row.PRNumber != 1 || row.IssueNumber != 2 || row.Repository != templateRepo ||
		row.Status != "queued" || row.Track != "direct" || row.Process != "" {
		t.Fatalf("stored row = %+v, want a queued direct-track card with no process of pull request #1 and issue #2", row)
	}
	if got := r.wf.Started(); !slices.Equal(got, []string{row.ID}) {
		t.Fatalf("started %v, want the card's run", got)
	}
	is := r.fj.Issue(templateRepo, 2)
	if is == nil || is.Title != "Update the project from its template ts-go" ||
		!strings.HasPrefix(is.Body, "Why: The template ts-go changed since the project took it, and the project lacks the changes.\n\n") ||
		!strings.Contains(is.Body, "factoryd opened pull request #1 (Template update) for template ts-go") ||
		!strings.Contains(is.Body, "The card's merge merges the pull request.") {
		t.Fatalf("issue %+v", is)
	}
	if want := []string{"improvement", "state/queued"}; !slices.Equal(is.Labels, want) {
		t.Errorf("labels %v, want %v", is.Labels, want)
	}
}

func TestAKeptPullRequestWithItsCardIsNotFiledAgain(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	r.template("deploy/smoke.sh", "curl -f [[.Name]]\n")
	r.pass(0)
	r.pass(0)
	if len(r.cards()) != 1 || r.fj.Issue(templateRepo, 3) != nil {
		t.Fatalf("cards %v, want the one card of the first pass", r.cards())
	}
}

func TestAPullRequestThatCameBeforeCardsGetsItsCardFromTheKeepingPass(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	r.withCards()
	r.pass(1)
	cards := r.cards()
	if len(cards) != 1 || r.task(cards[0]).IssueNumber != 2 || r.fj.Issue(templateRepo, 2) == nil {
		t.Fatalf("cards %v, want the old pull request filed a card on issue #2", cards)
	}
	r.pass(0)
	if len(r.cards()) != 1 {
		t.Errorf("cards %v, want no second card", r.cards())
	}
}

func TestACardItsFailureClosedIsFiledAgainOncePerPullRequest(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	first := r.cards()
	if len(first) != 1 {
		t.Fatalf("cards %v, want the opening pass's one", first)
	}
	r.failCard(first[0], false)
	before := len(r.writes())
	r.logs.reset()
	r.pass(1)
	cards := r.cards()
	if r.state(1) != "open" || len(cards) != 2 || cards[1] != first[0] {
		t.Fatalf("pull request %q, cards %v: want #1 reopened with a second card", r.state(1), cards)
	}
	again := r.task(cards[0])
	if again.Source != factoryd.SourceTemplateUpdate || again.Status != "queued" || again.IssueNumber != 3 || !slices.Equal(r.wf.Started(), []string{first[0], again.ID}) {
		t.Fatalf("card %+v, started %v: want a queued card on issue #3 whose run started", again, r.wf.Started())
	}
	if want := "project demo-app: template update: reopened pull request #1: card " + first[0] + " failed before any gate judged it, filed again\n"; !strings.Contains(r.logs.String(), want) {
		t.Fatalf("log:\n%s\nwant %q", r.logs, want)
	}
	if !slices.Contains(r.writes()[before:], "PATCH /api/v1/repos/demo-app/demo-app/pulls/1 basic factory-agent") {
		t.Fatalf("writes %q, want the bot's reopen", r.writes()[before:])
	}
	if recorded, confirmed := r.closedByFactoryd(first[0]); r.state(2) != "closed" || !slices.Contains(r.comments(2), "factory-agent: Filed again as #3.") || !recorded || !confirmed {
		t.Fatalf("issue #2 %q, comments %q, recorded %v, confirmed %v: want the failed card closed as factoryd's", r.state(2), r.comments(2), recorded, confirmed)
	}
	r.pass(0)
	if len(r.cards()) != 2 || r.fj.Issue(templateRepo, 4) != nil || r.state(1) != "open" {
		t.Fatalf("cards %v: the kept pull request has its card", r.cards())
	}
	r.failCard(again.ID, false)
	r.pass(0)
	if r.state(1) != "closed" || len(r.cards()) != 2 || r.fj.Issue(templateRepo, 4) != nil ||
		!strings.Contains(r.logs.String(), "project demo-app: template update: waiting: #1 closed unmerged; the template's next change reopens it\n") {
		t.Fatalf("pull request %q, cards %v\n%s: want the second failure's close to stand", r.state(1), r.cards(), r.logs)
	}
}

func TestACardThatReachedItsGatesLeavesItsFailureCloseStanding(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	r.failCard(r.cards()[0], true)
	before := len(r.writes())
	r.logs.reset()
	r.pass(0)
	if got := r.writes()[before:]; len(got) != 0 || r.state(1) != "closed" || len(r.cards()) != 1 || r.state(2) != "open" ||
		!strings.Contains(r.logs.String(), "project demo-app: template update: waiting: #1 closed unmerged; the template's next change reopens it\n") {
		t.Fatalf("writes %q, pull request %q, issue %q\n%s", got, r.state(1), r.state(2), r.logs)
	}
}

func TestAnOpenPullRequestWhoseOneCardFailedBeforeItsGatesGetsTheDueCard(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	first := r.cards()[0]
	r.failCard(first, false)
	r.reopen(1)
	r.pass(1)
	if cards := r.cards(); len(cards) != 2 || cards[1] != first || r.task(cards[0]).Status != "queued" || r.state(2) != "closed" {
		t.Fatalf("cards %v, issue #2 %q: want the due card filed and the failed one closed", cards, r.state(2))
	}
}

func TestACardTheGateRefusedAsForbiddenToAgentsIsFiledAgainAfterEveryClose(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	r.failCard(r.cards()[0], false)
	r.pass(1)
	refused := r.cards()[0]
	r.failCard(refused, true)
	r.refuse(refused)
	before := len(r.writes())
	r.logs.reset()
	r.pass(1)
	cards := r.cards()
	if r.state(1) != "open" || len(cards) != 3 || cards[1] != refused {
		t.Fatalf("pull request %q, cards %v: want #1 reopened with a third card", r.state(1), cards)
	}
	again := r.task(cards[0])
	if again.Source != factoryd.SourceTemplateUpdate || again.Status != "queued" || again.IssueNumber != 4 || r.wf.Started()[len(r.wf.Started())-1] != again.ID {
		t.Fatalf("card %+v, started %v: want a queued card on issue #4 whose run started", again, r.wf.Started())
	}
	if want := "project demo-app: template update: reopened pull request #1: card " + refused + " was refused as forbidden to agents, which a factory pull request is not, filed again\n"; !strings.Contains(r.logs.String(), want) {
		t.Fatalf("log:\n%s\nwant %q", r.logs, want)
	}
	if !slices.Contains(r.writes()[before:], "PATCH /api/v1/repos/demo-app/demo-app/pulls/1 basic factory-agent") {
		t.Fatalf("writes %q, want the bot's reopen", r.writes()[before:])
	}
	if recorded, _ := r.closedByFactoryd(refused); r.state(3) != "closed" || !slices.Contains(r.comments(3), "factory-agent: Filed again as #4.") || !recorded {
		t.Fatalf("issue #3 %q, comments %q: want the refused card closed as factoryd's", r.state(3), r.comments(3))
	}
	r.pass(0)
	if len(r.cards()) != 3 || r.fj.Issue(templateRepo, 5) != nil {
		t.Fatalf("cards %v: the kept pull request has its card", r.cards())
	}
	r.failCard(again.ID, true)
	if err := r.reg.Timeline.Append(context.Background(), again.ID, "final", map[string]any{"state": "failed", "reason": "factory pull request: checks failed: the checks failed on c9"}); err != nil {
		t.Fatal(err)
	}
	r.pass(0)
	if r.state(1) != "closed" || len(r.cards()) != 3 || r.fj.Issue(templateRepo, 5) != nil ||
		!strings.Contains(r.logs.String(), "project demo-app: template update: waiting: #1 closed unmerged; the template's next change reopens it\n") {
		t.Fatalf("pull request %q, cards %v\n%s: want the new card's failure to stand", r.state(1), r.cards(), r.logs)
	}
}

func TestANewPullRequestClosesTheCardTheGateRefused(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	refused := r.cards()[0]
	r.failCard(refused, true)
	r.refuse(refused)
	r.template("deploy/smoke.sh", "curl -f [[.Name]]\n")
	r.pass(0)
	if !r.branchGone() || r.fj.Issue(templateRepo, 3) != nil || r.state(2) != "open" {
		t.Fatalf("branch gone %v, issue #2 %q: want the branch deleted, nothing else yet", r.branchGone(), r.state(2))
	}
	r.pass(1)
	if r.fj.Issue(templateRepo, 3) == nil || r.state(3) != "open" || len(r.cards()) != 1 || r.fj.Issue(templateRepo, 4) == nil {
		t.Fatalf("cards of #1 %v: want #3 open with its card on issue #4", r.cards())
	}
	if recorded, _ := r.closedByFactoryd(refused); r.state(2) != "closed" || !slices.Contains(r.comments(2), "factory-agent: Pull request #3 replaces #1. Its card is #4.") || !recorded {
		t.Fatalf("issue #2 %q, comments %q: want the refused card closed as factoryd's", r.state(2), r.comments(2))
	}
}

func TestAPullRequestsCardsComeNewestFirstAndOnlyAnInReviewCardReachedTheGates(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "template", "TRUNCATE tasks CASCADE")
	at := time.Date(2026, 10, 13, 20, 19, 0, 0, time.UTC)
	for i, c := range []struct {
		id string
		pr int64
	}{{"t-new", 9}, {"t-old", 9}, {"t-other", 10}} {
		if err := s.CreateTask(ctx, kernel.Task{ID: c.id, Kind: "agent", Status: "queued", Repository: "sf/r", Source: factoryd.SourceTemplateUpdate,
			PRNumber: c.pr, CreatedAt: at.Add(-time.Duration(i) * time.Minute), Track: "direct"}); err != nil {
			t.Fatal(err)
		}
	}
	cards, err := s.TasksByPR(ctx, "sf/r", 9)
	if err != nil || len(cards) != 2 || cards[0].ID != "t-new" || cards[1].ID != "t-old" || cards[1].PRNumber != 9 {
		t.Fatalf("TasksByPR(sf/r, 9) = %+v, %v; want t-new, then t-old", cards, err)
	}
	if card, ok, err := s.TaskByPR(ctx, "sf/r", 9); err != nil || !ok || card.ID != "t-new" {
		t.Fatalf("TaskByPR(sf/r, 9) = %s, %v, %v; want the newest, t-new", card.ID, ok, err)
	}
	if err := s.MarkStarted(ctx, "t-old"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionTask(ctx, "t-old", []string{"running"}, "in-review"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t-old", "t-new"} {
		if err := s.TransitionTask(ctx, id, []string{"queued", "in-review"}, "failed"); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]bool{"t-old": true, "t-new": false} {
		if got, err := s.ReachedReview(ctx, id); err != nil || got != want {
			t.Errorf("ReachedReview(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
}

// meetMain makes main equal the render, so the next pass closes the pull request.
func (r *templateRig) meetMain() {
	r.fj.Commit(templateRepo, "main", "by hand", map[string]string{templateCI: templateRenderedCI, "deploy/smoke.sh": templateRenderedSmoke})
}

func TestTheCloseOfAPullRequestWithACardEndsTheCardAsFactorydsRecordedClose(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	card := r.cards()[0]
	r.meetMain()
	before := len(r.writes())
	r.pass(0)
	const reason = "main's files equal the template's"
	want := []string{"POST /api/v1/repos/demo-app/demo-app/issues/2/comments basic factory-agent",
		"PATCH /api/v1/repos/demo-app/demo-app/issues/2 basic factory-agent",
		"POST /api/v1/repos/demo-app/demo-app/issues/1/comments basic factory-agent",
		"DELETE /api/v1/repos/factory-projects/demo-app/branches/factory%2Ftemplate-update token projects-tok",
		"PATCH /api/v1/repos/demo-app/demo-app/pulls/1 token projects-tok"}
	if got := r.writes()[before:]; !slices.Equal(got, want) {
		t.Fatalf("writes %q\nwant %q: the card's comment and close come first, then the pull request's comment comes before the branch's delete and the pull request's close", got, want)
	}
	if r.state(1) != "closed" || r.state(2) != "closed" {
		t.Errorf("pull request %q, issue %q", r.state(1), r.state(2))
	}
	if want := []string{"factory-agent: Closing this pull request: " + reason + "."}; !slices.Equal(r.comments(1), want) {
		t.Errorf("pull request comments %q, want %q", r.comments(1), want)
	}
	comment := "Closing pull request #1: " + reason + ". This card ends with it."
	if want := []string{"factory-agent: " + comment}; !slices.Equal(r.comments(2), want) {
		t.Errorf("issue comments %q, want %q", r.comments(2), want)
	}
	events, err := r.pg.IntakeEvents(context.Background(), card)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(events, func(e factoryd.IntakeEvent) bool { return e.Kind == factoryd.IntakeFactoryClosed })
	if _, confirmed := r.closedByFactoryd(card); i < 0 || events[i].CommentID != 2 || events[i].Body != comment || !confirmed {
		t.Errorf("intake events %+v, confirmed %v; want the close of issue #2 recorded with %q and confirmed", events, confirmed, comment)
	}
}

func TestACommentForgejoRefusesLeavesThePullRequestOpenForTheNextPass(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	r.meetMain()
	r.faults.failNext(http.MethodPost, "/issues/1/comments")
	r.pass(0)
	if r.state(1) != "open" || len(r.comments(1)) != 0 {
		t.Fatalf("after the refused comment: pull request %q, comments %q; want open and none", r.state(1), r.comments(1))
	}
	r.pass(0)
	want := []string{"factory-agent: Closing this pull request: main's files equal the template's."}
	if r.state(1) != "closed" || !slices.Equal(r.comments(1), want) {
		t.Fatalf("after the retry: pull request %q, comments %q; want closed and %q", r.state(1), r.comments(1), want)
	}
}

func TestACloseForgejoRefusesAfterTheCommentIsRetriedWithoutASecondComment(t *testing.T) {
	for step, fault := range map[string][2]string{"the branch's delete": {http.MethodDelete, "/branches/"}, "the pull request's close": {http.MethodPatch, "/pulls/1"}} {
		t.Run(step, func(t *testing.T) {
			r := newTemplateRig(t, templateStage15Main())
			r.pass(0)
			r.meetMain()
			r.faults.failNext(fault[0], fault[1])
			r.pass(0)
			want := []string{"factory-agent: Closing this pull request: main's files equal the template's."}
			if r.state(1) != "open" || !slices.Equal(r.comments(1), want) {
				t.Fatalf("%s refused: pull request %q, comments %q, want open and %q", step, r.state(1), r.comments(1), want)
			}
			r.pass(0)
			if r.state(1) != "closed" || !slices.Equal(r.comments(1), want) {
				t.Errorf("%s refused, after the next pass: pull request %q, comments %q; want closed and %q once", step, r.state(1), r.comments(1), want)
			}
		})
	}
}

// reopen reopens pull request n as the bot does.
func (r *templateRig) reopen(n int64) { r.edit(n, `{"state":"open"}`) }

// edit patches pull request n as the bot does.
func (r *templateRig) edit(n int64, body string) {
	r.t.Helper()
	req, err := http.NewRequest(http.MethodPatch, r.fj.URL+"/api/v1/repos/"+templateRepo+"/pulls/"+strconv.FormatInt(n, 10), strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.SetBasicAuth(r.fj.BotUser, r.fj.BotPassword)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		r.t.Fatalf("patch of #%d: %s", n, resp.Status)
	}
}
