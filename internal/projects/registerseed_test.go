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

// A project whose file registers no staging is seeded without deploy/.
func TestSeedWithoutStagingBringsNoDeploy(t *testing.T) {
	file := strings.NewReplacer("namespaces: [demo-staging, demo-prod]\n", "namespaces: [demo-prod]\n",
		"environments:\n", "", "  - {namespace: demo-staging, path: deploy/staging, hostname: demo-staging.example.org}\n", "",
		"  - {namespace: demo-prod, path: deploy/prod}\n", "").Replace(registerSeeded())
	r := newRegisterRig(t, "register", file)
	r.register(t)
	for path := range registerSeededFiles {
		_, ok := r.forge.File(registerRepo, "main", path)
		if want := !strings.HasPrefix(path, "deploy/"); ok != want {
			t.Errorf("%s seeded: %v, want %v", path, ok, want)
		}
	}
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

// A registered empty repository whose file gains a template after main's
// protection exists is not seeded, and the steps after the seed still run.
func TestSeedSkipsProtectedMain(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	r.record(t, registerSeeded())
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if got := r.forge.Branches(registerRepo); len(got) != 0 {
		t.Fatalf("seeded under main's protection: %v", got)
	}
	r.wantLines(t, "seed: waiting: main's protection exists, which refuses the seed; push main's first commit", "protection main: no change", "labels: no change")
}

// The seed commit lands before main's protection is made, and the same
// reconcile starts the deploy branch from it.
func TestSeedBeforeProtection(t *testing.T) {
	r := newRegisterRig(t, "register", registerSeeded())
	r.register(t)
	seed, protect := -1, -1
	for i, c := range r.forge.Calls("POST") {
		switch {
		case strings.HasPrefix(c, "POST /api/v1/repos/demo-app/demo-app/contents") && seed < 0:
			seed = i
		case strings.HasPrefix(c, "POST /api/v1/repos/demo-app/demo-app/branch_protections") && protect < 0:
			protect = i
		}
	}
	if seed < 0 || protect < 0 || seed > protect {
		t.Fatalf("seed at %d, first protection at %d: %v", seed, protect, r.forge.Calls("POST"))
	}
	if main := registerMainRule(r); main["rule_name"] != "main" {
		t.Fatalf("main's protection = %v", main)
	}
	if got, want := r.forge.Branch(registerRepo, "deploy"), r.forge.Branch(registerRepo, "main"); got == "" || got != want {
		t.Fatalf("deploy = %q, want the seed commit %q", got, want)
	}
	r.wantLines(t, "branch deploy: created", "protection deploy: created")
}

// ready_at is set by the first reconcile whose every line is created,
// updated, no change, ensured or ready, and never cleared; a step that fails
// leaves it unset.
func TestReadyAtAfterCleanReconcile(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	if !r.row(t).ReadyAt.IsZero() {
		t.Fatalf("ready after a reconcile that waits for main:\n%s", r.log)
	}
	r.forge.Commit(registerRepo, "main", "first", map[string]string{"README.md": "demo\n"})
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	ready := r.row(t).ReadyAt
	if ready.IsZero() {
		t.Fatalf("not ready after a clean reconcile:\n%s", r.log)
	}
	r.forge.Fail("GET /api/v1/repos/demo-app/demo-app/hooks", 500, "no hooks today")
	r.log.Reset()
	if err := r.reconcile(t); err == nil {
		t.Fatal("the failing step passed")
	}
	if got := r.row(t).ReadyAt; !got.Equal(ready) {
		t.Fatalf("a later failing reconcile changed ready_at %v -> %v", ready, got)
	}

	r = newRegisterRig(t, "register", registerDemoFile(""))
	r.existing(map[string]string{"README.md": "demo\n"})
	r.forge.Fail("GET /api/v1/repos/demo-app/demo-app/hooks", 500, "no hooks today")
	if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil {
		t.Fatal("the failing step passed")
	}
	if !r.row(t).ReadyAt.IsZero() {
		t.Fatal("ready after a failed step")
	}
}

// The column is set once and read back with the project.
func TestProjectReadyIsSetOnce(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	ctx := t.Context()
	if _, err := r.store.EnsureProjectRows(ctx, []string{"demo-app"}); err != nil {
		t.Fatal(err)
	}
	if !r.row(t).ReadyAt.IsZero() {
		t.Fatalf("a new row is ready: %v", r.row(t).ReadyAt)
	}
	if err := r.store.SetProjectReady(ctx, "demo-app"); err != nil {
		t.Fatal(err)
	}
	first := r.row(t).ReadyAt
	if first.IsZero() {
		t.Fatal("ready_at is unset after SetProjectReady")
	}
	if err := r.store.SetProjectReady(ctx, "demo-app"); err != nil {
		t.Fatal(err)
	}
	if second := r.row(t).ReadyAt; !second.Equal(first) {
		t.Fatalf("a second SetProjectReady moved ready_at %v -> %v", first, second)
	}
}
