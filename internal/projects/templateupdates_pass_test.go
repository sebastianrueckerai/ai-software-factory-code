package projects_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
)

// A main seeded before the smoke job gets one pull request by
// factory-projects that writes only the template's files, and one queued
// card for it whose run starts.
func TestAMainWithoutTheSmokeJobGetsOnePullRequestWithOnlyTheTemplatesFilesAndItsCard(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	want := map[string]string{templateCI: templateRenderedCI, "deploy/smoke.sh": templateRenderedSmoke}
	if got := r.proposed(); !maps.Equal(got, want) {
		t.Errorf("proposed %q\nwant %q", got, want)
	}
	pr := r.fj.Issue(templateRepo, 1)
	if pr == nil || pr.Pull == nil || pr.Pull.Head != projects.TemplateUpdateBranch || pr.State != "open" {
		t.Fatalf("pull request %+v", pr)
	}
	for _, w := range r.writes() {
		if strings.Contains(w, "/pulls") || strings.Contains(w, "/contents") || strings.Contains(w, "/branches") {
			if !strings.HasSuffix(w, " token "+projectsToken) {
				t.Errorf("write not by factory-projects: %s", w)
			}
		}
	}
	tasks, err := r.pg.ListTasksByStatus(context.Background(), "queued")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("queued cards %+v, %v; want one", tasks, err)
	}
	if card := tasks[0]; card.Source != kernel.SourceTemplateUpdate || card.PRNumber != 1 || card.Repository != templateRepo ||
		!slices.Equal(r.wf.ids(), []string{card.ID}) {
		t.Fatalf("card %+v, started %v; want pull request #1's card and its run", card, r.wf.ids())
	}
}

// An environment that a project registers after its seed gets its directory from
// the template update. One that it does not register gets none, and the files
// that main has stay the project's.
func TestATemplateUpdateBringsTheDirectoryOfALaterEnvironment(t *testing.T) {
	main := templateStage15Main()
	main[templateCI], main["deploy/smoke.sh"] = templateRenderedCI, templateRenderedSmoke
	r := newTemplateCardRig(t, main)
	r.template("deploy/prod/kustomization.yaml", "namespace: [[index .Namespaces \"deploy/prod\"]]\n")
	var both []kernel.Environment
	r.project(func(p *kernel.Project) { both, p.Environments = p.Environments, p.Environments[:1] })
	r.pass(0)
	if got := r.proposed(); len(got) != 0 {
		t.Fatalf("proposed %q before prod is registered", got)
	}
	r.project(func(p *kernel.Project) { p.Environments = both })
	r.pass(1)
	if got, want := r.proposed(), map[string]string{"deploy/prod/kustomization.yaml": "namespace: demo-prod\n"}; !maps.Equal(got, want) {
		t.Errorf("proposed %q\nwant %q", got, want)
	}
}

// A template pull request a human closed unmerged stands, with its branch,
// until the template's render changes; then it is cut afresh.
func TestAPullRequestClosedByAPersonStandsUntilTheRenderChanges(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	r.fj.Close(templateRepo, 1, "an-approver")
	before := len(r.writes())
	r.pass(0)
	r.pass(0)
	if got := r.writes()[before:]; len(got) != 0 || r.branchGone() {
		t.Fatalf("writes %q, branch gone %v\n%s", got, r.branchGone(), r.logs)
	}
	r.template("deploy/smoke.sh", "curl -f [[.Name]]\n")
	r.pass(0)
	if !r.branchGone() || r.fj.Issue(templateRepo, 2) != nil {
		t.Fatalf("branch gone %v", r.branchGone())
	}
	r.pass(0)
	if got, want := r.proposed(), map[string]string{templateCI: templateRenderedCI, "deploy/smoke.sh": "curl -f demo-app\n"}; r.fj.Issue(templateRepo, 2) == nil || r.state(2) != "open" || !maps.Equal(got, want) {
		t.Errorf("proposed %q, want %q", got, want)
	}
}

// closeCard ends the template card of pull request 1 closed by who, as the
// answer that closed it, and closes the pull request with it.
func (r *templateRig) closeCard(id, kind, who string) {
	r.t.Helper()
	if _, err := r.pg.Record(context.Background(), kernel.Event{TaskID: id, Repository: templateRepo, Kind: kind, Actor: who, Via: kernel.ViaFactoryd}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.pg.EndClosed(context.Background(), id, []string{"queued"}, "closed by "+who); err != nil {
		r.t.Fatal(err)
	}
	r.fj.Close(templateRepo, 1, r.fj.BotUser)
}

// failCard ends the template card of pull request 1 failed after its review,
// as a run does, and the factory closes the pull request with it.
func (r *templateRig) failCard(id string) {
	r.t.Helper()
	for _, step := range [][2]string{{"queued", "in-review"}, {"in-review", "failed"}} {
		if err := r.pg.TransitionTask(context.Background(), id, []string{step[0]}, step[1]); err != nil {
			r.t.Fatal(err)
		}
	}
	r.fj.Close(templateRepo, 1, r.fj.BotUser)
}

func (r *templateRig) queued() []kernel.Task {
	r.t.Helper()
	tasks, err := r.pg.ListTasksByStatus(context.Background(), "queued")
	if err != nil {
		r.t.Fatal(err)
	}
	return tasks
}

// A card that failed, however far it got, closed its pull request itself:
// the next pass reopens the pull request and files its card again.
func TestAFailedTemplateCardIsFiledAgainOnItsReopenedPullRequest(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	first := r.queued()[0]
	r.failCard(first.ID)
	r.pass(1)
	cards := r.queued()
	if r.state(1) != "open" || len(cards) != 1 || cards[0].ID == first.ID || cards[0].PRNumber != 1 {
		t.Fatalf("pull request 1 is %s, queued cards %+v; want it open with one new card on it", r.state(1), cards)
	}
}

// A card a person closed (a login's answer) is a person's no: the pass waits
// for the template's next change and writes nothing. A card the project agent
// closed is no person's, whatever its end state: the pass files it again.
func TestOnlyAPersonsCloseOfATemplateCardStands(t *testing.T) {
	for _, tc := range []struct {
		name, kind, who string
		filedAgain      bool
	}{
		{"a person's close of the pull request", kernel.EventQuestionAnswered, "an-approver", false},
		{"a person's denial", kernel.EventMergeDenied, "an-approver", false},
		{"the project agent's denial", kernel.EventMergeDenied, kernel.ChatUser, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTemplateCardRig(t, templateStage15Main())
			r.pass(1)
			first := r.queued()[0]
			r.closeCard(first.ID, tc.kind, tc.who)
			before := len(r.writes())
			if !tc.filedAgain {
				r.pass(0)
				if got := r.writes()[before:]; len(got) != 0 || r.state(1) != "closed" {
					t.Fatalf("writes %q, pull request 1 is %s; want none and closed", got, r.state(1))
				}
				return
			}
			r.pass(1)
			if cards := r.queued(); r.state(1) != "open" || len(cards) != 1 || cards[0].ID == first.ID {
				t.Fatalf("pull request 1 is %s, queued cards %+v; want it open with one new card", r.state(1), cards)
			}
		})
	}
}

// A card filed again that fails too ends the filing: one more card per
// pull request, then the failed card is the human's to read.
func TestATemplateCardThatFailsAgainIsNotFiledAThirdTime(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.pass(1)
	r.failCard(r.queued()[0].ID)
	r.pass(1)
	r.failCard(r.queued()[0].ID)
	before := len(r.writes())
	r.pass(0)
	r.pass(0)
	if got := r.writes()[before:]; len(got) != 0 || r.state(1) != "closed" || len(r.queued()) != 0 {
		t.Fatalf("writes %q, pull request 1 is %s, queued %d; want none, closed, none", got, r.state(1), len(r.queued()))
	}
}
