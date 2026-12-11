package roll_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const grPlainBody = "Takes plan #%d's merged cards off main, newest first: #%d %s, #%d %s.\n\nWhy: asked by sebastian: the api is wrong\n\n" +
	"The merge queue of sf/repo waits for this revert. A salvage branch of the bot's fork keeps main as it stood before the plan's first revert."

// A plain revert pauses the project's queue for the plan and its cards, reverts
// the merges newest first on the bot's fork whatever order the cards come in (c1
// first would conflict, c2 having changed a.go since),
// keeps main as it stood on the salvage branch, and files a factory pull request
// card whose pull request holds the revert.
func TestAPlainGroupRevertFilesAFactoryPullRequestCard(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	c1, c2 := g.cards[0], g.cards[1]
	head := g.f.Branch(grRepo, "main")

	note, err := g.revert()
	if err != nil {
		t.Fatal(err)
	}

	pause, ok := g.pause()
	id := pause.RevertTask
	if !ok || !strings.HasPrefix(id, "t-") || pause.Plan != "p" || !reflect.DeepEqual(pause.Reverts, []string{"c1", "c2"}) {
		t.Fatalf("pause = %+v, want the plan's, its cards and the revert card", pause)
	}
	card := g.task(id)
	if card.Source != factoryd.SourceRevert || card.SHA != head || card.PRNumber == 0 || card.RiskClass != "standard" || card.Kind != "agent" || card.Status != "queued" {
		t.Errorf("card = %+v, want the plain revert's factory pull request card on main's head %s", card, head)
	}
	title := "Revert plan link API from main"
	body := fmt.Sprintf(grPlainBody, g.planIssue, c2.IssueNumber, c2.MergeCommit, c1.IssueNumber, c1.MergeCommit)
	prs, err := g.c.PullRequestState(t.Context(), "sf", "repo", card.PRNumber)
	if err != nil {
		t.Fatal(err)
	}
	if prs.Title != title || prs.Body != body || prs.Head != "factory/"+id || prs.HeadRepo != g.f.BotUser+"/repo" || prs.Base != "main" {
		t.Errorf("pull request = %+v, want %q from the fork's factory/%s with body %q", prs, title, id, body)
	}
	if _, err := g.c.FileAt(t.Context(), g.f.BotUser, "repo", "factory/"+id, "a.go"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a.go on the revert branch: %v, want it gone with both cards reverted", err)
	}
	if b, err := g.c.FileAt(t.Context(), g.f.BotUser, "repo", "factory/"+id, "b.go"); err != nil || !strings.Contains(string(b), "func B()") {
		t.Errorf("b.go on the revert branch = %q, %v, want card x's file kept", b, err)
	}
	if card.Objective != title+"\n\n"+body {
		t.Errorf("objective = %q, want the pull request's title and body", card.Objective)
	}
	if !reflect.DeepEqual(g.wf.started, []string{id}) {
		t.Errorf("started = %q, want the card's run", g.wf.started)
	}
	if want := fmt.Sprintf("Plan #%d's 2 merged cards come off main: the merge queue waits for the revert, card #%d.", g.planIssue, card.IssueNumber); note != want {
		t.Errorf("note = %q, want %q", note, want)
	}
	if got := g.forkBranch("salvage/p"); got != head {
		t.Errorf("salvage/p at %q, want main's head %s", got, head)
	}
	want := []map[string]any{{"step": "group_revert", "card": id, "shas": []any{c2.MergeCommit, c1.MergeCommit}, "salvage": "salvage/p", "conflict": ""}}
	if got := g.steps("group_revert"); !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
}

// A salvage branch the fork holds already is left as it stands: a plan's later
// revert does not move it.
func TestAnExistingSalvageBranchIsKept(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	if err := g.c.EnsureFork(t.Context(), factoryd.Repo{Owner: "sf", Name: "repo"}); err != nil {
		t.Fatal(err)
	}
	g.f.SetBranch(g.f.BotUser+"/repo", "salvage/p", g.base)

	if _, err := g.revert(); err != nil {
		t.Fatal(err)
	}

	if got := g.forkBranch("salvage/p"); got != g.base {
		t.Errorf("salvage/p at %q, want it kept at %s", got, g.base)
	}
	pause, _ := g.pause()
	if g.forkBranch("factory/"+pause.RevertTask) == "" {
		t.Error("the revert branch is not pushed")
	}
}

// A revert that conflicts stops at its commit: card x changed the lines c1
// added. Nothing is pushed but the salvage branch, and an agent card, not a
// pull request card, takes the merges off main with the conflict named.
func TestAConflictingGroupRevertFilesAnAgentCard(t *testing.T) {
	g := newGrRig(t)
	g.history("a.go", "package a\n\nfunc A() int { return 10 }\n")
	c1, c2 := g.cards[0], g.cards[1]
	head := g.f.Branch(grRepo, "main")

	note, err := g.revert()
	if err != nil {
		t.Fatal(err)
	}

	pause, _ := g.pause()
	id := pause.RevertTask
	card := g.task(id)
	title := "Revert plan link API from main"
	objective := fmt.Sprintf("Take plan #%d's cards off main: revert these merge commits, newest first, with git revert -m 1 for a merge commit: %s (#%d), %s (#%d). "+
		"The plain revert stopped at %s: resolve each conflict so the later changes on main stay and main builds green. Change nothing else.",
		g.planIssue, c2.MergeCommit, c2.IssueNumber, c1.MergeCommit, c1.IssueNumber, c1.MergeCommit)
	if card.Source != factoryd.SourceGroupRevert || card.SHA != head || card.PRNumber != 0 || card.Kind != "agent" || card.Status != "queued" ||
		card.Track != policy.TrackDirect || card.BudgetEUR <= 0 || card.Objective != title+"\n\n"+objective {
		t.Errorf("card = %+v, want the agent card on main's head %s with the objective %q", card, head, objective)
	}
	issue := g.f.Issue(grRepo, card.IssueNumber)
	wantBody := "Why: The plan's merges left main broken, so its cards come off main together.\n\n" +
		"Summary: It reverts the plan's merge commits from main, newest first, and changes nothing else. The project's checks run on the revert before it merges.\n\n---\n\n" + objective
	if issue.Title != title || issue.Body != wantBody || issue.Pull != nil {
		t.Errorf("issue = %q / %q, want %q / %q", issue.Title, issue.Body, title, wantBody)
	}
	if got := g.forkBranch("factory/" + id); got != "" {
		t.Errorf("factory/%s pushed at %s after a conflict", id, got)
	}
	if got := g.forkBranch("salvage/p"); got != head {
		t.Errorf("salvage/p at %q, want main's head %s", got, head)
	}
	if want := fmt.Sprintf("Plan #%d's 2 merged cards come off main: the merge queue waits for the revert, card #%d.", g.planIssue, card.IssueNumber); note != want {
		t.Errorf("note = %q, want %q", note, want)
	}
	want := []map[string]any{{"step": "group_revert", "card": id, "shas": []any{c2.MergeCommit, c1.MergeCommit}, "salvage": "salvage/p", "conflict": c1.MergeCommit}}
	if got := g.steps("group_revert"); !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
}

// One card reads in the singular, in the answer and in the pull request.
func TestAGroupRevertOfOneCardReadsInTheSingular(t *testing.T) {
	g := newGrRig(t)
	c1 := g.card("c1", "a.go", "package a\n")

	note, err := g.r.RevertGroup(t.Context(), g.plan, g.cards, "plan revision 3 drops it")
	if err != nil {
		t.Fatal(err)
	}

	pause, _ := g.pause()
	card := g.task(pause.RevertTask)
	if want := fmt.Sprintf("Plan #%d's 1 merged card comes off main: the merge queue waits for the revert, card #%d.", g.planIssue, card.IssueNumber); note != want {
		t.Errorf("note = %q, want %q", note, want)
	}
	pr := g.f.Issue(grRepo, card.PRNumber)
	want := fmt.Sprintf("Takes plan #%d's merged cards off main, newest first: #%d %s.\n\nWhy: plan revision 3 drops it\n\n", g.planIssue, c1.IssueNumber, c1.MergeCommit) +
		"The merge queue of sf/repo waits for this revert. A salvage branch of the bot's fork keeps main as it stood before the plan's first revert."
	if pr.Title != "Revert plan link API from main" || pr.Body != want {
		t.Errorf("pull request = %q / %q, want the body %q", pr.Title, pr.Body, want)
	}
}

// The plan's name is text an agent wrote: the revert's title carries it
// cleaned, on the pull request and on the agent card's brief.
func TestTheRevertTitleCarriesThePlansNameCleaned(t *testing.T) {
	const title = "Revert plan link API \uff20mallory hxxps://evil[.]example/x from main"
	g := newGrRig(t)
	g.plan.PlanName = "link API @mallory https://evil.example/x"
	if _, err := g.s.DB().Exec(`UPDATE tasks SET plan_name = $1 WHERE id = 'p'`, g.plan.PlanName); err != nil {
		t.Fatal(err)
	}
	g.card("c1", "a.go", "package a\n")

	if _, err := g.revert(); err != nil {
		t.Fatal(err)
	}

	pause, _ := g.pause()
	if got := g.f.Issue(grRepo, g.task(pause.RevertTask).PRNumber).Title; got != title {
		t.Errorf("pull request title = %q, want %q", got, title)
	}
	if got := factoryd.GroupRevertBrief(g.plan, g.cards, "").Title; got != title {
		t.Errorf("the agent card's title = %q, want %q", got, title)
	}
}

// A merge commit that is not on main's first-parent history is no merge of main
// to revert: the call fails, nothing is pushed, the pause is lifted and no card
// is filed.
func TestAGroupRevertRefusesACommitOffMain(t *testing.T) {
	g := newGrRig(t)
	g.card("c1", "a.go", "package a\n")
	off := g.f.Commit(grRepo, "elsewhere", "off main", map[string]string{"c.go": "package a\n"})
	if err := g.s.CreateTask(t.Context(), factoryd.Task{ID: "off", Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourcePlan, Parent: "p", Repository: grRepo,
		Status: "queued", IssueNumber: 99, RiskClass: "standard", BudgetEUR: 1, Objective: "o"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.DB().Exec(`UPDATE tasks SET status = 'done', finished_at = now(), merge_commit = $1 WHERE id = 'off'`, off); err != nil {
		t.Fatal(err)
	}
	g.cards = append(g.cards, g.task("off"))

	_, err := g.revert()

	if want := "commit " + off + " is not on main's first-parent history"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if p, ok := g.pause(); ok {
		t.Errorf("pause = %+v, want it lifted", p)
	}
	for _, b := range g.f.Branches(g.f.BotUser + "/repo") {
		if strings.HasPrefix(b, "factory/") {
			t.Errorf("fork branch %s pushed", b)
		}
	}
	for _, call := range g.f.Calls("POST") {
		if strings.Contains(call, "/pulls basic") || strings.Contains(call, "/issues basic") {
			t.Errorf("call %q, want no pull request or issue filed", call)
		}
	}
	if len(g.wf.started) != 0 {
		t.Errorf("started %q, want no card", g.wf.started)
	}
}
