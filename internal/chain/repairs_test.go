package chain_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

func (r *verdictRig) repairCards(repository string) []kernel.Task {
	return r.cards(repository, kernel.SourceChainRepair)
}

// merged stores a merged card t-merged of demo whose pull request number
// and issue are n, merged as commit sha, as the merge records them.
func (r *verdictRig) merged(n int64, sha string) { r.mergedAs("t-merged", n, sha) }

// mergedAs is merged with the card's id id.
func (r *verdictRig) mergedAs(id string, n int64, sha string) {
	r.t.Helper()
	ctx := r.t.Context()
	if err := r.store.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "merged", Repository: verdictDemo,
		IssueNumber: n, BudgetEUR: 1}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.store.SetTaskPR(ctx, id, n); err != nil {
		r.t.Fatal(err)
	}
	if err := r.store.SetTaskMergeCommit(ctx, id, sha); err != nil {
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
		if open, _ := r.alerts(alerts.AlertChainRed, repository); len(open) != 1 || open[0].Source != repository {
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
	if open, resolved := r.alerts(alerts.AlertChainRed, verdictDemo); len(open) != 0 || len(resolved) != 1 {
		t.Fatalf("red alerts open %+v resolved %+v, want the one resolved", open, resolved)
	}
}

// measuredJobs are the jobs of whiteboard3's red run on main of
// 2026-12-23: staging failed on a lookup of the factory's name, smoke was
// skipped, and revert ran and failed to keep the run red.
func measuredJobs() []forgetest.Job {
	return []forgetest.Job{
		{Name: "checks", Status: "success", Attempt: 1},
		{Name: "image", Status: "success", Attempt: 1, Needs: []string{"checks"}},
		{Name: "staging", Status: "failure", Attempt: 1, Needs: []string{"image"}},
		{Name: "smoke", Status: "skipped", Attempt: 1, Needs: []string{"staging"}},
		{Name: "revert", Status: "failure", Attempt: 1, Needs: []string{"image", "staging", "smoke"}},
	}
}

// setJobs gives run's jobs by name the statuses status, and the run
// runStatus.
func (r *verdictRig) setJobs(run *forgetest.Run, runStatus string, status map[string]string) {
	r.forge.Edit(func() {
		run.Status = runStatus
		for _, j := range run.Jobs {
			if s, ok := status[j.Name]; ok {
				j.Status = s
			}
		}
	})
}

// closeUnchanged ends card id as the check-in does when it finds nothing
// to change.
func (r *verdictRig) closeUnchanged(id, reason string) {
	r.t.Helper()
	if _, err := r.store.DB().ExecContext(r.t.Context(), `UPDATE tasks SET status = 'closed', closing_final = 'closed', closing_reason = $2, finished_at = now() WHERE id = $1`,
		id, kernel.ClosedNoChange+reason); err != nil {
		r.t.Fatal(err)
	}
}

func jobRerunPath(j *forgetest.Job) string {
	return fmt.Sprintf("/api/v1/repos/%s/actions/jobs/%d/rerun", verdictDemo, j.ID)
}

const dnsReason = "run 1's only red is a transient runner-side DNS failure of factoryd.factory.svc.cluster.local, which no repository change can cause or fix."

// redUnchanged is the measured case up to the close: a merged card #2
// carried by a head red in staging, its repair card filed and closed with
// nothing to change. It answers the head, the red run and the card.
func redUnchanged(t *testing.T, ended *[]string) (*verdictRig, string, *forgetest.Run, kernel.Task) {
	r := newVerdictRig(t, demoProject())
	r.poller.End = func(_ context.Context, id string, _ int64) error { *ended = append(*ended, id); return nil }
	sha := r.push(verdictDemo)
	r.merged(2, sha)
	run := r.run(verdictDemo, sha, "failure", measuredJobs()...)
	r.tick()
	cards := r.repairCards(verdictDemo)
	if len(cards) != 1 || cards[0].Kind != "agent" {
		t.Fatalf("repair cards %+v, want the agent's one", cards)
	}
	r.closeUnchanged(cards[0].ID, dnsReason)
	return r, sha, run, cards[0]
}

// A repair card that closes with nothing to change is followed by one
// re-run of the red job, not by a second repair card: staging's re-run
// queues smoke and revert with it, so only staging is asked. Green ends
// the wait of the merged card, and nothing more is filed.
func TestARepairCardWithNothingToChangeReRunsTheRedJobOnce(t *testing.T) {
	var ended []string
	r, _, run, card := redUnchanged(t, &ended)
	r.tick()
	staging := run.Jobs[2]
	if got := r.reruns(); !slices.Equal(got, []string{jobRerunPath(staging)}) {
		t.Fatalf("reruns %q, want staging's alone", got)
	}
	if cards := r.repairCards(verdictDemo); len(cards) != 1 {
		t.Fatalf("repair cards %+v, want only the closed one", cards)
	}
	r.tick()
	r.setJobs(run, "success", map[string]string{"staging": "success", "smoke": "success", "revert": "skipped"})
	r.tick()
	if !slices.Equal(ended, []string{"t-merged"}) {
		t.Fatalf("ended %q, want the merged card covered", ended)
	}
	if got, cards := r.reruns(), r.repairCards(verdictDemo); len(got) != 1 || len(cards) != 1 {
		t.Fatalf("after green: reruns %q, repair cards %d; want nothing new", got, len(cards))
	}
	if started := r.flows.starts(); !slices.Equal(started, []string{card.ID}) {
		t.Fatalf("started %q, want the first repair card alone", started)
	}
	if open, resolved := r.alerts(alerts.AlertChainRed, verdictDemo); len(open) != 0 || len(resolved) != 1 {
		t.Fatalf("red alerts open %+v resolved %+v, want the one resolved", open, resolved)
	}
}

// Red again after its one re-run, the head asks a human once, on the
// human repair card that names the run, the failed jobs at their second
// attempt and the repair card's reason; no third run and no agent card
// follow.
func TestARedHeadRedAgainAfterItsReRunAsksOnce(t *testing.T) {
	var ended []string
	r, sha, run, card := redUnchanged(t, &ended)
	r.tick()
	r.setJobs(run, "failure", map[string]string{"staging": "failure", "smoke": "skipped", "revert": "failure"})
	r.tick()
	r.tick()
	cards := r.repairCards(verdictDemo)
	if len(cards) != 2 || cards[1].Kind != "human" || cards[1].SHA != sha {
		t.Fatalf("repair cards %+v, want the closed one and one human card on %s", cards, sha)
	}
	link := public + "/sf/demo/actions/runs/1"
	for _, want := range []string{
		"Its repair card #" + strconv.FormatInt(card.IssueNumber, 10) + " closed with nothing to change: " + dnsReason,
		"The factory re-ran the failed jobs once, and the chain is red again:",
		"job “staging” of CI run 1 ended failure at attempt 2 (" + link + ")",
		"job “revert” of CI run 1 ended failure at attempt 2 (" + link + ")",
		"So the cause lies outside the repository",
	} {
		if !strings.Contains(cards[1].Objective, want) {
			t.Fatalf("the human card misses %q:\n%s", want, cards[1].Objective)
		}
	}
	if got := r.reruns(); len(got) != 1 {
		t.Fatalf("reruns %q, want the one re-run alone", got)
	}
	if started := r.flows.starts(); !slices.Equal(started, []string{card.ID}) {
		t.Fatalf("started %q, want the first repair card alone", started)
	}
	if len(ended) != 0 {
		t.Fatalf("ended %q, want the merged card waiting", ended)
	}
}

// A repair card that merged its fix holds the red head it was filed for:
// the old run is not re-run, and the fix's own red head files a new
// repair card, again with no re-run.
func TestAMergedRepairCardIsNotFollowedByAReRun(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "failure", measuredJobs()...)
	r.tick()
	card := r.repairCards(verdictDemo)[0]
	if err := r.store.TransitionTask(t.Context(), card.ID, []string{card.Status}, "merged"); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if got, cards := r.reruns(), r.repairCards(verdictDemo); len(got) != 0 || len(cards) != 1 {
		t.Fatalf("on the old head: reruns %q, repair cards %d; want none and the merged card", got, len(cards))
	}
	next := r.push(verdictDemo)
	r.run(verdictDemo, next, "failure", measuredJobs()...)
	r.tick()
	cards := r.repairCards(verdictDemo)
	if got := r.reruns(); len(got) != 0 || len(cards) != 2 || cards[1].Kind != "agent" || cards[1].SHA != next {
		t.Fatalf("on the fix's head: reruns %q, repair cards %+v; want none and a new agent card on %s", got, cards, next)
	}
}

// An open repair card whose head turns green under it, by a human's
// re-run of the red job, closes as factoryd's with no push, and the
// merged card the head carries ends covered.
func TestAnOpenRepairCardClosesWhenItsHeadTurnsGreenUnderIt(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	var ended []string
	r.poller.End = func(_ context.Context, id string, _ int64) error { ended = append(ended, id); return nil }
	sha := r.push(verdictDemo)
	r.merged(2, sha)
	run := r.run(verdictDemo, sha, "failure", measuredJobs()...)
	r.tick()
	card := r.repairCards(verdictDemo)[0]
	r.setJobs(run, "success", map[string]string{"staging": "success", "smoke": "success", "revert": "skipped"})
	r.tick()
	want := "The chain of sf/demo concluded green at " + sha + ", so the red this card was filed for no longer stands. Closing this issue."
	if closes := r.factoryCloses(card.ID); len(closes) != 1 || !strings.Contains(closes[0], want) {
		t.Fatalf("close records %q, want %q", closes, want)
	}
	if !slices.Equal(ended, []string{"t-merged"}) {
		t.Fatalf("ended %q, want the merged card covered", ended)
	}
	if got, cards := r.reruns(), r.repairCards(verdictDemo); len(got) != 0 || len(cards) != 1 {
		t.Fatalf("reruns %q, repair cards %d; want none and the one card", got, len(cards))
	}
}
