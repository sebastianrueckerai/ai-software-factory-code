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
	return r.cards(repository, kernel.SourceChainRepair)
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
