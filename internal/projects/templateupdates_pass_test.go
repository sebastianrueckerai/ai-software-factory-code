package projects_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestAMainWithoutTheSmokeJobGetsOnePullRequestWithOnlyTheTemplatesFiles(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	want := map[string]string{templateCI: templateRenderedCI, "deploy/smoke.sh": templateRenderedSmoke}
	if got := r.proposed(); !maps.Equal(got, want) {
		t.Errorf("proposed %q\nwant %q", got, want)
	}
	prs := r.fj.Issue(templateRepo, 1)
	if prs == nil || prs.Pull == nil || prs.Pull.Head != factoryd.TemplateUpdateBranch || prs.State != "open" || prs.Title != factoryd.TemplateUpdateTitle ||
		prs.Body != templateBody("- `.forgejo/workflows/ci.yml`: differs\n", "- `deploy/smoke.sh`: missing\n") {
		t.Fatalf("pull request %+v", prs)
	}
	for _, w := range r.writes() {
		if !strings.HasSuffix(w, " token "+projectsToken) {
			t.Errorf("write not by factory-projects: %s", w)
		}
	}
	if line := "project demo-app: template update: created pull request #1: .forgejo/workflows/ci.yml, deploy/smoke.sh\n"; !strings.Contains(r.logs.String(), line) {
		t.Errorf("log:\n%s", r.logs)
	}
}

func TestAPullRequestClosedByAPersonStandsUntilTheRenderChanges(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	r.fj.Close(templateRepo, 1, "an-approver")
	before := len(r.writes())
	r.logs.reset()
	r.pass(0)
	r.pass(0)
	const line = "project demo-app: template update: waiting: #1 closed unmerged; the template's next change reopens it\n"
	if got := r.writes()[before:]; len(got) != 0 || r.branchGone() || strings.Count(r.logs.String(), line) != 2 {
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
