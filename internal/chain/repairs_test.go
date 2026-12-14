package chain_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func (r *verdictRig) repairCards(repository string) []kernel.Task {
	return r.cards(repository, factoryd.SourceChainRepair)
}

// merged stores a merged card of demo whose pull request number and issue
// are n, merged as commit sha, as the merge records them.
func (r *verdictRig) merged(n int64, sha string) {
	r.t.Helper()
	ctx := r.t.Context()
	if err := r.store.CreateTask(ctx, kernel.Task{ID: "t-merged", Kind: "agent", Track: "direct", Status: "merged", Repository: verdictDemo,
		IssueNumber: n, BudgetEUR: 1}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.store.SetTaskPR(ctx, "t-merged", n); err != nil {
		r.t.Fatal(err)
	}
	if err := r.store.SetTaskMergeCommit(ctx, "t-merged", sha); err != nil {
		r.t.Fatal(err)
	}
}

// A red head files one repair card per repository, an agent card whose
// work starts, and the open card holds the next red tick back. The
// factory's own repository files none, and every red head alerts, the own
// one's too, once.
func TestARedHeadFilesOneRepairCardPerRepository(t *testing.T) {
	const web, code = "sf/web", "sf/code"
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo), "web": project(web), "code": project(code)})
	r.poller.Own = kernel.Repo{Owner: "sf", Name: "code"}
	for _, repository := range []string{verdictDemo, web, code} {
		r.run(repository, r.push(repository), "failure")
	}
	r.tick()
	r.tick()
	if len(r.repairCards(verdictDemo)) != 1 || len(r.repairCards(web)) != 1 || len(r.repairCards(code)) != 0 {
		t.Fatalf("repair cards: demo %d, web %d, code %d; want 1, 1, 0", len(r.repairCards(verdictDemo)), len(r.repairCards(web)), len(r.repairCards(code)))
	}
	if started := r.flows.starts(); !slices.Contains(started, r.repairCards(verdictDemo)[0].ID) || !slices.Contains(started, r.repairCards(web)[0].ID) || len(started) != 2 {
		t.Fatalf("started %q, want the two repair cards", started)
	}
	for _, repository := range []string{verdictDemo, web, code} {
		if open, _ := r.alerts(factoryd.AlertChainRed, repository); len(open) != 1 || open[0].Source != repository {
			t.Fatalf("red alerts of %s %+v, want one", repository, open)
		}
	}
}

// The repair card carries the findings: the failing run with its link and
// the issue numbers of the cards whose change the head carried. It is an
// agent card of the project's direct track on the head, at the track's
// budget, with its issue.
func TestTheRepairCardCarriesTheFindings(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.merged(12, sha)
	r.run(verdictDemo, sha, "failure")
	r.tick()
	cards := r.repairCards(verdictDemo)
	if len(cards) != 1 {
		t.Fatalf("repair cards %+v, want one", cards)
	}
	card := cards[0]
	for _, want := range []string{"The chain of sf/demo is red at commit " + sha + ":\n- CI run 1 failure\n",
		"The run: " + public + "/sf/demo/actions/runs/1.", "The cards whose change this head carried: #12."} {
		if !strings.Contains(card.Objective, want) {
			t.Fatalf("the card misses %q:\n%s", want, card.Objective)
		}
	}
	if card.Kind != "agent" || card.Track != "direct" || card.SHA != sha || card.BudgetEUR != 3 || card.IssueNumber == 0 {
		t.Fatalf("card %+v, want an agent card of the direct track on %s at 3 EUR with an issue", card, sha)
	}
	if issue := r.forge.Issue(verdictDemo, card.IssueNumber); issue == nil || issue.State != "open" {
		t.Fatalf("issue #%d %+v, want it open", card.IssueNumber, issue)
	}
	open, _ := r.alerts(factoryd.AlertChainRed, verdictDemo)
	if len(open) != 1 || open[0].Detail["sha"] != sha {
		t.Fatalf("red alerts %+v, want one on %s", open, sha)
	}
}

// The repair brief names the findings, the run and the carried cards; with
// neither run nor carried cards it says the chain alone is the work.
func TestTheRepairBriefNamesWhatItRepairs(t *testing.T) {
	b := factoryd.RepairCard(verdictDemo, "abc1234", []string{"CI run 3 failure", "required context flux/platform: error"}, public+"/sf/demo/actions/runs/3", []int64{3, 5})
	for _, want := range []string{"- CI run 3 failure\n- required context flux/platform: error\n", "The run: " + public + "/sf/demo/actions/runs/3.",
		"The cards whose change this head carried: #3, #5. They stay merged"} {
		if !strings.Contains(b.Body, want) {
			t.Fatalf("brief misses %q:\n%s", want, b.Body)
		}
	}
	b = factoryd.RepairCard(verdictDemo, "abc1234", []string{"CI run 3 failure"}, "", nil)
	if strings.Contains(b.Body, "The run:") || !strings.Contains(b.Body, "No card's change rides this head; the chain alone is the work.") || b.Title == "" {
		t.Fatalf("brief %+v, want no run line and the chain alone", b)
	}
}

// redHuman is demo on agents none requiring flux/platform, its head red on
// the status, and its human repair card.
func redHuman(t *testing.T) (*verdictRig, string, kernel.Task) {
	t.Helper()
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": noAgents(project(verdictDemo, "flux/platform"))})
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.status(verdictDemo, sha, "flux/platform", "failure", "")
	r.tick()
	cards := r.repairCards(verdictDemo)
	if len(cards) != 1 {
		t.Fatalf("repair cards %+v, want one", cards)
	}
	return r, sha, cards[0]
}

// A red head of a project without agents files its repair card in the
// human lane: no workflow starts, no issue is filed or taken over, and a
// second red tick files none. The card names the red and the cards the
// head carries.
func TestARedHeadWithoutAgentsFilesAHumanRepairCard(t *testing.T) {
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": noAgents(project(verdictDemo, "flux/platform"))})
	sha := r.push(verdictDemo)
	r.merged(12, sha)
	r.run(verdictDemo, sha, "success")
	r.status(verdictDemo, sha, "flux/platform", "failure", "")
	title := "Repair the deploy chain of " + verdictDemo
	theirs := r.forge.AddIssue(verdictDemo, "someone", title, "")
	ours := r.forge.AddIssue(verdictDemo, r.forge.BotUser, title, "")
	r.tick()
	r.tick()
	cards := r.repairCards(verdictDemo)
	if len(cards) != 1 || cards[0].Kind != "human" || cards[0].IssueNumber != 0 || cards[0].SHA != sha {
		t.Fatalf("repair cards %+v, want one human card on %s with no issue", cards, sha)
	}
	for _, is := range []*forgetest.Issue{theirs, ours} {
		if got := r.forge.Issue(verdictDemo, is.Number).Labels; len(got) != 0 {
			t.Fatalf("issue #%d of the card's title carries %q, want no label", is.Number, got)
		}
	}
	for _, path := range r.requests("POST") {
		if strings.HasSuffix(path, "/issues") || strings.Contains(path, "/labels") {
			t.Fatalf("POST %s, want no issue filed and none labelled", path)
		}
	}
	for _, want := range []string{"The chain of sf/demo is red at commit " + textutil.ShortSHA(sha) + ": required context flux/platform: failure. The project runs no agents, so a human repairs it.",
		"The run: " + public + "/sf/demo/actions/runs/1", "The head carries #12: merged"} {
		if !strings.Contains(cards[0].Objective, want) {
			t.Fatalf("the card misses %q:\n%s", want, cards[0].Objective)
		}
	}
	if started := r.flows.starts(); len(started) != 0 {
		t.Fatalf("started %q, want no workflow", started)
	}
	if !strings.Contains(r.logs.String(), "human repair card") {
		t.Fatalf("logs %q, want the human card named", r.logs.String())
	}
}

// A human repair card closes once its commit turned green. The close is
// factoryd's one record, naming the green, with no forge call, and a
// second green tick records none.
func TestAHealedHeadClosesTheRepairCard(t *testing.T) {
	r, sha, card := redHuman(t)
	r.status(verdictDemo, sha, "flux/platform", "success", "")
	writes := len(r.requests("POST")) + len(r.requests("PATCH"))
	r.tick()
	r.tick()
	closes := r.factoryCloses(card.ID)
	if len(closes) != 1 || !strings.Contains(closes[0], "The chain of sf/demo concluded green at "+sha+", so the red this card was filed for no longer stands.") {
		t.Fatalf("close records %q, want one naming the green", closes)
	}
	if len(r.requests("POST"))+len(r.requests("PATCH")) != writes {
		t.Fatalf("forge writes %q %q, want none by the close", r.requests("POST"), r.requests("PATCH"))
	}
}

// When the head moves on, a human repair card closes.
func TestAHumanRepairCardClosesWhenTheHeadMovesOn(t *testing.T) {
	r, _, card := redHuman(t)
	next := r.push(verdictDemo)
	r.run(verdictDemo, next, "success")
	r.tick()
	if closes := r.factoryCloses(card.ID); len(closes) != 1 || !strings.Contains(closes[0], "The head of sf/demo moved on to "+textutil.ShortSHA(next)) {
		t.Fatalf("close records %q, want the head moved on", closes)
	}
}

// An agent's repair card keeps its work while a new head is pending, and
// closes once a head is green: its issue closed with the reason, and the
// red alert resolved.
func TestAnAgentsRepairCardClosesOnAGreenHead(t *testing.T) {
	r := newVerdictRig(t, demoProject("flux/platform"))
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "failure")
	r.tick()
	card := r.repairCards(verdictDemo)[0]
	next := r.push(verdictDemo)
	r.run(verdictDemo, next, "success")
	r.tick()
	if closes := r.factoryCloses(card.ID); len(closes) != 0 || r.forge.Issue(verdictDemo, card.IssueNumber).State != "open" {
		t.Fatalf("close records %q, want the card kept while the head is pending", closes)
	}
	r.status(verdictDemo, next, "flux/platform", "success", "")
	r.tick()
	issue := r.forge.Issue(verdictDemo, card.IssueNumber)
	want := "The chain of sf/demo concluded green at " + next + ", so the red this card was filed for no longer stands. Closing this issue."
	if issue.State != "closed" || len(issue.Comments) == 0 || !strings.Contains(issue.Comments[len(issue.Comments)-1].Body, want) {
		t.Fatalf("issue %+v, want it closed with %q", issue, want)
	}
	if open, resolved := r.alerts(factoryd.AlertChainRed, verdictDemo); len(open) != 0 || len(resolved) != 1 {
		t.Fatalf("red alerts open %+v resolved %+v, want the one resolved", open, resolved)
	}
}

// A merged repair card is the reconciler's to end: a green head leaves it,
// and it holds the one slot while the red head is the commit it was filed
// for. The head red on its merge commit files a new card.
func TestAMergedRepairCardIsLeftToTheReconciler(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "failure")
	r.tick()
	card := r.repairCards(verdictDemo)[0]
	if err := r.store.TransitionTask(t.Context(), card.ID, []string{card.Status}, "merged"); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if n := len(r.repairCards(verdictDemo)); n != 1 {
		t.Fatalf("%d repair cards on the commit the merged card was filed for, want the one", n)
	}
	r.setRun(run, "success")
	r.tick()
	if closes := r.factoryCloses(card.ID); len(closes) != 0 {
		t.Fatalf("close records %q, want the merged card left", closes)
	}
	fix := r.push(verdictDemo)
	r.run(verdictDemo, fix, "failure")
	r.tick()
	if cards := r.repairCards(verdictDemo); len(cards) != 2 || cards[1].SHA != fix {
		t.Fatalf("repair cards %+v, want a new one on %s", cards, fix)
	}
}

// A human repair card that a person closes while its head stays red
// dismisses that head: the next red ticks file no card and the red alert
// stays open. A new red head files a new card. factoryd's own close on a
// green head dismisses nothing: the same commit red again files anew.
func TestAPersonsCloseDismissesTheRedHead(t *testing.T) {
	r, _, card := redHuman(t)
	if err := r.store.EndClosed(t.Context(), card.ID, []string{card.Status}, "closed by a person"); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.tick()
	if open, _ := r.alerts(factoryd.AlertChainRed, verdictDemo); len(r.repairCards(verdictDemo)) != 1 || len(open) != 1 {
		t.Fatalf("repair cards %d, red alerts %+v; want the one card and the alert open", len(r.repairCards(verdictDemo)), open)
	}
	next := r.push(verdictDemo)
	r.run(verdictDemo, next, "success")
	r.status(verdictDemo, next, "flux/platform", "failure", "")
	r.tick()
	cards := r.repairCards(verdictDemo)
	if len(cards) != 2 || cards[1].SHA != next {
		t.Fatalf("repair cards %+v, want a new card on the new red head", cards)
	}
	r.status(verdictDemo, next, "flux/platform", "success", "")
	r.tick()
	r.finish(cards[1].ID)
	r.status(verdictDemo, next, "flux/platform", "failure", "")
	r.tick()
	if cards := r.repairCards(verdictDemo); len(cards) != 3 || cards[2].SHA != next {
		t.Fatalf("repair cards %+v, want a third after factoryd's own close", cards)
	}
}
