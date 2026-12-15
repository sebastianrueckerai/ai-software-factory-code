package roll_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
	if card.Source != kernel.SourceRevert || card.SHA != head || card.PRNumber == 0 || card.RiskClass != "standard" || card.Kind != "agent" || card.Status != "queued" {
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
