package projects_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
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
// files as one commit on main by factory-projects; a repository with main is
// never seeded.
func TestSeedRendersTemplateOnlyIntoAnEmptyRepository(t *testing.T) {
	r := newRegisterRig(t, registerSeeded())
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
	if seeds != 2 {
		t.Errorf("%d contents calls, want one commit on main and the one that starts deploy", seeds)
	}

	r = newRegisterRig(t, registerSeeded())
	r.existing(map[string]string{"README.md": "mine\n"})
	before := r.forge.Branch(registerRepo, "main")
	r.register(t)
	if got := r.forge.Branch(registerRepo, "main"); got != before {
		t.Fatalf("main moved %s -> %s", before, got)
	}
}

// routineStarts records the routine runs started, one for each workflow
// ID, as Temporal refuses a second start of an ID.
type routineStarts struct {
	factoryd.Workflows
	ids  map[string]bool
	runs []activityio.RoutineRunInput
}

func (w *routineStarts) StartRoutineRun(_ context.Context, in activityio.RoutineRunInput) error {
	if id := factoryd.RoutineRunID(in); !w.ids[id] {
		w.ids[id] = true
		w.runs = append(w.runs, in)
	}
	return nil
}

// A project whose registration completes with its default image pinned
// gets one run of its update routine started, due at its ready time, so
// the seed's lock files move before the first scan; a second reconcile
// starts none.
func TestARegisteredProjectStartsItsUpdateOnce(t *testing.T) {
	r := newRegisterRig(t, registerSeeded()+`images:
  default:
    digest: sha256:b9442d3aac927cc7477374f34eb8fc7b8af122a4c10021a44250691ff47d2356
    key: k-000000000000000000000001
    tools: [go, node]
routines:
  - name: update
    title: Update the dependencies
    why: A known vulnerability stays in main until an update moves it.
    files: pull-request
    pass: update
    while_open: hold
`)
	wf := &routineStarts{ids: map[string]bool{}}
	routines := &upkeep.Routines{Store: &upkeep.Store{PGStore: r.store.PGStore}, Current: func() policy.Version { return policy.Version{Tree: r.tree} }, Workflows: wf}
	r.reg.ReadyRoutines = routines.ProjectReady
	p := r.register(t)
	if p.ReadyAt.IsZero() {
		t.Fatalf("registration left demo-app unready:\n%s", r.log)
	}
	want := activityio.RoutineRunInput{Project: "demo-app", Routine: "update", Trigger: upkeep.TriggerReady, Due: p.ReadyAt}
	if len(wf.runs) != 1 || wf.runs[0].Project != want.Project || wf.runs[0].Routine != want.Routine || wf.runs[0].Trigger != want.Trigger || !wf.runs[0].Due.Equal(want.Due) {
		t.Fatalf("registration started %+v, want %+v", wf.runs, want)
	}
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	if len(wf.runs) != 1 {
		t.Errorf("a second reconcile started %+v, want none", wf.runs[1:])
	}
}
