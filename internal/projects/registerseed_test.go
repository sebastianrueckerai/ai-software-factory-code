package projects_test

import (
	"strings"
	"testing"
)

// registerSeeded is the fixture's file naming the template mini.
func registerSeeded() string { return registerDemoFile("template: mini\n") }

var registerSeededFiles = map[string]string{
	".forgejo/workflows/ci.yml":         "env:\n  IMAGE: git.example/demo-app/demo-app\n  GIT_SSH_REPO: demo-app/demo-app\n  TOKEN: ${{ secrets.X }}\n",
	"deploy/staging/kustomization.yaml": "namespace: demo-staging\n",
	"deploy/prod/kustomization.yaml":    "namespace: demo-prod\n",
	"AGENTS.md":                         "# demo-app\n",
	".forgejo/workflows/pr.yml":         "name: pr\n",
	".forgejo/roll.sh":                  "#!/bin/sh\n",
	"deploy/base/kustomization.yaml":    "resources: []\n",
}

// An empty repository whose project names a template gets the rendered
// files as one commit on main by factory-projects.
func TestSeedRendersTemplate(t *testing.T) {
	r := newRegisterRig(t, "register", registerSeeded())
	r.register(t)
	sha := r.forge.Branch(registerRepo, "main")
	if sha == "" {
		t.Fatalf("main was not seeded:\n%s", r.log)
	}
	for path, want := range registerSeededFiles {
		if got, ok := r.forge.File(registerRepo, "main", path); !ok || got != want {
			t.Errorf("%s = %q, %v; want %q", path, got, ok, want)
		}
	}
	if got, want := r.forge.Message(registerRepo, sha), "Seed from template mini (registration)\n\nFactory-Role: registration\n"; got != want {
		t.Errorf("seed commit message = %q, want %q", got, want)
	}
	if got := r.forge.Parents(registerRepo, sha); len(got) != 0 {
		t.Errorf("the seed commit has parents %v, want the first commit", got)
	}
	var seeds int
	for _, c := range r.forge.Calls("POST") {
		if strings.HasPrefix(c, "POST /api/v1/repos/demo-app/demo-app/contents") {
			seeds++
			if !strings.HasSuffix(c, " token "+projectsToken) {
				t.Errorf("seed written as %q, want the projects token", c)
			}
		}
	}
	if seeds != 1 {
		t.Errorf("%d contents calls, want one commit", seeds)
	}
	r.wantLines(t, "seed: created "+sha+" from template mini")
}

// A repository with main is never seeded, whatever its project names; one
// without a template waits for main's first push.
func TestSeedSkipsExistingMain(t *testing.T) {
	r := newRegisterRig(t, "register", registerSeeded())
	r.existing(map[string]string{"README.md": "mine\n"})
	before := r.forge.Branch(registerRepo, "main")
	r.register(t)
	if got := r.forge.Branch(registerRepo, "main"); got != before {
		t.Fatalf("main moved %s -> %s", before, got)
	}
	r.wantLines(t, "seed: no change")

	r = newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	if got := r.forge.Branches(registerRepo); len(got) != 0 {
		t.Fatalf("an empty repository without a template got branches %v", got)
	}
	r.wantLines(t, "seed: waiting: no template; main's first push starts the project")
}
