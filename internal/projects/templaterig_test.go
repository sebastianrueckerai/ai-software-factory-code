package projects_test

import (
	"context"
	"log"
	"maps"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
)

const (
	templateRepo = "demo-app/demo-app"
	templateFork = projectsUser + "/demo-app"
	templateCI   = ".forgejo/workflows/ci.yml"
)

// the rendered files of the rig's template
const (
	templateRenderedCI    = "image: git.aisoftwarefactory.world/demo-app/demo-app\nsmoke: demo-app-smoke\n"
	templateRenderedSmoke = "curl demo-app\n"
)

// every path a test of the pass reads from a branch
var templatePaths = []string{templateCI, ".forgejo/workflows/pr.yml", "deploy/smoke.sh", "deploy/base/kustomization.yaml",
	"deploy/staging/kustomization.yaml", "deploy/prod/kustomization.yaml", "factory/update.yaml", "AGENTS.md", "README.md", "cmd/server/main.go"}

// templateStage15Main is a main seeded in Stage 15: its ci.yml has no smoke
// job, deploy/ no smoke.sh; its AGENTS.md and code are its own.
func templateStage15Main() map[string]string {
	return map[string]string{
		templateCI: "image: git.aisoftwarefactory.world/demo-app/demo-app\n", ".forgejo/workflows/pr.yml": "name: pr\n",
		"deploy/base/kustomization.yaml": "resources: []\n", "deploy/staging/kustomization.yaml": "namespace: demo-staging\n",
		"AGENTS.md": "# demo-app, our own words\n", "cmd/server/main.go": "package main // ours\n",
	}
}

// templateProjects lists the one project the pass runs on, which a test
// changes between passes.
type templateProjects struct {
	projects.ProjectStore
	mu sync.Mutex
	p  kernel.Project
}

func (s *templateProjects) Projects(context.Context) ([]kernel.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []kernel.Project{s.p}, nil
}

type templateRig struct {
	t    *testing.T
	fj   *forgetest.Forgejo
	reg  *projects.Registrar
	list *templateProjects
	pg   *projects.Store
	wf   *startRecorder
	logs *syncLog
}

// newTemplateRig is demo-app, ready, on template ts-go, with main holding
// the files of main, and a Registrar on a fake Forgejo. The Registrar files
// no cards until a test calls withCards.
func newTemplateRig(t *testing.T, main map[string]string) *templateRig {
	t.Helper()
	fj, f := newForge(t)
	newTemplateRepo(t, fj, templateRepo, main)
	fj.Grant(templateRepo, projectsUser, "admin")
	p := kernel.Project{Name: "demo-app", Repository: templateRepo, MergeRule: "auto", Objects: policy.ObjectsFactory, Agents: policy.AgentsCoder, File: true,
		Namespaces: []string{"demo-staging", "demo-prod"},
		Environments: []kernel.Environment{
			{Namespace: "demo-staging", Path: "deploy/staging", Hostname: "demo-staging.aisoftwarefactory.world"},
			{Namespace: "demo-prod", Path: "deploy/prod", Hostname: "demo.aisoftwarefactory.world"}},
		Process: "maintenance", Tracks: policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}},
		Template: "ts-go", ReadyAt: time.Now(),
		TemplateFiles: map[string]string{
			templateCI:                          "image: [[.Image]]\nsmoke: [[.Name]]-smoke\n",
			".forgejo/workflows/pr.yml":         "name: pr\n",
			"deploy/smoke.sh":                   "curl [[.Name]]\n",
			"deploy/base/kustomization.yaml":    "resources: []\n",
			"deploy/staging/kustomization.yaml": "namespace: [[index .Namespaces \"deploy/staging\"]]\n",
			"AGENTS.md":                         "# [[.Name]]\n",
			"cmd/server/main.go":                "package main\n",
		}}
	logs := &syncLog{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	list := &templateProjects{p: p}
	return &templateRig{t: t, fj: fj, list: list, logs: logs, wf: &startRecorder{},
		reg: &projects.Registrar{Forgejo: f, Store: list, RegistryHost: "git.aisoftwarefactory.world", ProjectsUser: projectsUser,
			Policy: func() policy.Tree { return policy.Tree{} }}}
}

// newTemplateCardRig is newTemplateRig with the card side wired: Postgres
// for the cards, a stub recording the runs they start, and a timeline on a
// fake object store.
func newTemplateCardRig(t *testing.T, main map[string]string) *templateRig {
	t.Helper()
	r := newTemplateRig(t, main)
	r.withCards()
	return r
}

func (r *templateRig) withCards() {
	r.t.Helper()
	r.pg = &projects.Store{PGStore: factorydtest.Store(r.t, "projects")}
	s3 := objectstest.New(r.t)
	r.reg.Cards, r.reg.Workflows = r.pg, r.wf
	r.reg.Timeline = &factoryd.Timeline{Objects: &objects.S3{Endpoint: s3.URL, Region: s3.Region, Bucket: s3.Bucket, AccessKey: s3.AccessKey, SecretKey: s3.SecretKey}}
	if _, err := r.reg.Forgejo.EnsureLabels(context.Background(), "demo-app", "demo-app", factoryd.BootLabels); err != nil {
		r.t.Fatal(err)
	}
}

// project changes the project the pass runs on.
func (r *templateRig) project(change func(p *kernel.Project)) {
	r.list.mu.Lock()
	defer r.list.mu.Unlock()
	change(&r.list.p)
}

// template changes a file of the template, as the template's own change.
func (r *templateRig) template(path, content string) {
	r.project(func(p *kernel.Project) {
		p.TemplateFiles = maps.Clone(p.TemplateFiles)
		p.TemplateFiles[path] = content
	})
}

// pass runs the template pass and fails the test unless it filed want cards.
func (r *templateRig) pass(want int) {
	r.t.Helper()
	if cards, err := r.reg.TemplateUpdates(context.Background()); cards != want || err != nil {
		r.t.Fatalf("the pass filed %d cards (%v), want %d", cards, err, want)
	}
}

// writes are the calls that changed Forgejo so far.
func (r *templateRig) writes() []string { return r.fj.Calls() }

// proposed are the files of the branch of the template update that differ
// from main's, with the branch's content: the pull request's change.
func (r *templateRig) proposed() map[string]string {
	r.t.Helper()
	out := map[string]string{}
	for _, path := range templatePaths {
		onMain, inMain := r.fj.File(templateRepo, "main", path)
		onBranch, inBranch := r.fj.File(templateFork, projects.TemplateUpdateBranch, path)
		if inBranch && (!inMain || onBranch != onMain) {
			out[path] = onBranch
		}
	}
	return out
}

// branchGone reports whether the fork holds no branch of the template update.
func (r *templateRig) branchGone() bool {
	return r.fj.Branch(templateFork, projects.TemplateUpdateBranch) == ""
}

// state is the state of issue or pull request n of the project.
func (r *templateRig) state(n int64) string { return r.fj.Issue(templateRepo, n).State }

func newTemplateRepo(t *testing.T, f *forgetest.Forgejo, full string, files map[string]string) {
	t.Helper()
	f.AddRepo(full, files)
	f.Grant(full, f.BotUser, "write")
}
