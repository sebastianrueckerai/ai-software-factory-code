package forge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var exportRigs atomic.Int32

const (
	exportProject = "demo-app"
	exportRepo    = "demo-app/demo-app"
	exportRemote  = "acme/app"
	exportToken   = "ghp-tok"
	exportAuth    = "bearer ghp-tok"
)

// fixedProjects lists the projects it holds and registers none.
type fixedProjects struct {
	factoryd.ProjectStore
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
	pg   *factoryd.PGStore
	reg  *factoryd.Registrar
	wf   *startedWorkflows
	fork string
	sha  string // main of demo-app
	stop func()
}

func newExportRig(t *testing.T) *exportRig {
	t.Helper()
	ctx := context.Background()
	fj, f := newForge(t)
	gh := forgetest.NewGitHub(t)
	gh.AddToken(exportToken, "u")
	pg, err := factoryd.OpenStore(ctx, schematest.Scratch(t, fmt.Sprintf("ex%d", exportRigs.Add(1))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	pg.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	newRepo(t, fj, exportRepo, map[string]string{"README.md": "demo\n"})
	fj.Grant(exportRepo, projectsUser, "admin")
	gh.AddRepo(exportRemote, map[string]string{"README.md": "demo\n"})
	wf := &startedWorkflows{started: make(chan string, 8)}
	p := kernel.Project{Name: exportProject, Repository: exportRepo, Agents: policy.AgentsCoder, File: true,
		Process: "maintenance", Tracks: policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}}
	r := &exportRig{t: t, fj: fj, f: f, gh: gh, pg: pg, wf: wf, fork: fj.BotUser + "/demo-app", sha: fj.Branch(exportRepo, "main")}
	r.reg = &factoryd.Registrar{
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
	wantBody := "Fix the link\n\nThe link 404s.\n\nMerged in the AI software factory as https://git.example/demo-app/demo-app/pulls/1 (task t-new)."
	if pull.Title != "Fix the link" || pull.Head != "factory/t-new" || pull.Base != "main" || pull.Body != wantBody {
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

func TestExportSkipsCardsDoneBeforeThePut(t *testing.T) {
	r := newExportRig(t)
	r.done("t-old", "Before", "old.go")
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-new", "After", "new.go")
	r.start()
	eventually(t, "t-new is open", func() bool { return r.card("t-new").GitHubPRState == "open" })
	if k := r.card("t-old"); k.GitHubPR != 0 || k.GitHubPRState != "" {
		t.Errorf("t-old = %d %q, want left alone", k.GitHubPR, k.GitHubPRState)
	}
	if got := len(r.gh.Repo(exportRemote).Pulls); got != 1 {
		t.Errorf("GitHub holds %d pull requests, want 1", got)
	}
}

func TestExportStateWithNoCardCountsNone(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.start()
	eventually(t, "export state", func() bool { return r.mirror().State == "0 open pull requests" })
}

func TestExportOfAMirrorModeRowOpensNoPullRequest(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.done("t-new", "After", "new.go")
	r.start()
	eventually(t, "the mirror's state reads Forgejo", func() bool { return r.mirror().State == "failed: Forgejo holds no push mirror to acme/app" })
	if calls := r.gh.Calls(); len(calls) != 0 {
		t.Errorf("GitHub calls = %v, want none", calls)
	}
	if k := r.card("t-new"); k.GitHubPRState != "" {
		t.Errorf("card state = %q, want none", k.GitHubPRState)
	}
}

func TestExportRefusesWithAPlainLineAndAPutGivesOneMoreTry(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests, Token: "bad-token"})
	r.done("t-401", "Bad token", "a.go")
	r.start()
	const want = "failed: GitHub refused the export's repository acme/app: GitHub answered 401 Bad credentials"
	eventually(t, "t-401 fails", func() bool { return r.card("t-401").GitHubPRState == want })
	if len(r.gh.Repo(exportRemote).Pulls) != 0 || r.gh.Branch(exportRemote, "factory/t-401") != "" {
		t.Error("the refused card reached GitHub")
	}
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	if err := r.pg.ClearGitHubFailures(context.Background(), exportRepo); err != nil {
		t.Fatal(err)
	}
	eventually(t, "t-401 opens after the put", func() bool { return r.card("t-401").GitHubPRState == "open" })
}

func TestExportOfARepositoryOverTheCapFailsTheCard(t *testing.T) {
	r := newExportRig(t)
	repo := r.fj.Repo(exportRepo)
	r.fj.Edit(func() { repo.SizeKiB = 300 << 10 })
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-big", "Big", "a.go")
	r.start()
	const want = "failed: demo-app/demo-app is 300 MiB, over the 200 MiB the factory fetches to take a card to GitHub"
	eventually(t, "t-big fails", func() bool { return r.card("t-big").GitHubPRState == want })
	if r.gh.Branch(exportRemote, "factory/t-big") != "" {
		t.Error("the card's branch reached GitHub")
	}
}

func TestExportOfARejectedPushFailsTheCardWithoutTheToken(t *testing.T) {
	r := newExportRig(t)
	r.gh.Commit(exportRemote, "factory/t-rej", "elsewhere", map[string]string{"x": "y"})
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-rej", "Rejected", "a.go")
	r.start()
	eventually(t, "t-rej fails", func() bool { return strings.HasPrefix(r.card("t-rej").GitHubPRState, "failed:") })
	state := r.card("t-rej").GitHubPRState
	if !strings.HasPrefix(state, "failed: the push of factory/t-rej to GitHub was refused: git push: ") || !strings.Contains(state, "[rejected]") || strings.Contains(state, exportToken) {
		t.Errorf("state = %q", state)
	}
	if len(r.gh.Repo(exportRemote).Pulls) != 0 {
		t.Error("a pull request opened after the refused push")
	}
}

func TestExportOfAnUnreachableGitLeavesTheCardForTheNextPass(t *testing.T) {
	r := newExportRig(t)
	r.reg.GitHub.Git = "file://" + t.TempDir() + "/nowhere"
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-gone", "Gone", "a.go")
	r.start()
	eventually(t, "GitHub's repository is read", func() bool { return len(r.gh.Calls()) >= 3 })
	if k := r.card("t-gone"); k.GitHubPRState != "" || k.GitHubPR != 0 {
		t.Errorf("t-gone = %d %q, want left for the next pass", k.GitHubPR, k.GitHubPRState)
	}
	for _, c := range r.gh.Calls() {
		if strings.HasPrefix(c, "POST") {
			t.Errorf("call %q: a pull request opened without its branch", c)
		}
	}
}

func TestExportExplainsATokenWithoutPullRequestPermission(t *testing.T) {
	r := newExportRig(t)
	r.gh.Handle("POST /repos/acme/app/pulls", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by personal access token","status":"403"}`)
	})
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-deny", "Deny", "a.go")
	r.start()
	const want = `failed: factory/t-deny is on GitHub, but the export's token may not open pull requests: it needs the permission "Pull requests: read and write"`
	eventually(t, "t-deny fails", func() bool { return r.card("t-deny").GitHubPRState == want })
	if r.gh.Branch(exportRemote, "factory/t-deny") == "" {
		t.Error("the branch did not reach GitHub before the refusal")
	}
}

func TestExportNamesAnyOtherRefusedPullRequest(t *testing.T) {
	r := newExportRig(t)
	r.gh.Handle("POST /repos/acme/app/pulls", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"message":"Validation Failed","status":"422"}`)
	})
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-422", "Invalid", "a.go")
	r.start()
	eventually(t, "t-422 fails", func() bool {
		return r.card("t-422").GitHubPRState == "failed: GitHub refused the pull request: GitHub answered 422 Validation Failed"
	})
}

func TestExportRetriesAfterAGitHubServerError(t *testing.T) {
	r := newExportRig(t)
	var broken atomic.Bool
	broken.Store(true)
	r.gh.Handle("GET /repos/acme/app", func(w http.ResponseWriter, _ *http.Request) {
		switch {
		case broken.Load():
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, "<html>bad gateway</html>")
		default:
			fmt.Fprint(w, `{"default_branch":"main","size":23}`)
		}
	})
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-5xx", "Flaky", "a.go")
	r.start()
	eventually(t, "GitHub is read twice", func() bool { return len(r.gh.Calls()) >= 2 })
	if k := r.card("t-5xx"); k.GitHubPRState != "" {
		t.Fatalf("state after a 502 = %q, want none", k.GitHubPRState)
	}
	broken.Store(false)
	eventually(t, "t-5xx opens", func() bool { return r.card("t-5xx").GitHubPRState == "open" })
}

func TestExportRetriesAfterAnAnswerThatIsNotJSON(t *testing.T) {
	r := newExportRig(t)
	var broken atomic.Bool
	broken.Store(true)
	r.gh.Handle("GET /repos/acme/app", func(w http.ResponseWriter, _ *http.Request) {
		if broken.Load() {
			fmt.Fprint(w, "not json")
			return
		}
		fmt.Fprint(w, `{"default_branch":"main","size":23}`)
	})
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-junk", "Junk", "a.go")
	r.start()
	eventually(t, "GitHub is read twice", func() bool { return len(r.gh.Calls()) >= 2 })
	broken.Store(false)
	eventually(t, "t-junk opens", func() bool { return r.card("t-junk").GitHubPRState == "open" })
}

func TestExportReadsPullRequestStatesOnceAtTheStartOfTheLoop(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	ctx := context.Background()
	for i, id := range []string{"t-open", "t-merged", "t-closed"} {
		n := r.done(id, id, id+".go")
		if err := r.pg.SetGitHubPR(ctx, id, int64(i+1), "https://github.com/acme/app/pull/"+fmt.Sprint(i+1), "open"); err != nil {
			t.Fatal(err)
		}
		_ = n
	}
	repo := r.gh.Repo(exportRemote)
	r.gh.Edit(func() {
		repo.Pulls = []*forgetest.GitHubPull{{Number: 1, State: "open"}, {Number: 2, State: "closed", Merged: true}, {Number: 3, State: "closed"}}
	})
	r.start()
	eventually(t, "the states are read", func() bool { return r.card("t-closed").GitHubPRState == "closed" })
	eventually(t, "the export counts the open one", func() bool { return r.mirror().State == "1 open pull request" })
	if got := r.card("t-merged").GitHubPRState; got != "merged" {
		t.Errorf("t-merged = %q", got)
	}
	if got := r.card("t-open").GitHubPRState; got != "open" {
		t.Errorf("t-open = %q", got)
	}
	r.gh.Edit(func() { repo.Pulls[0].State = "closed" })
	r.done("t-next", "Next", "next.go")
	eventually(t, "t-next opens", func() bool { return r.card("t-next").GitHubPRState == "open" })
	if got := r.card("t-open").GitHubPRState; got != "open" {
		t.Errorf("t-open = %q after a pass inside the five minutes, want unread", got)
	}
	n := 0
	for _, c := range r.gh.Calls() {
		if strings.HasPrefix(c, "GET /repos/acme/app/pulls/") {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d reads of pull request states, want 3", n)
	}
}

func TestExportKeepsAStateItCannotRead(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-lost", "Lost", "a.go")
	if err := r.pg.SetGitHubPR(context.Background(), "t-lost", 9, "https://github.com/acme/app/pull/9", "open"); err != nil {
		t.Fatal(err)
	}
	r.start()
	eventually(t, "pull 9 is asked", func() bool { return slices.Contains(r.gh.Calls(), "GET /repos/acme/app/pulls/9 "+exportAuth) })
	eventually(t, "the export state is written", func() bool { return r.mirror().State == "1 open pull request" })
	if got := r.card("t-lost").GitHubPRState; got != "open" {
		t.Errorf("state = %q, want the old one kept", got)
	}
}

func TestExportDropsSyncBranchesWithoutAnOpenPullRequest(t *testing.T) {
	r := newExportRig(t)
	if err := r.f.EnsureFork(context.Background(), kernel.Repo{Owner: "demo-app", Name: "demo-app"}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"github/sync-aaaaaaa", "github/sync-bbbbbbb", "factory/t-x"} {
		r.fj.SetBranch(r.fork, b, r.sha)
	}
	r.fj.Commit(r.fork, "github/sync-bbbbbbb", "sync", map[string]string{"s": "1"})
	r.fj.AddPull(exportRepo, r.fork, "github/sync-bbbbbbb", "main", r.fj.BotUser, "Sync from GitHub bbbbbbb")
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.start()
	eventually(t, "the finished sync branch goes", func() bool { return r.fj.Branch(r.fork, "github/sync-aaaaaaa") == "" })
	for _, b := range []string{"github/sync-bbbbbbb", "factory/t-x", "main"} {
		if r.fj.Branch(r.fork, b) == "" {
			t.Errorf("branch %s was deleted", b)
		}
	}
}

// pushMirrorReads counts the reads of demo-app's push mirrors, one each
// pass of mirrorStates.
func (r *exportRig) pushMirrorReads() int {
	n := 0
	for _, q := range r.fj.Requests() {
		if q.Method == http.MethodGet && q.Path == "/api/v1/repos/"+exportRepo+"/push_mirrors" {
			n++
		}
	}
	return n
}

// A sync holds the git lock while it fetches from GitHub; the pass that
// runs meanwhile leaves the sync branches alone.
func TestASyncInProgressHoldsOffTheSyncBranchCleanup(t *testing.T) {
	r := newExportRig(t)
	if err := r.f.EnsureFork(context.Background(), kernel.Repo{Owner: "demo-app", Name: "demo-app"}); err != nil {
		t.Fatal(err)
	}
	r.fj.SetBranch(r.fork, "github/sync-aaaaaaa", r.sha)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	fetching, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.gh.Handle("/"+exportRemote+".git/", func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() { close(fetching) })
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	synced := make(chan error, 1)
	go func() {
		_, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian")
		synced <- err
	}()
	select {
	case <-fetching:
	case err := <-synced:
		t.Fatalf("the sync ended before its fetch from GitHub: %v", err)
	}
	r.start()
	eventually(t, "a whole pass", func() bool { return r.pushMirrorReads() >= 2 })
	close(release)
	if err := <-synced; err == nil {
		t.Error("the sync whose fetch GitHub refused succeeded")
	}
	if r.fj.Branch(r.fork, "github/sync-aaaaaaa") == "" {
		t.Error("the pass deleted a sync branch while a sync held the git lock")
	}
	for _, q := range r.fj.Requests() {
		if q.Path == "/api/v1/repos/"+r.fork+"/branches" {
			t.Errorf("the pass read the fork's branches while a sync held the git lock: %s", q)
		}
	}
}

func TestExportPassWithoutAGitHubDoesNothing(t *testing.T) {
	r := newExportRig(t)
	r.reg.GitHub = nil
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-new", "After", "new.go")
	r.start()
	time.Sleep(300 * time.Millisecond)
	if k := r.card("t-new"); k.GitHubPRState != "" || len(r.gh.Calls()) != 0 {
		t.Errorf("card state %q, GitHub calls %v", k.GitHubPRState, r.gh.Calls())
	}
}

const (
	getRepo   = "GET /repos/acme/app " + exportAuth
	postPulls = "POST /repos/acme/app/pulls " + exportAuth
)

// gitRequests are the requests of git over HTTP among reqs, as "METHOD path auth" lines without their repeats.
func gitRequests(reqs []forgetest.Request) []string {
	var out []string
	for _, q := range reqs {
		if strings.Contains(q.Path, ".git/") {
			if line := q.Method + " " + q.Path + " " + q.Auth; !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
	}
	slices.Sort(out)
	return out
}

func TestExportPassCallsGitHubInOrderAndCountsTwoOpenPullRequests(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-a", "First", "a.go")
	r.done("t-b", "Second\n\nmore", "b.go")
	r.start()
	eventually(t, "the export counts two", func() bool { return r.mirror().State == "2 open pull requests" })
	if got, want := r.gh.Calls(), []string{getRepo, postPulls, getRepo, postPulls}; !slices.Equal(got, want) {
		t.Errorf("GitHub calls = %q, want %q", got, want)
	}
	var bodies []map[string]string
	for _, q := range r.gh.Requests() {
		if q.Method == http.MethodPost && strings.HasSuffix(q.Path, "/pulls") {
			var b map[string]string
			if err := json.Unmarshal(q.Body, &b); err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, b)
		}
	}
	want := []map[string]string{
		{"title": "First", "head": "factory/t-a", "base": "main", "body": "First\n\nMerged in the AI software factory as https://git.example/demo-app/demo-app/pulls/1 (task t-a)."},
		{"title": "Second", "head": "factory/t-b", "base": "main", "body": "Second\n\nmore\n\nMerged in the AI software factory as https://git.example/demo-app/demo-app/pulls/2 (task t-b)."},
	}
	if fmt.Sprint(bodies) != fmt.Sprint(want) {
		t.Errorf("POST bodies = %v, want %v", bodies, want)
	}
	time.Sleep(500 * time.Millisecond)
	if n := len(r.gh.Calls()); n != 4 {
		t.Errorf("%d GitHub calls after the passes of half a second, want the 4 of the first", n)
	}
}

func TestExportRetriesAPullRequestTheTokenMayNotOpenOncePermissionIsGiven(t *testing.T) {
	r := newExportRig(t)
	var allowed atomic.Bool
	r.gh.Handle("POST /repos/acme/app/pulls", func(w http.ResponseWriter, _ *http.Request) {
		if !allowed.Load() {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"Resource not accessible by personal access token","status":"403"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"number":13,"html_url":"https://github.com/acme/app/pull/13"}`)
	})
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-deny", "Deny", "a.go")
	r.start()
	eventually(t, "t-deny fails", func() bool { return strings.HasPrefix(r.card("t-deny").GitHubPRState, "failed:") })
	allowed.Store(true)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	if err := r.pg.ClearGitHubFailures(context.Background(), exportRepo); err != nil {
		t.Fatal(err)
	}
	eventually(t, "t-deny opens", func() bool { return r.card("t-deny").GitHubPRState == "open" })
	if k := r.card("t-deny"); k.GitHubPR != 13 || k.GitHubPRURL != "https://github.com/acme/app/pull/13" {
		t.Errorf("pull request = %d %s", k.GitHubPR, k.GitHubPRURL)
	}
	if got, want := r.gh.Calls(), []string{getRepo, postPulls, getRepo, postPulls}; !slices.Equal(got, want) {
		t.Errorf("GitHub calls = %q, want %q", got, want)
	}
}

func TestExportFirstPassOfAStartReadsEachOpenPullRequestOnce(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	ctx := context.Background()
	for i, id := range []string{"t-one", "t-two"} {
		r.done(id, id, id+".go")
		n := 1 + i
		if err := r.pg.SetGitHubPR(ctx, id, int64(n), fmt.Sprintf("https://github.com/acme/app/pull/%d", n), "open"); err != nil {
			t.Fatal(err)
		}
	}
	repo := r.gh.Repo(exportRemote)
	r.gh.Edit(func() {
		repo.Pulls = []*forgetest.GitHubPull{{Number: 1, State: "closed", Merged: true}, {Number: 2, State: "open"}}
	})
	r.start()
	eventually(t, "the export counts one", func() bool { return r.mirror().State == "1 open pull request" })
	if a, b := r.card("t-one").GitHubPRState, r.card("t-two").GitHubPRState; a != "merged" || b != "open" {
		t.Errorf("states = %q, %q, want merged and open", a, b)
	}
	want := []string{"GET /repos/acme/app/pulls/1 " + exportAuth, "GET /repos/acme/app/pulls/2 " + exportAuth}
	if got := r.gh.Calls(); !slices.Equal(got, want) {
		t.Errorf("GitHub calls = %q, want %q", got, want)
	}
	time.Sleep(500 * time.Millisecond)
	if got := r.gh.Calls(); !slices.Equal(got, want) {
		t.Errorf("GitHub calls after later passes = %q, want no further state read inside the five minutes", got)
	}
}

func TestExportSwitchedToAnotherRemoteOpensTheLaterCardThere(t *testing.T) {
	r := newExportRig(t)
	r.gh.AddRepo("acme/other", map[string]string{"README.md": "other\n"})
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-first", "First", "a.go")
	r.start()
	eventually(t, "t-first opens", func() bool { return r.card("t-first").GitHubPRState == "open" })
	r.put(factoryd.Mirror{Remote: "acme/other", State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-later", "Later", "b.go")
	eventually(t, "t-later opens", func() bool { return r.card("t-later").GitHubPRState == "open" })
	eventually(t, "the export counts the later one", func() bool { return r.mirror().State == "1 open pull request" })
	want := []string{
		getRepo, postPulls,
		"GET /repos/acme/other " + exportAuth, "POST /repos/acme/other/pulls " + exportAuth,
	}
	if got := r.gh.Calls(); !slices.Equal(got, want) {
		t.Errorf("GitHub calls = %q, want %q", got, want)
	}
	if got := r.gh.Repo("acme/other").Pulls; len(got) != 1 || got[0].Head != "factory/t-later" {
		t.Errorf("acme/other pulls = %+v", got)
	}
	if got := len(r.gh.Repo(exportRemote).Pulls); got != 1 {
		t.Errorf("acme/app holds %d pull requests, want the first card's only", got)
	}
}

func TestExportCardFailuresAskGitHubOnceEachAndNeverOpenAPullRequest(t *testing.T) {
	r := newExportRig(t)
	sizeReads := func(r *exportRig) int {
		n := 0
		for _, q := range r.fj.Requests() {
			if q.Method == http.MethodGet && q.Path == "/api/v1/repos/"+exportRepo && q.Auth == "token projects-tok" {
				n++
			}
		}
		return n
	}
	idle := newExportRig(t)
	idle.start()
	time.Sleep(time.Second)
	base := sizeReads(idle)
	failed := func(want string) {
		t.Helper()
		eventually(t, want, func() bool { return strings.HasPrefix(r.card("t-f").GitHubPRState, want) })
	}
	retry := func(token string) {
		t.Helper()
		r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests, Token: token})
		if err := r.pg.ClearGitHubFailures(context.Background(), exportRepo); err != nil {
			t.Fatal(err)
		}
	}
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests, Token: "bad-token"})
	r.done("t-f", "Fails", "a.go")
	r.start()

	failed("failed: GitHub refused the export's repository acme/app: GitHub answered 401 Bad credentials")
	if got, want := r.gh.Calls(), []string{"GET /repos/acme/app bearer bad-token"}; !slices.Equal(got, want) {
		t.Errorf("calls after the 401 = %q, want %q", got, want)
	}
	if n := sizeReads(r); n != base {
		t.Errorf("Forgejo's repository was read %d times with the projects token, the %d of a project with no card included: the size was read before GitHub accepted the token", n, base)
	}

	repo := r.fj.Repo(exportRepo)
	r.fj.Edit(func() { repo.SizeKiB = 300 << 10 })
	retry(exportToken)
	failed("failed: demo-app/demo-app is 300 MiB, over the 200 MiB the factory fetches to take a card to GitHub")
	if n := sizeReads(r); n != base+1 {
		t.Errorf("Forgejo's repository was read %d times, want %d: the one of the over-cap step more", n, base+1)
	}

	r.fj.Edit(func() { repo.SizeKiB = 1 })
	r.gh.Commit(exportRemote, "factory/t-f", "elsewhere", map[string]string{"x": "y"})
	retry(exportToken)
	failed("failed: the push of factory/t-f to GitHub was refused: ")

	r.gh.Handle("GET /repos/acme/app", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found","status":"404"}`)
	})
	retry(exportToken)
	failed("failed: GitHub refused the export's repository acme/app: GitHub answered 404 Not Found")

	want := []string{"GET /repos/acme/app bearer bad-token", getRepo, getRepo, getRepo}
	if got := r.gh.Calls(); !slices.Equal(got, want) {
		t.Errorf("GitHub calls = %q, want one repository read per step and no POST", got)
	}
}

func TestExportGitRequestsCarryTheBasicLoginOfTheirRemote(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created", Mode: factoryd.ModePullRequests})
	r.done("t-git", "Git", "a.go")
	r.start()
	eventually(t, "t-git opens", func() bool { return r.card("t-git").GitHubPRState == "open" })
	for _, q := range gitRequests(r.fj.Requests()) {
		if !strings.HasSuffix(q, " basic "+projectsUser) {
			t.Errorf("Forgejo git request %q, want the projects user's basic login", q)
		}
	}
	if got := gitRequests(r.fj.Requests()); len(got) == 0 {
		t.Error("no git request reached Forgejo")
	}
	got := gitRequests(r.gh.Requests())
	if len(got) == 0 {
		t.Error("no git request reached GitHub")
	}
	for _, q := range got {
		if !strings.HasSuffix(q, " basic u") && !strings.HasSuffix(q, "info/refs ") {
			t.Errorf("GitHub git request %q, want the mirror's login u", q)
		}
	}
}
