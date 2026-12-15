package projects_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
	if pr == nil || pr.Pull == nil || pr.Pull.Head != factoryd.TemplateUpdateBranch || pr.State != "open" {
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
		!slices.Equal(r.wf.Started(), []string{card.ID}) {
		t.Fatalf("card %+v, started %v; want pull request #1's card and its run", card, r.wf.Started())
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
