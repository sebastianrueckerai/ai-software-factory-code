package projects_test

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
)

const (
	exportProject = "demo-app"
	exportRepo    = "demo-app/demo-app"
	exportRemote  = "acme/app"
	exportToken   = "ghp-tok"
	exportAuth    = "bearer ghp-tok"
)

// fixedProjects lists the projects it holds and registers none.
type fixedProjects struct {
	projects.ProjectStore
	list []kernel.Project
}

func (f *fixedProjects) Projects(context.Context) ([]kernel.Project, error) { return f.list, nil }

func (f *fixedProjects) Project(_ context.Context, name string) (kernel.Project, bool, error) {
	for _, p := range f.list {
		if p.Name == name {
			return p, true, nil
		}
	}
	return kernel.Project{}, false, nil
}

func (f *fixedProjects) EnsureProjectRows(context.Context, []string) ([]string, error) {
	return nil, nil
}

// startedWorkflows records the cards whose workflow starts.
type startedWorkflows struct {
	factoryd.Workflows
	started chan string
}

func (w *startedWorkflows) Start(_ context.Context, id string) error {
	w.started <- id
	return nil
}

// exportRig is a registrar on a fake Forgejo and GitHub, a Postgres store and
// the project demo-app, whose loop runs from start until stop.
type exportRig struct {
	t    *testing.T
	fj   *forgetest.Forgejo
	f    *forge.Forgejo
	gh   *forgetest.GitHub
	pg   *projects.Store
	reg  *projects.Registrar
	wf   *startedWorkflows
	fork string
	sha  string // main of demo-app
	stop func()
}

func newExportRig(t *testing.T) *exportRig {
	t.Helper()
	fj, f := newForge(t)
	gh := forgetest.NewGitHub(t)
	gh.AddToken(exportToken, "u")
	pg := &projects.Store{PGStore: factorydtest.Store(t, "projects")}
	fj.AddRepo(exportRepo, map[string]string{"README.md": "demo\n"})
	fj.Grant(exportRepo, fj.BotUser, "write")
	fj.Grant(exportRepo, projectsUser, "admin")
	gh.AddRepo(exportRemote, map[string]string{"README.md": "demo\n"})
	wf := &startedWorkflows{started: make(chan string, 8)}
	p := kernel.Project{Name: exportProject, Repository: exportRepo, Agents: policy.AgentsCoder, File: true,
		Process: "maintenance", Tracks: policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}}
	r := &exportRig{t: t, fj: fj, f: f, gh: gh, pg: pg, wf: wf, fork: fj.BotUser + "/demo-app", sha: fj.Branch(exportRepo, "main")}
	r.reg = &projects.Registrar{
		Forgejo: f, Store: &fixedProjects{list: []kernel.Project{p}}, Mirrors: pg, Tasks: pg, Workflows: wf,
		GitHub: &forge.GitHub{API: gh.URL, Git: gh.URL, Forgejo: fj.URL}, ProjectsUser: projectsUser,
		Policy: func() policy.Tree { return policy.Tree{} },
	}
	return r
}

// start runs the registrar's loop until stop is called or the test ends.
func (r *exportRig) start() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.reg.ReconcileLoop(ctx, func() int64 { return 1 }, 10*time.Millisecond, time.Hour)
	}()
	r.stop = sync.OnceFunc(func() { cancel(); <-done })
	r.t.Cleanup(r.stop)
}

// eventually polls cond until it holds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *exportRig) put(m factoryd.Mirror) {
	r.t.Helper()
	m.Project, m.Direction, m.Username, m.Token = exportProject, factoryd.MirrorExport, cmpOr(m.Username, "u"), cmpOr(m.Token, exportToken)
	if err := r.pg.PutMirror(context.Background(), m); err != nil {
		r.t.Fatal(err)
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (r *exportRig) mirror() factoryd.Mirror {
	r.t.Helper()
	m, _, err := r.pg.Mirror(context.Background(), exportProject, factoryd.MirrorExport)
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

func (r *exportRig) card(id string) kernel.Task {
	r.t.Helper()
	k, _, err := r.pg.Task(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return k
}

// done files card id as done with a pull request of demo-app that adds file.
func (r *exportRig) done(id, objective, file string) int64 {
	r.t.Helper()
	ctx := context.Background()
	branch := "feat-" + id
	r.fj.SetBranch(exportRepo, branch, r.sha)
	r.fj.Commit(exportRepo, branch, "add "+file, map[string]string{file: id})
	n := r.fj.AddPull(exportRepo, "", branch, "main", r.fj.BotUser, objective).Number
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Status: "in-review", Repository: exportRepo, Objective: objective, Track: "direct"}); err != nil {
		r.t.Fatal(err)
	}
	if err := errors.Join(r.pg.SetTaskPR(ctx, id, n), r.pg.TransitionTask(ctx, id, []string{"in-review"}, "done")); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// A project's push mirror takes main alone to GitHub, never a stage's branch. One that an older factory made
// for every branch gives way to one of main alone, once, and a mirror to another remote stays.
func TestAnExportPushesMainAlone(t *testing.T) {
	r := newExportRig(t)
	ours, other := factoryd.GitHubAddress(exportRemote), "https://github.com/acme/other.git"
	repo := r.fj.Repo(exportRepo)
	repo.Mirrors = append(repo.Mirrors, forgetest.PushMirror{RemoteName: "every-branch", RemoteAddress: ours, LastUpdate: "1970-01-01T00:00:00Z"},
		forgetest.PushMirror{RemoteName: "other", RemoteAddress: other, LastUpdate: "1970-01-01T00:00:00Z"})
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.start()
	branches := func() map[string][]string {
		pms, err := r.f.PushMirrors(t.Context(), kernel.Repo{Owner: "demo-app", Name: "demo-app"})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, pm := range pms {
			out[pm.RemoteAddress] = append(out[pm.RemoteAddress], pm.BranchFilter)
		}
		return out
	}
	want := map[string][]string{ours: {"main"}, other: {""}}
	eventually(t, "a push mirror of main alone", func() bool { return reflect.DeepEqual(branches(), want) })
	time.Sleep(100 * time.Millisecond) // several polls
	if got := branches(); !reflect.DeepEqual(got, want) {
		t.Errorf("the mirrors after more polls push %v, want %v", got, want)
	}
}

func TestExportOpensAPullRequestForADoneCard(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-new", "Fix the link\n\nThe link 404s.", "fix.go")
	r.start()
	eventually(t, "t-new is open on GitHub", func() bool { return r.card("t-new").GitHubPRState == "open" })
	k := r.card("t-new")
	if k.GitHubPR != 1 || k.GitHubPRURL != "https://github.com/acme/app/pull/1" {
		t.Errorf("pull request = %d %s", k.GitHubPR, k.GitHubPRURL)
	}
	pull := r.gh.Repo(exportRemote).Pulls[0]
	if pull.Title != "Fix the link" || pull.Head != "factory/t-new" || pull.Base != "main" ||
		!strings.Contains(pull.Body, "The link 404s.") || !strings.Contains(pull.Body, "https://git.example/demo-app/demo-app/pulls/1") {
		t.Errorf("GitHub pull = %+v", *pull)
	}
	if got, want := r.gh.Branch(exportRemote, "factory/t-new"), r.fj.Branch(exportRepo, "feat-t-new"); got != want {
		t.Errorf("pushed head = %s, want %s", got, want)
	}
	eventually(t, "export state", func() bool { return r.mirror().State == "1 open pull request" })
}

// git runs the git binary in dir and answers its trimmed output.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// shareHistory makes GitHub's main the Forgejo repository's main, as the
// export's push mirror leaves it.
func (r *exportRig) shareHistory() {
	r.t.Helper()
	dir := r.t.TempDir()
	url := strings.Replace(r.fj.GitURL(exportRepo), "://", "://"+r.fj.BotUser+":"+r.fj.BotPassword+"@", 1)
	git(r.t, dir, "clone", "-q", url, "w")
	gh := strings.Replace(r.gh.URL, "://", "://u:"+exportToken+"@", 1) + "/" + exportRemote + ".git"
	git(r.t, dir+"/w", "push", "-q", "--force", gh, "main:main")
}
