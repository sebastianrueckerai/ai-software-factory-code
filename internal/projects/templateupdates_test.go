package projects_test

import (
	"bytes"
	"context"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	"deploy/staging/kustomization.yaml", "factory/update.yaml", "AGENTS.md", "README.md", "cmd/server/main.go"}

// templateStage15Main is a main seeded in Stage 15: its ci.yml has no smoke
// job, deploy/ no smoke.sh; its AGENTS.md and code are its own.
func templateStage15Main() map[string]string {
	return map[string]string{
		templateCI: "image: git.aisoftwarefactory.world/demo-app/demo-app\n", ".forgejo/workflows/pr.yml": "name: pr\n",
		"deploy/base/kustomization.yaml": "resources: []\n", "deploy/staging/kustomization.yaml": "namespace: demo-staging\n",
		"AGENTS.md": "# demo-app, our own words\n", "cmd/server/main.go": "package main // ours\n",
	}
}

// templateEqualMain is a main equal to the render, whose deploy/smoke.sh is
// its own.
func templateEqualMain() map[string]string {
	main := templateStage15Main()
	main[templateCI], main["deploy/smoke.sh"] = templateRenderedCI, "curl demo-app && authenticated_write\n"
	return main
}

// templateBody is the description of a template update pull request that
// lists lines.
func templateBody(lines ...string) string {
	return "Template ts-go, rendered for this project as registration seeds it, differs from main in these files:\n\n" + strings.Join(lines, "") +
		"\nfactoryd keeps this pull request to the template every hour and closes it once main equals it. It is a card: factoryd filed one for it, whose gates an approver's approval passes and whose merge merges this pull request.\n"
}

// templateProjects lists the one project the pass runs on, which a test
// changes between passes.
type templateProjects struct {
	factoryd.ProjectStore
	mu sync.Mutex
	p  kernel.Project
}

func (s *templateProjects) Projects(context.Context) ([]kernel.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []kernel.Project{s.p}, nil
}

// templateWorkflows records the cards whose workflow starts.
type templateWorkflows struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
}

func (w *templateWorkflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *templateWorkflows) Started() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.started)
}

// templateFaults forwards every request to Forgejo, and answers the next
// request that matches a fault with 500 instead, once.
type templateFaults struct {
	mu     sync.Mutex
	faults []templateFault
}

type templateFault struct{ method, path string }

func (f *templateFaults) failNext(method, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults = append(f.faults, templateFault{method, path})
}

func (f *templateFaults) take(r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.faults, func(x templateFault) bool { return x.method == r.Method && strings.Contains(r.URL.Path, x.path) })
	if i < 0 {
		return false
	}
	f.faults = slices.Delete(f.faults, i, i+1)
	return true
}

// templateLog is the log of a test, which the pass writes its line of each
// project to.
type templateLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *templateLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *templateLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type templateRig struct {
	t      *testing.T
	fj     *forgetest.Forgejo
	faults *templateFaults
	reg    *factoryd.Registrar
	list   *templateProjects
	pg     *factoryd.PGStore
	wf     *templateWorkflows
	logs   *templateLog
	card   bool
}

// newTemplateRig is demo-app, ready, on template ts-go, with main holding
// the files of main, and a Registrar on a fake Forgejo. The Registrar files
// no cards until a test calls withCards.
func newTemplateRig(t *testing.T, main map[string]string) *templateRig {
	t.Helper()
	fj, f := newForge(t)
	newTemplateRepo(t, fj, templateRepo, main)
	fj.Grant(templateRepo, projectsUser, "admin")
	faults := &templateFaults{}
	target, err := url.Parse(fj.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if faults.take(r) {
			_, _ = io.Copy(io.Discard, r.Body)
			http.Error(w, `{"message":"scripted failure"}`, http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	f.BaseURL = front.URL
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
	logs := &templateLog{}
	log.SetOutput(logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(io.Discard) })
	list := &templateProjects{p: p}
	return &templateRig{t: t, fj: fj, faults: faults, list: list, logs: logs, wf: &templateWorkflows{},
		reg: &factoryd.Registrar{Forgejo: f, Store: list, RegistryHost: "git.aisoftwarefactory.world", ProjectsUser: projectsUser,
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
	r.pg = pgStore(r.t, "template", "TRUNCATE tasks CASCADE")
	s3 := objectstest.New(r.t)
	r.reg.Cards, r.reg.Workflows = r.pg, r.wf
	r.reg.Timeline = &factoryd.Timeline{Objects: &objects.S3{Endpoint: s3.URL, Region: s3.Region, Bucket: s3.Bucket, AccessKey: s3.AccessKey, SecretKey: s3.SecretKey}}
	if _, err := r.reg.Forgejo.EnsureLabels(context.Background(), "demo-app", "demo-app", factoryd.BootLabels); err != nil {
		r.t.Fatal(err)
	}
	r.card = true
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
		onBranch, inBranch := r.fj.File(templateFork, factoryd.TemplateUpdateBranch, path)
		if inBranch && (!inMain || onBranch != onMain) {
			out[path] = onBranch
		}
	}
	return out
}

// branchGone reports whether the fork holds no branch of the template update.
func (r *templateRig) branchGone() bool {
	return r.fj.Branch(templateFork, factoryd.TemplateUpdateBranch) == ""
}

// state is the state of issue or pull request n of the project.
func (r *templateRig) state(n int64) string { return r.fj.Issue(templateRepo, n).State }

// comments are the bodies of the comments of issue or pull request n, each
// after its author.
func (r *templateRig) comments(n int64) []string {
	var out []string
	for _, c := range r.fj.Issue(templateRepo, n).Comments {
		out = append(out, c.User+": "+c.Body)
	}
	return out
}

// merge merges pull request n as an approver does; Forgejo keeps its branch.
func (r *templateRig) merge(n int64) {
	r.t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.fj.URL+"/api/v1/repos/"+templateRepo+"/pulls/"+strconv.FormatInt(n, 10)+"/merge", strings.NewReader(`{"Do":"merge"}`))
	if err != nil {
		r.t.Fatal(err)
	}
	req.SetBasicAuth(r.fj.BotUser, r.fj.BotPassword)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		r.t.Fatalf("merge of #%d: %s %s", n, resp.Status, b)
	}
}

func newTemplateRepo(t *testing.T, f *forgetest.Forgejo, full string, files map[string]string) {
	t.Helper()
	f.AddRepo(full, files)
	f.Grant(full, f.BotUser, "write")
}

func (l *templateLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Reset()
}
