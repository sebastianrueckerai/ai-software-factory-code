package chain_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// repairCards are the repair cards of repository's deploy, red in a required
// context, and mainFixes those of its red main.
func (r *verdictRig) repairCards(repository string) []kernel.Task {
	return r.cards(repository, kernel.SourceChainRepair)
}

func (r *verdictRig) mainFixes(repository string) []kernel.Task {
	return r.cards(repository, kernel.SourceMainFix)
}

func (r *verdictRig) pause(repository string) (cases.QueuePause, bool) {
	r.t.Helper()
	p, ok, err := r.store.QueuePause(r.t.Context(), repository)
	if err != nil {
		r.t.Fatal(err)
	}
	return p, ok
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

// A red main takes one path in every repository, the factory's own too: its
// merge queue pauses, its red job runs again once, and red again it files one
// repair card, which starts though the project's work limit is full. The next
// tick files nothing more, and each red head alerts once.
func TestARedMainPausesItsQueueAndStartsItsRepairPastAFullLimit(t *testing.T) {
	const web, code = "sf/web", "sf/code"
	projects := map[string]policy.ProjectConfig{"demo": project(verdictDemo), "web": project(web), "code": project(code)}
	for name, c := range projects {
		c.WorkInProgress = 1
		projects[name] = c
	}
	r := newVerdictRig(t, projects)
	r.poller.Own = kernel.Repo{Owner: "sf", Name: "code"}
	r.main.Workflows = factoryd.BoundedWorkflows{Workflows: r.flows, Store: r.store, Policy: func() policy.Tree { return r.version.Tree }}
	red := map[string]*forgetest.Run{}
	for i, repository := range []string{verdictDemo, web, code} {
		if err := r.store.CreateTask(t.Context(), kernel.Task{ID: fmt.Sprintf("t-busy-%d", i), Kind: "agent", Track: "direct", Status: "running", Repository: repository, IssueNumber: 90, BudgetEUR: 1}); err != nil {
			t.Fatal(err)
		}
		red[repository] = r.run(repository, r.push(repository), "failure", forgetest.Job{Name: "check", Status: "failure", Attempt: 1})
	}
	r.tick()
	for repository, run := range red {
		if p, ok := r.pause(repository); !ok || p.RunID != run.ID || p.FixTask != "" || run.Jobs[0].Attempt != 2 || len(r.mainFixes(repository)) != 0 {
			t.Fatalf("%s: pause %+v (%v), attempt %d, %d cards; want its queue paused on one re-run", repository, p, ok, run.Jobs[0].Attempt, len(r.mainFixes(repository)))
		}
		r.setJobs(run, "failure", map[string]string{"check": "failure"})
	}
	r.tick()
	r.tick()
	for repository := range red {
		cards := r.mainFixes(repository)
		if len(cards) != 1 || cards[0].Kind != "agent" || !slices.Contains(r.flows.starts(), cards[0].ID) {
			t.Fatalf("%s: repair cards %+v, started %q; want one, started past the full limit", repository, cards, r.flows.starts())
		}
		if p, _ := r.pause(repository); p.FixTask != cards[0].ID || len(r.repairCards(repository)) != 0 {
			t.Fatalf("%s: pause %+v, %d deploy cards; want the pause to name the repair card alone", repository, p, len(r.repairCards(repository)))
		}
		if open, _ := r.alerts(alerts.AlertChainRed, repository); len(open) != 1 || open[0].Source != repository {
			t.Fatalf("red alerts of %s %+v, want one", repository, open)
		}
	}
}

// A required context red on a head whose runs are green is the deploy's: it
// files one repair card per repository and pauses no queue. The factory's own
// repository files none, since the roll's own cards ask. While the head's run
// still runs nothing is filed: ended red, the red is main's, and its one card
// is the pause's.
func TestARedDeployFilesOneRepairCardAndPausesNoQueue(t *testing.T) {
	const code = "sf/code"
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo, "flux/platform"), "code": project(code, "flux/platform")})
	r.poller.Own = kernel.Repo{Owner: "sf", Name: "code"}
	for _, repository := range []string{verdictDemo, code} {
		sha := r.push(repository)
		r.run(repository, sha, "success")
		r.status(repository, sha, "flux/platform", "failure", "")
	}
	r.tick()
	r.tick()
	cards := r.repairCards(verdictDemo)
	if len(cards) != 1 || len(r.repairCards(code)) != 0 || !slices.Equal(r.flows.starts(), []string{cards[0].ID}) {
		t.Fatalf("repair cards: demo %d, code %d, started %q; want demo's alone, started", len(cards), len(r.repairCards(code)), r.flows.starts())
	}
	if p, ok := r.pause(verdictDemo); ok || len(r.mainFixes(verdictDemo)) != 0 {
		t.Fatalf("pause %+v, %d red-main cards; want neither: main's checks are green", p, len(r.mainFixes(verdictDemo)))
	}
}

// A required context red beside a run that still runs files nothing yet. The
// run's end decides: red, main's one repair card alone is filed, green, the
// deploy's.
func TestARedDeployBesideARunningRunWaitsForTheRunsEnd(t *testing.T) {
	for end, want := range map[string]struct{ deploy, main int }{"failure": {0, 1}, "success": {1, 0}} {
		t.Run(end, func(t *testing.T) {
			r := newVerdictRig(t, demoProject("flux/platform"))
			sha := r.push(verdictDemo)
			run := r.run(verdictDemo, sha, "running", forgetest.Job{Name: "check", Status: "running", Attempt: 2})
			r.status(verdictDemo, sha, "flux/platform", "failure", "")
			r.tick()
			r.tick()
			if n, m := len(r.repairCards(verdictDemo)), len(r.mainFixes(verdictDemo)); n+m != 0 {
				t.Fatalf("while the run runs: %d deploy cards, %d red-main cards; want none", n, m)
			}
			r.setJobs(run, end, map[string]string{"check": end})
			r.tick()
			r.tick()
			if n, m := len(r.repairCards(verdictDemo)), len(r.mainFixes(verdictDemo)); n != want.deploy || m != want.main {
				t.Fatalf("after the run's end: %d deploy cards, %d red-main cards; want %d and %d", n, m, want.deploy, want.main)
			}
		})
	}
}

// A red main of a project without agents asks a human to repair it: the pause
// names the card, no workflow starts, and main's green closes the card.
func TestARedMainWithoutAgentsAsksAHuman(t *testing.T) {
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": noAgents(project(verdictDemo))})
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "failure", forgetest.Job{Name: "check", Status: "failure", Attempt: 2})
	r.tick()
	r.tick()
	cards := r.mainFixes(verdictDemo)
	if len(cards) != 1 || cards[0].Kind != "human" || cards[0].SHA != sha || len(r.flows.starts()) != 0 {
		t.Fatalf("cards %+v, started %q; want one human card on %s", cards, r.flows.starts(), sha)
	}
	if p, _ := r.pause(verdictDemo); p.FixTask != cards[0].ID {
		t.Fatalf("pause %+v, want it to name card %s", p, cards[0].ID)
	}
	if want := "The project runs no agents, so a human repairs main. The run: " + public + "/sf/demo/actions/runs/1"; !strings.Contains(cards[0].Objective, want) {
		t.Fatalf("the card misses %q:\n%s", want, cards[0].Objective)
	}
	r.run(verdictDemo, r.push(verdictDemo), "success")
	r.tick()
	if _, ok := r.pause(verdictDemo); ok || len(r.factoryCloses(cards[0].ID)) != 1 {
		t.Fatalf("paused %v, closes %q; want the pause and its card ended", ok, r.factoryCloses(cards[0].ID))
	}
}

// A project whose runs the poller stops reading keeps no pause of a red main,
// since no later run could end it: the pause ends, and its repair card closes
// with the reason. A plan's pause stays, which its revert ends.
func TestAPauseEndsWhenThePollerStopsServingTheProject(t *testing.T) {
	for name, tc := range map[string]struct {
		chain policy.ChainConfig
		why   string
	}{
		"mode none":    {policy.ChainConfig{Mode: "none"}, "the project file sets the chain mode to none"},
		"unknown mode": {policy.ChainConfig{Mode: "runs"}, `the project file's chain mode "runs" is neither run nor none`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newVerdictRig(t, demoProject())
			r.run(verdictDemo, r.push(verdictDemo), "failure", forgetest.Job{Name: "check", Status: "failure", Attempt: 2})
			r.tick()
			fix := r.mainFixes(verdictDemo)
			if p, ok := r.pause(verdictDemo); !ok || len(fix) != 1 || p.FixTask != fix[0].ID {
				t.Fatalf("pause %+v (%v), %d repair cards; want one the pause names", p, ok, len(fix))
			}
			demo := r.projects["demo"]
			demo.Chain = tc.chain
			r.projects["demo"] = demo
			r.configure()
			r.tick()
			if p, ok := r.pause(verdictDemo); ok {
				t.Fatalf("pause %+v, want it ended", p)
			}
			want := "The factory no longer reads main's CI runs, because " + tc.why + ": the merge queue's pause has ended. Closing this issue."
			if closes := r.factoryCloses(fix[0].ID); len(closes) != 1 || !strings.Contains(closes[0], want) {
				t.Fatalf("close records %q, want %q", closes, want)
			}
			plan := cases.QueuePause{Project: verdictDemo, Since: r.now(), Plan: "t-plan", RevertTask: "t-revert"}
			if ok, err := r.store.PauseQueueForRevert(t.Context(), plan); err != nil || !ok {
				t.Fatalf("the plan's pause = %v, %v", ok, err)
			}
			r.tick()
			if p, ok := r.pause(verdictDemo); !ok || p.Plan != "t-plan" {
				t.Fatalf("pause %+v (%v), want the plan's", p, ok)
			}
		})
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
	r.run(verdictDemo, sha, "success")
	r.status(verdictDemo, sha, "flux/platform", "failure", "")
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

// measuredRed is the measured case: a merged card #2 carried by a head red in
// staging, on the first tick.
func measuredRed(t *testing.T, ended *[]string) (*verdictRig, *forgetest.Run) {
	r := newVerdictRig(t, demoProject())
	r.poller.End = func(_ context.Context, id string, _ int64) error { *ended = append(*ended, id); return nil }
	sha := r.push(verdictDemo)
	r.merged(2, sha)
	run := r.run(verdictDemo, sha, "failure", measuredJobs()...)
	r.tick()
	return r, run
}

// The red job of a red main runs again once before any card: staging's re-run
// queues smoke and revert with it, so only staging is asked. Green ends the
// pause and the wait of the merged card, and nothing is filed.
func TestARedMainThatWasAFlakeFilesNoCard(t *testing.T) {
	var ended []string
	r, run := measuredRed(t, &ended)
	r.tick()
	if got := r.reruns(); !slices.Equal(got, []string{jobRerunPath(run.Jobs[2])}) {
		t.Fatalf("reruns %q, want staging's alone", got)
	}
	if _, ok := r.pause(verdictDemo); !ok || len(r.mainFixes(verdictDemo)) != 0 {
		t.Fatalf("paused %v, %d repair cards; want the pause with no card", ok, len(r.mainFixes(verdictDemo)))
	}
	r.setJobs(run, "success", map[string]string{"staging": "success", "smoke": "success", "revert": "skipped"})
	r.tick()
	if _, ok := r.pause(verdictDemo); ok || !slices.Equal(ended, []string{"t-merged"}) {
		t.Fatalf("paused %v, ended %q; want the pause ended and the merged card covered", ok, ended)
	}
	if len(r.reruns()) != 1 || len(r.mainFixes(verdictDemo)) != 0 || len(r.flows.starts()) != 0 {
		t.Fatalf("after green: reruns %q, %d repair cards; want nothing new", r.reruns(), len(r.mainFixes(verdictDemo)))
	}
	if open, resolved := r.alerts(alerts.AlertChainRed, verdictDemo); len(open)+len(resolved) != 0 {
		t.Fatalf("red alerts open %+v resolved %+v, want none for a flake", open, resolved)
	}
}

// Red again, the repair card finds nothing to change, and the red main card
// asks once: it carries the repair card's reason and offers the re-run of the
// failed jobs. No third run and no second repair card follow by themselves.
func TestARedMainThatNoCodeFixesOffersTheReRun(t *testing.T) {
	var ended []string
	r, run := measuredRed(t, &ended)
	r.setJobs(run, "failure", map[string]string{"staging": "failure", "smoke": "skipped", "revert": "failure"})
	r.tick()
	fixes := r.mainFixes(verdictDemo)
	if len(fixes) != 1 || fixes[0].Kind != "agent" {
		t.Fatalf("repair cards %+v, want the agent's one", fixes)
	}
	r.closeUnchanged(fixes[0].ID, dnsReason)
	r.tick()
	r.tick()
	asks := r.cards(verdictDemo, kernel.SourceStillRed)
	if len(asks) != 1 || asks[0].Kind != "human" {
		t.Fatalf("red main cards %+v, want one", asks)
	}
	for _, want := range []string{
		"is red after the repair card #" + strconv.FormatInt(fixes[0].IssueNumber, 10) + " found nothing to change: " + dnsReason,
		"re-run the failed jobs from the run's page",
		"The run: " + public + "/sf/demo/actions/runs/1",
	} {
		if !strings.Contains(asks[0].Objective, want) {
			t.Fatalf("the red main card misses %q:\n%s", want, asks[0].Objective)
		}
	}
	if len(r.reruns()) != 1 || len(r.mainFixes(verdictDemo)) != 1 || len(ended) != 0 {
		t.Fatalf("reruns %q, %d repair cards, ended %q; want nothing more", r.reruns(), len(r.mainFixes(verdictDemo)), ended)
	}
}

// A repair card of the deploy that finds nothing to change hands the red
// context to a human once, with the card's reason.
func TestARedDeployThatNoCodeFixesAsksOnce(t *testing.T) {
	r := newVerdictRig(t, demoProject("flux/platform"))
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "success")
	r.status(verdictDemo, sha, "flux/platform", "failure", "")
	r.tick()
	card := r.repairCards(verdictDemo)[0]
	r.closeUnchanged(card.ID, dnsReason)
	r.tick()
	r.tick()
	cards := r.repairCards(verdictDemo)
	if len(cards) != 2 || cards[1].Kind != "human" || cards[1].SHA != sha || len(r.reruns()) != 0 {
		t.Fatalf("repair cards %+v, reruns %q; want the closed one and one human card on %s", cards, r.reruns(), sha)
	}
	for _, want := range []string{"Its repair card #" + strconv.FormatInt(card.IssueNumber, 10) + " closed with nothing to change: " + dnsReason, "So the cause lies outside the repository"} {
		if !strings.Contains(cards[1].Objective, want) {
			t.Fatalf("the human card misses %q:\n%s", want, cards[1].Objective)
		}
	}
}

// A repair card that merged its fix holds the red head it was filed for, and
// the fix's own red head files a new repair card.
func TestAMergedRepairCardHoldsItsHeadAlone(t *testing.T) {
	r := newVerdictRig(t, demoProject("flux/platform"))
	red := func() string {
		sha := r.push(verdictDemo)
		r.run(verdictDemo, sha, "success")
		r.status(verdictDemo, sha, "flux/platform", "failure", "")
		r.tick()
		return sha
	}
	red()
	card := r.repairCards(verdictDemo)[0]
	if err := r.store.TransitionTask(t.Context(), card.ID, []string{card.Status}, "merged"); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if cards := r.repairCards(verdictDemo); len(cards) != 1 {
		t.Fatalf("on the old head: %d repair cards; want the merged card alone", len(cards))
	}
	next := red()
	if cards := r.repairCards(verdictDemo); len(cards) != 2 || cards[1].Kind != "agent" || cards[1].SHA != next {
		t.Fatalf("on the fix's head: repair cards %+v; want a new agent card on %s", cards, next)
	}
}

// An open repair card whose head turns green under it closes as factoryd's
// with no push, and the merged card the head carries ends covered.
func TestAnOpenRepairCardClosesWhenItsHeadTurnsGreenUnderIt(t *testing.T) {
	r := newVerdictRig(t, demoProject("flux/platform"))
	var ended []string
	r.poller.End = func(_ context.Context, id string, _ int64) error { ended = append(ended, id); return nil }
	sha := r.push(verdictDemo)
	r.merged(2, sha)
	r.run(verdictDemo, sha, "success")
	r.status(verdictDemo, sha, "flux/platform", "failure", "")
	r.tick()
	card := r.repairCards(verdictDemo)[0]
	r.status(verdictDemo, sha, "flux/platform", "success", "")
	r.tick()
	want := "The chain of sf/demo concluded green at " + sha + ", so the red this card was filed for no longer stands. Closing this issue."
	if closes := r.factoryCloses(card.ID); len(closes) != 1 || !strings.Contains(closes[0], want) {
		t.Fatalf("close records %q, want %q", closes, want)
	}
	if !slices.Equal(ended, []string{"t-merged"}) || len(r.repairCards(verdictDemo)) != 1 {
		t.Fatalf("ended %q, %d repair cards; want the merged card covered and the one card", ended, len(r.repairCards(verdictDemo)))
	}
}
