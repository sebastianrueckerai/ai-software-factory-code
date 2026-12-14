package intake_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// filingAsk is the ask of a chat's human card.
var filingAsk = factoryd.HumanAsk{Q: factoryd.HumanQuestion{Ask: "Config?", Why: "w", Info: "i"}, By: writer, Asker: "agent", Via: factoryd.ViaChat}

// filingChatCard files the chat's human card id titled title, which asks at
// once, on the code repository of store.
func filingChatCard(r *rig, store interface {
	CreateHumanCard(ctx context.Context, t kernel.Task, ask factoryd.HumanAsk) (kernel.Task, bool, error)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
}, id, title string) (kernel.Task, forge.IssueRef, error) {
	return factoryd.FileHumanCard(context.Background(), store, r.f, filingRepo, factoryd.BriefText{Title: title, Body: "body"}, []string{"human"},
		kernel.Task{ID: id, Source: factoryd.SourceChat}, filingAsk)
}

// filingStanding stores the chat's human card id on issue n, with its ask,
// as a card that stands.
func filingStanding(t *testing.T, r *rig, id string, n int64) {
	t.Helper()
	if _, created, err := r.pg.CreateHumanCard(context.Background(), kernel.Task{ID: id, Repository: codeRepo, IssueNumber: n, Source: factoryd.SourceChat,
		Objective: "standing"}, filingAsk); err != nil || !created {
		t.Fatalf("the standing card: %v, %v", created, err)
	}
}

// filingNoAgents makes the code project one agents do not work on.
func filingNoAgents(r *rig) {
	none := seedProject(codeRepo)
	none.Agents = policy.AgentsNone
	r.setPolicy(treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: none}))
}

// filingTouched are the paths of the requests to issue n of the code
// repository or below it: its labels, comments, state and the rest.
func filingTouched(fj *forgetest.Forgejo, n int64) []string {
	var out []string
	for _, q := range fj.Requests() {
		if strings.Contains(q.Path+"/", fmt.Sprintf("/repos/%s/issues/%d/", codeRepo, n)) {
			out = append(out, q.Path)
		}
	}
	return out
}

// filingNotHeld answers TaskByIssue as the read did before an overlapping
// attempt stored its card.
type filingNotHeld struct{ *factoryd.PGStore }

func (filingNotHeld) TaskByIssue(context.Context, string, int64) (kernel.Task, bool, error) {
	return kernel.Task{}, false, nil
}

// A human card's row and its ask row land in one transaction. The webhook
// intake's failed one answers an error, so Forgejo delivers it again, and
// leaves neither row; the person's issue is not written to before the card
// exists. The redelivery files the card whole and mirrors its state.
func TestTheWebhookFilesNoHumanCardWhenItsTransactionFails(t *testing.T) {
	r := newRig(t, "filing")
	filingNoAgents(r)
	r.fj.AddIssue(codeRepo, writer, "Decide the colour", "red or blue", "human")
	lift := filingRefuse(t, r.pg, "INSERT", "events", "NEW.kind = 'question_asked'")
	payload := issuePayload("opened", 1, writer, "Decide the colour", "red or blue", "human")
	if rr := r.post("issues", payload); rr.Code == 200 {
		t.Fatalf("the failed delivery answered %d, want an error so Forgejo delivers it again", rr.Code)
	}
	if tasks, asks := filingCount(t, r.pg, `SELECT count(*) FROM tasks`), filingCount(t, r.pg, `SELECT count(*) FROM events WHERE kind = 'question_asked'`); tasks != 0 || asks != 0 {
		t.Fatalf("%d card rows and %d ask rows stand after a failed transaction, want none", tasks, asks)
	}
	if touched := filingTouched(r.fj, 1); len(touched) != 0 {
		t.Fatalf("the person's issue was touched: %q", touched)
	}
	lift()
	if rr := r.post("issues", payload); rr.Code != 200 {
		t.Fatalf("the redelivery answered %d: %s", rr.Code, rr.Body)
	}
	card, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, 1)
	if err != nil || !ok || card.Kind != "human" || card.Status != "waiting-agent" || filingCount(t, r.pg, `SELECT count(*) FROM tasks`) != 1 ||
		filingEvents(t, r.pg, card.ID, factoryd.EventQuestionAsked) != 1 {
		t.Fatalf("card %+v (%v, %v), want one waiting-agent human card on #1 with its one ask", card, ok, err)
	}
	if touched := filingTouched(r.fj, 1); !slices.Contains(touched, "/api/v1/repos/"+codeRepo+"/issues/1/labels") {
		t.Fatalf("requests to the issue after the redelivery %q, want its state labels", touched)
	}
}

// A queued agent card of a project agents no longer work on moves to the
// human lane with its ask at its issue's next delivery. A failed
// transaction leaves the card queued and askless and the issue untouched;
// the redelivery moves it, and no workflow starts.
func TestAHumanLaneMoveLeavesTheQueuedCardWhenItsTransactionFails(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	r.fj.AddIssue(codeRepo, writer, "Add the runner", "objective body", "agent")
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-q", Repository: codeRepo, Status: "queued", Kind: "agent", IssueNumber: 1,
		Objective: "Add the runner\n\nobjective body", Author: writer, Source: factoryd.SourceWebhook, Track: policy.TrackDirect, Process: "maintenance",
		RequiredCapabilities: []string{policy.ClassCoder}}); err != nil {
		t.Fatal(err)
	}
	filingNoAgents(r)
	lift := filingRefuse(t, r.pg, "INSERT", "events", "NEW.kind = 'question_asked'")
	payload := issuePayload("label_updated", 1, writer, "Add the runner", "objective body", "agent")
	if rr := r.post("issue_label", payload); rr.Code == 200 {
		t.Fatalf("the failed delivery answered %d, want the failed transaction's error", rr.Code)
	}
	if got, _, err := r.pg.Task(ctx, "t-q"); err != nil || got.Kind != "agent" || got.Status != "queued" || filingEvents(t, r.pg, "t-q", factoryd.EventQuestionAsked) != 0 {
		t.Fatalf("card %+v (%v), want it queued and askless", got, err)
	}
	if touched := filingTouched(r.fj, 1); len(touched) != 0 {
		t.Fatalf("the person's issue was touched: %q", touched)
	}
	lift()
	if rr := r.post("issue_label", payload); rr.Code != 200 {
		t.Fatalf("the redelivery answered %d: %s", rr.Code, rr.Body)
	}
	if got, _, err := r.pg.Task(ctx, "t-q"); err != nil || got.Kind != "human" || got.Status != "waiting-agent" || filingEvents(t, r.pg, "t-q", factoryd.EventQuestionAsked) != 1 {
		t.Fatalf("card %+v (%v), want it moved with its ask", got, err)
	}
	if touched := filingTouched(r.fj, 1); !slices.Contains(touched, "/api/v1/repos/"+codeRepo+"/issues/1/labels") {
		t.Fatalf("requests to the issue after the move %q, want its state labels", touched)
	}
	if started := r.wf.Started(); len(started) != 0 {
		t.Fatalf("started %v, want no workflow for a human card", started)
	}
}

// A human card that asks at once and whose transaction fails leaves its
// issue open, unlike an agent card's: the retry, which has a new task id,
// takes it on, so one open issue stands, held by the new card.
func TestFileHumanCardLeavesTheIssueOfACardItCouldNotStoreOpen(t *testing.T) {
	r := newRig(t, "filing")
	lift := filingRefuse(t, r.pg, "INSERT", "events", "NEW.kind = 'question_asked'")
	if _, _, err := filingChatCard(r, r.pg, "t-1", "config"); err == nil || !strings.Contains(err.Error(), "the store is down") {
		t.Fatalf("FileHumanCard = %v, want the store's error", err)
	}
	if is, tasks := filingIssue(r.fj, 1), filingCount(t, r.pg, `SELECT count(*) FROM tasks`); is == nil || is.State != "open" || filingIssues(r.fj) != 1 || tasks != 0 {
		t.Fatalf("issue %+v, %d issues, %d tasks; want issue #1 filed and left open, no card", is, filingIssues(r.fj), tasks)
	}
	lift()
	card, ref, err := filingChatCard(r, r.pg, "t-2", "config")
	if err != nil || card.ID != "t-2" || card.Status != "waiting-human" || card.IssueNumber != 1 || ref.Number != 1 ||
		filingEvents(t, r.pg, "t-2", factoryd.EventQuestionAsked) != 1 || filingCount(t, r.pg, `SELECT count(*) FROM tasks`) != 1 {
		t.Fatalf("the retry: card %+v on #%d (%v), want t-2 on the one open issue #1 with its ask", card, ref.Number, err)
	}
	if is := filingIssue(r.fj, 1); is.State != "open" || filingIssues(r.fj) != 1 {
		t.Fatalf("issue %+v, %d issues; want the one issue open", is, filingIssues(r.fj))
	}
}

// Two overlapping attempts of one card id: the second takes on the issue
// the first is filing, the first stores its card on it, and the second's
// refusal leaves that issue, which the live card holds, open.
func TestFileHumanCardLeavesTheIssueOfTheLiveCardOpen(t *testing.T) {
	r := newRig(t, "filing")
	r.fj.AddIssue(codeRepo, r.fj.BotUser, "config", "body")
	filingStanding(t, r, "t-h", 1)
	_, _, err := filingChatCard(r, filingNotHeld{r.pg}, "t-h", "config")
	const why = "card t-h stands already (#1, waiting-human), so this second filing of it is refused: the card's ask is on #1"
	if err == nil || err.Error() != why {
		t.Fatalf("FileHumanCard = %v, want %q", err, why)
	}
	if is := filingIssue(r.fj, 1); filingIssues(r.fj) != 1 || is.State != "open" || len(is.Comments) != 0 {
		t.Fatalf("%d issues, #1 %s with comments %+v; want the live card's #1 untouched", filingIssues(r.fj), is.State, is.Comments)
	}
}

// The reuse finds the bot's open issue by a search on its title, and a
// failed search ends the filing with an error that names the search and
// the action, before any issue or card.
func TestFileHumanCardNamesAFailedSearchForTheStrandedIssue(t *testing.T) {
	r := newRig(t, "filing")
	r.fj.Fail("GET /api/v1/repos/"+codeRepo+"/issues", 500, "down")
	_, _, err := filingChatCard(r, r.pg, "t-h", "config")
	var query string
	for _, q := range r.fj.Requests() {
		if q.Method == "GET" && q.Path == "/api/v1/repos/"+codeRepo+"/issues" {
			query = q.Query.Get("state") + " " + q.Query.Get("created_by") + " " + q.Query.Get("q")
		}
	}
	if query != "open factory-agent config" {
		t.Errorf("the search asked %q, want open issues of factory-agent matching config", query)
	}
	const want = `search sf/ai-software-factory-code's open issues for a stranded one titled "config": `
	if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.HasSuffix(err.Error(), "the card is not filed, so file it again") {
		t.Fatalf("FileHumanCard = %v, want an error naming the search and the action", err)
	}
	if n, tasks := filingIssues(r.fj), filingCount(t, r.pg, `SELECT count(*) FROM tasks`); n != 0 || tasks != 0 {
		t.Fatalf("%d issues, %d tasks; want nothing filed", n, tasks)
	}
}

// Forgejo's search matches words in the title and the body, so only the
// bot's issue of exactly the title is taken on: a longer or a shorter title
// and another poster's issue of the title are not, and a new issue is filed.
func TestTheStrandedIssueIsTheBotsIssueOfTheExactTitleOnly(t *testing.T) {
	r := newRig(t, "filing")
	bot := r.fj.BotUser
	type issue struct{ title, body, poster string }
	for _, tc := range []struct {
		name, title string
		issues      []issue
		take        int // index into issues of the one taken on, -1 for a new issue
	}{
		{"the exact title by the bot among the others", "config",
			[]issue{{"config rejected", "", bot}, {"config", "", "someone"}, {"config", "", bot}, {"con", "config", bot}}, 2},
		{"a longer title", "longer", []issue{{"longer rejected", "", bot}}, -1},
		{"a shorter title", "shorter", []issue{{"short", "shorter", bot}}, -1},
		{"another poster", "poster", []issue{{"poster", "", "someone"}}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var numbers []int64
			for _, is := range tc.issues {
				numbers = append(numbers, r.fj.AddIssue(codeRepo, is.poster, is.title, is.body).Number)
			}
			want := int64(filingIssues(r.fj) + 1)
			if tc.take >= 0 {
				want = numbers[tc.take]
			}
			card, ref, err := filingChatCard(r, r.pg, "t-"+strings.ReplaceAll(tc.name, " ", "-"), tc.title)
			if err != nil || card.IssueNumber != want || ref.Number != want {
				t.Fatalf("card on #%d, ref #%d (%v); want #%d", card.IssueNumber, ref.Number, err, want)
			}
		})
	}
}

// The search reads at most 2 pages of 50; past them with no exact match the
// filing files a new issue, and one line names the title, the bound and
// the count read.
func TestTheStrandedIssueSearchReadsTwoPagesAtMost(t *testing.T) {
	r := newRig(t, "filing")
	for i := range 150 {
		r.fj.AddIssue(codeRepo, r.fj.BotUser, fmt.Sprintf("config %d", i), "")
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	card, _, err := filingChatCard(r, r.pg, "t-h", "config")
	if err != nil || card.IssueNumber != 151 {
		t.Fatalf("card %+v (%v), want it on a new issue #151", card, err)
	}
	var pages []string
	for _, q := range r.fj.Requests() {
		if q.Method == "GET" && q.Path == "/api/v1/repos/"+codeRepo+"/issues" {
			pages = append(pages, q.Query.Get("page"))
		}
	}
	if !slices.Equal(pages, []string{"1", "2"}) {
		t.Fatalf("pages asked %q, want 1 and 2", pages)
	}
	const want = `the search of sf/ai-software-factory-code for "config" read 100 issues in its first 2 pages without the exact title; a new issue is filed`
	if !strings.Contains(logs.String(), want) || strings.Count(logs.String(), "the search of") != 1 {
		t.Fatalf("log %q, want one line %q", logs.String(), want)
	}
}

// FileHumanCard for an id whose card stands already: the filing is refused
// by that card's name, the issue filed for it is closed with a comment
// naming the card, and the card that stands keeps its issue and gets no
// second ask.
func TestFileHumanCardRefusesTheIdOfACardThatStands(t *testing.T) {
	r := newRig(t, "filing")
	r.fj.AddIssue(codeRepo, writer, "standing", "")
	filingStanding(t, r, "t-h", 1)
	_, _, err := filingChatCard(r, r.pg, "t-h", "config")
	const why = "card t-h stands already (#1, waiting-human), so this second filing of it is refused and its issue #2 closed: the card's ask is on #1"
	if err == nil || err.Error() != why {
		t.Fatalf("FileHumanCard = %v, want %q", err, why)
	}
	const said = "This card stands already as #1, so this second filing of it is refused and this issue is closed. The card's ask is on #1."
	if is := filingIssue(r.fj, 2); filingIssues(r.fj) != 2 || is.State != "closed" || len(is.Comments) != 1 || is.Comments[0].Body != said {
		t.Fatalf("%d issues, #2 %+v; want #2 closed with the comment naming #1", filingIssues(r.fj), is)
	}
	if got, _, err := r.pg.Task(context.Background(), "t-h"); err != nil || got.IssueNumber != 1 || filingEvents(t, r.pg, "t-h", factoryd.EventQuestionAsked) != 1 {
		t.Fatalf("the card that stands %+v (%v), want it on #1 with its one ask", got, err)
	}
}

// The retry of an id whose card stands on another issue takes on the issue
// a failed attempt left open, and is refused by that card's name: the
// issue it took on is closed with a comment naming the card, which keeps
// its issue and its one ask.
func TestFileHumanCardRefusesTheIdOfACardThatStandsOnTheIssueItTakesOn(t *testing.T) {
	r := newRig(t, "filing")
	lift := filingRefuse(t, r.pg, "INSERT", "events", "NEW.kind = 'question_asked'")
	if _, _, err := filingChatCard(r, r.pg, "t-1", "config"); err == nil {
		t.Fatal("the failed transaction filed a card")
	}
	lift()
	r.fj.AddIssue(codeRepo, writer, "other", "")
	filingStanding(t, r, "t-1", 2)
	_, _, err := filingChatCard(r, r.pg, "t-1", "config")
	const why = "card t-1 stands already (#2, waiting-human), so this second filing of it is refused and its issue #1 closed: the card's ask is on #2"
	if err == nil || err.Error() != why {
		t.Fatalf("FileHumanCard = %v, want %q", err, why)
	}
	const said = "This card stands already as #2, so this second filing of it is refused and this issue is closed. The card's ask is on #2."
	if is := filingIssue(r.fj, 1); filingIssues(r.fj) != 2 || is.State != "closed" || len(is.Comments) != 1 || is.Comments[0].Body != said {
		t.Fatalf("%d issues, #1 %+v; want #1 taken on, then closed with the comment naming #2", filingIssues(r.fj), is)
	}
	if got, _, err := r.pg.Task(context.Background(), "t-1"); err != nil || got.IssueNumber != 2 || filingEvents(t, r.pg, "t-1", factoryd.EventQuestionAsked) != 1 {
		t.Fatalf("the card that stands %+v (%v), want it on #2 with its one ask", got, err)
	}
}

// On a project agents do not work on, a factory pull request's card is a
// human card linked to the pull request that waits for its face: no issue,
// no workflow, its card_created and its ask recorded once. A second filing
// of its id is refused by the card's name and records neither again.
func TestAFactoryPRCardOfAProjectWithoutAgentsIsAHumanCardFiledOnce(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	filingNoAgents(r)
	p, tl := filingProject(t, r), newTimeline(t, r.pg)
	file := func() (kernel.Task, forge.IssueRef, error) {
		return factoryd.FileFactoryPRTask(ctx, r.pg, r.f, r.wf, tl, budget, p, factoryd.BriefText{Title: "Schema copies for abc123", Body: "body"}, nil,
			kernel.Task{ID: "t-1", Source: factoryd.SourceSchemaCopy}, 9, "")
	}
	card, ref, err := file()
	if err != nil || card.Kind != "human" || card.Status != "waiting-agent" || card.PRNumber != 9 || ref.Number != 0 {
		t.Fatalf("card %+v on #%d (%v), want a waiting-agent human card of pull request 9 with no issue", card, ref.Number, err)
	}
	if row, _, err := r.pg.Task(ctx, "t-1"); err != nil || row.PRNumber != 9 || row.Kind != "human" || filingIssues(r.fj) != 0 || len(r.wf.Started()) != 0 {
		t.Fatalf("row %+v (%v), %d issues, started %v", row, err, filingIssues(r.fj), r.wf.Started())
	}
	_, _, err = file()
	const why = "card t-1 stands already (waiting-agent), so this second filing of it is refused: its case asks"
	if err == nil || err.Error() != why {
		t.Fatalf("the second filing = %v, want %q", err, why)
	}
	if created, asks := filingEvents(t, r.pg, "t-1", factoryd.EventCardCreated), filingEvents(t, r.pg, "t-1", factoryd.EventQuestionAsked); created != 1 || asks != 1 {
		t.Fatalf("%d card_created and %d ask rows, want one of each", created, asks)
	}
}
