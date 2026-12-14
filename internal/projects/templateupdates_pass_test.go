package projects_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

func TestAMainWithoutDeployGetsTheTemplatesWholeDeploy(t *testing.T) {
	r := newTemplateRig(t, map[string]string{templateCI: templateRenderedCI, ".forgejo/workflows/pr.yml": "name: pr\n", "main.go": "package main\n"})
	r.pass(0)
	want := map[string]string{"deploy/smoke.sh": templateRenderedSmoke, "deploy/base/kustomization.yaml": "resources: []\n", "deploy/staging/kustomization.yaml": "namespace: demo-staging\n"}
	if got := r.proposed(); !maps.Equal(got, want) {
		t.Errorf("proposed %q\nwant %q", got, want)
	}
	if body := r.fj.Issue(templateRepo, 1).Body; body != templateBody("- `deploy/base/kustomization.yaml`: deploy/ missing\n",
		"- `deploy/smoke.sh`: deploy/ missing\n", "- `deploy/staging/kustomization.yaml`: deploy/ missing\n") {
		t.Errorf("description %q", body)
	}
}

func TestAProjectWithoutStagingGetsNoDeployAndNoPullRequest(t *testing.T) {
	r := newTemplateRig(t, map[string]string{templateCI: templateRenderedCI, ".forgejo/workflows/pr.yml": "name: pr\n", "main.go": "package main\n"})
	r.project(func(p *kernel.Project) { p.Environments = nil })
	r.pass(0)
	if got := r.writes(); len(got) != 0 {
		t.Errorf("writes %q", got)
	}
	if r.fj.Issue(templateRepo, 1) != nil {
		t.Error("a pull request opened")
	}
	if !strings.Contains(r.logs.String(), "project demo-app: template update: no change\n") {
		t.Errorf("log lacks the pass's line:\n%s", r.logs)
	}
}

func TestAFactoryFileTheTemplateGainedComesOnceAndAProjectsOwnStays(t *testing.T) {
	const gained = "list: [node, factory/update.mjs, list]\n"
	for name, tc := range map[string]struct {
		update string
		want   map[string]string
		body   string
	}{
		"missing": {"", map[string]string{"factory/update.yaml": gained}, templateBody("- `factory/update.yaml`: missing\n")},
		"its own": {"list: [make, list]\n", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			main := templateEqualMain()
			if tc.update != "" {
				main["factory/update.yaml"] = tc.update
			}
			r := newTemplateRig(t, main)
			r.template("factory/update.yaml", gained)
			r.pass(0)
			if tc.want == nil {
				if got := r.writes(); len(got) != 0 {
					t.Errorf("writes %q", got)
				}
				if r.fj.Repo(templateFork) != nil || r.fj.Issue(templateRepo, 1) != nil {
					t.Error("a fork or a pull request exists")
				}
				return
			}
			if got := r.proposed(); !maps.Equal(got, tc.want) {
				t.Errorf("proposed %q, want %q", got, tc.want)
			}
			if body := r.fj.Issue(templateRepo, 1).Body; body != tc.body {
				t.Errorf("description %q, want %q", body, tc.body)
			}
		})
	}
}

func TestAMainEqualToTheRenderGetsNoForkAndNoWrite(t *testing.T) {
	r := newTemplateRig(t, templateEqualMain())
	r.pass(0)
	if got := r.writes(); len(got) != 0 {
		t.Errorf("writes %q", got)
	}
	if r.fj.Repo(templateFork) != nil {
		t.Error("a fork exists")
	}
	if !strings.Contains(r.logs.String(), "project demo-app: template update: no change\n") {
		t.Errorf("log:\n%s", r.logs)
	}
}

func TestASecondPassBringsTheBranchToTheNewRenderAndAThirdWritesNothing(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	r.template(templateCI, "image: [[.Image]]\n")
	r.template("deploy/smoke.sh", "curl -f [[.Name]]\n")
	r.fj.Commit(templateRepo, "main", "ours, later", map[string]string{"cmd/server/main.go": "package main // ours, later\n"})
	r.fj.Commit(templateFork, factoryd.TemplateUpdateBranch, "planted", map[string]string{"README.md": "planted\n", "AGENTS.md": "# planted\n"})
	r.logs.reset()
	r.pass(0)
	if got, want := r.proposed(), map[string]string{"deploy/smoke.sh": "curl -f demo-app\n"}; !maps.Equal(got, want) {
		t.Errorf("proposed %q\nwant %q", got, want)
	}
	pr := r.fj.Issue(templateRepo, 1)
	if pr.State != "open" || pr.Body != templateBody("- `deploy/smoke.sh`: missing\n") {
		t.Errorf("pull request %+v", pr)
	}
	if line := "project demo-app: template update: updated pull request #1: .forgejo/workflows/ci.yml, AGENTS.md, deploy/smoke.sh, README.md\n"; !strings.Contains(r.logs.String(), line) {
		t.Errorf("log:\n%s", r.logs)
	}
	before := len(r.writes())
	r.pass(0)
	if got := r.writes()[before:]; len(got) != 0 {
		t.Errorf("a pass with nothing to change wrote %q", got)
	}
}

func TestAPullRequestIsClosedWhenMainEqualsTheRenderAndTheCommentComesFirst(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	r.fj.Commit(templateRepo, "main", "by hand", map[string]string{templateCI: templateRenderedCI, "deploy/smoke.sh": templateRenderedSmoke})
	before := len(r.writes())
	r.pass(0)
	want := []string{"POST /api/v1/repos/demo-app/demo-app/issues/1/comments basic factory-agent",
		"DELETE /api/v1/repos/factory-projects/demo-app/branches/factory%2Ftemplate-update token projects-tok",
		"PATCH /api/v1/repos/demo-app/demo-app/pulls/1 token projects-tok"}
	if got := r.writes()[before:]; !slices.Equal(got, want) {
		t.Errorf("writes %q\nwant %q", got, want)
	}
	if r.state(1) != "closed" || !r.branchGone() {
		t.Errorf("pull request %q, branch gone %v", r.state(1), r.branchGone())
	}
	if want := []string{"factory-agent: Closing this pull request: main's files equal the template's."}; !slices.Equal(r.comments(1), want) {
		t.Errorf("comments %q", r.comments(1))
	}
	if line := "project demo-app: template update: closed pull request #1: main's files equal the template's\n"; !strings.Contains(r.logs.String(), line) {
		t.Errorf("log:\n%s", r.logs)
	}
}

func TestAMainThatConflictsWithTheBranchClosesItAndTheNextPassOpensAnewOneAndAMergedOneIsLeftBehindOnTheNextChange(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	r.fj.Commit(templateRepo, "main", "by hand", map[string]string{templateCI: "image: by hand\n"})
	r.pass(0)
	if want := []string{"factory-agent: Closing this pull request: main conflicts with its branch, and the next pass opens it anew from main."}; r.state(1) != "closed" || !r.branchGone() || !slices.Equal(r.comments(1), want) {
		t.Fatalf("pull request %q, comments %q", r.state(1), r.comments(1))
	}
	r.pass(0)
	if got, want := r.proposed(), map[string]string{templateCI: templateRenderedCI, "deploy/smoke.sh": templateRenderedSmoke}; r.fj.Issue(templateRepo, 2) == nil || !maps.Equal(got, want) {
		t.Fatalf("proposed %q, want %q", got, want)
	}
	r.merge(2)
	r.template(templateCI, "image: [[.Image]]\n")
	r.logs.reset()
	r.pass(0)
	if r.fj.Issue(templateRepo, 3) != nil || !r.branchGone() ||
		!strings.Contains(r.logs.String(), "template update: waiting: deleted the branch factory-projects/demo-app:factory/template-update a closed pull request left; the next pass opens a new one\n") {
		t.Fatalf("branch gone %v\n%s", r.branchGone(), r.logs)
	}
	r.pass(0)
	if got, want := r.proposed(), map[string]string{templateCI: "image: git.aisoftwarefactory.world/demo-app/demo-app\n"}; r.fj.Issue(templateRepo, 3) == nil || !maps.Equal(got, want) {
		t.Errorf("proposed %q, want %q", got, want)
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

func TestAChangedDescriptionAloneIsPutBack(t *testing.T) {
	r := newTemplateRig(t, templateStage15Main())
	r.pass(0)
	r.edit(1, `{"body":"edited by hand"}`)
	before := len(r.writes())
	r.logs.reset()
	r.pass(0)
	if got := r.fj.Issue(templateRepo, 1).Body; got != templateBody("- `.forgejo/workflows/ci.yml`: differs\n", "- `deploy/smoke.sh`: missing\n") {
		t.Errorf("description %q", got)
	}
	if len(r.writes()) != before+1 || !strings.Contains(r.logs.String(), "project demo-app: template update: updated pull request #1: its description\n") {
		t.Errorf("writes %q\n%s", r.writes()[before:], r.logs)
	}
}
