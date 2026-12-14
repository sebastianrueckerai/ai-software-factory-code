package forge_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func short(sha string) string { return sha[:7] }

// sync runs GitHubSync of demo-app for sebastian and checks the stored result.
func (r *exportRig) sync(want string, failed bool) {
	r.t.Helper()
	got, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian")
	if failed {
		if err == nil || err.Error() != want {
			r.t.Fatalf("GitHubSync error = %v, want %q", err, want)
		}
		want = "failed: " + want
	} else if err != nil || got != want {
		r.t.Fatalf("GitHubSync = %q, %v, want %q", got, err, want)
	}
	if res := r.mirror().SyncResult; res != want {
		r.t.Fatalf("stored result = %q, want %q", res, want)
	}
}

func TestGitHubSyncWithoutAnExportIsRefused(t *testing.T) {
	r := newExportRig(t)
	if _, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian"); !errors.Is(err, factoryd.ErrNoExport) {
		t.Fatalf("err = %v, want ErrNoExport", err)
	}
}

func TestGitHubSyncOfAProjectNoStoreHoldsIsRefused(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.reg.Store = &fixedProjects{}
	if _, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian"); err == nil || err.Error() != factoryd.ErrNoExport.Error() {
		t.Fatalf("err = %v, want ErrNoExport", err)
	}
}

func TestGitHubSyncSaysNothingToSyncWhenMainHoldsGitHub(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.sync("main holds GitHub's default branch of acme/app at "+short(r.sha)+": nothing to sync.", false)
	r.sync("GitHub's default branch of acme/app is still at "+short(r.sha)+", which the last sync brought back: nothing to sync.", false)
}

func TestGitHubSyncOpensOnePullRequestFromTheBotsFork(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	moved := r.gh.Commit(exportRemote, "main", "on GitHub", map[string]string{"NOTES": "n"})
	s := short(moved)

	var wg sync.WaitGroup
	got := make([]string, 2)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			note, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian")
			got[i] = fmt.Sprint(note, "|", err)
		}()
	}
	wg.Wait()
	slices.Sort(got)
	want := []string{
		"GitHub's default branch of acme/app is still at " + s + ", which the last sync brought back: nothing to sync.|<nil>",
		"Pull request #1 brings GitHub's default branch of acme/app at " + s + " to main: " + r.fj.URL + "/demo-app/demo-app/pulls/1|<nil>",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("answers = %q, want %q", got, want)
	}
	if b := r.fj.Branch(r.fork, "github/sync-"+s); b != moved {
		t.Errorf("fork branch = %s, want %s", b, moved)
	}
	for _, b := range r.fj.Branches(exportRepo) {
		if strings.HasPrefix(b, "github/") {
			t.Errorf("project repository holds branch %s", b)
		}
	}
	pr := r.fj.Issue(exportRepo, 1)
	if pr == nil || pr.Title != "Sync from GitHub "+s || pr.Body != "GitHub's default branch of acme/app at "+moved+", brought back for sebastian." {
		t.Errorf("pull request = %+v", pr)
	}
	r.sync("GitHub's default branch of acme/app is still at "+s+", which the last sync brought back: nothing to sync.", false)
}

func TestGitHubSyncFilesTheCardOfItsPullRequestOnce(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	moved := r.gh.Commit(exportRemote, "main", "on GitHub", map[string]string{"NOTES": "n"})
	r.sync("Pull request #1 brings GitHub's default branch of acme/app at "+short(moved)+" to main: "+r.fj.URL+"/demo-app/demo-app/pulls/1", false)
	sum := sha256.Sum256([]byte("sync demo-app/demo-app 1"))
	id := "t-" + hex.EncodeToString(sum[:6])
	k := r.card(id)
	if k.Source != factoryd.SourceGitHubSync || k.PRNumber != 1 || k.Author != "sebastian" || k.IssueNumber == 0 {
		t.Fatalf("card = %+v, want a GitHub sync card of pull request 1 by sebastian", k)
	}
	select {
	case got := <-r.wf.started:
		if got != id {
			t.Errorf("workflow of %s started, want %s", got, id)
		}
	default:
		t.Error("the card's workflow did not start")
	}
	c := factoryd.GitHubSyncCard(exportRepo, moved, "sebastian", 1)
	if want := exportRepo + "'s default branch at " + moved + ", brought back for sebastian as pull request #1. Merging this card merges that pull request."; c.Body != want {
		t.Errorf("brief body = %q, want %q", c.Body, want)
	}
}

func TestGitHubSyncRefusesARepositoryOverTheCapOnEitherSide(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	ghRepo := r.gh.Repo(exportRemote)
	r.gh.Edit(func() { ghRepo.SizeKiB = 300 << 10 })
	r.sync("acme/app is 300 MiB on GitHub, over the 200 MiB the factory fetches to sync from GitHub", true)
	r.gh.Edit(func() { ghRepo.SizeKiB = 23 })
	repo := r.fj.Repo(exportRepo)
	r.fj.Edit(func() { repo.SizeKiB = 300 << 10 })
	r.sync("demo-app/demo-app is 300 MiB, over the 200 MiB the factory fetches to sync from GitHub", true)
}

func TestGitHubSyncRefusesAHeadThatChangesTheWorkflowDirectories(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	moved := r.gh.Commit(exportRemote, "main", "ci", map[string]string{".forgejo/workflows/ci.yml": "on: push\n"})
	r.sync("GitHub's default branch of acme/app at "+short(moved)+" changes .forgejo/, .gitea/ or .github/, which no pull request of the factory's may change: bring it back by hand", true)
	if len(r.fj.Branches(r.fork)) != 0 && r.fj.Branch(r.fork, "github/sync-"+short(moved)) != "" {
		t.Error("the refused head reached the fork")
	}
}

func TestGitHubSyncRefusesAHistoryThatSharesNothingWithMain(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	unrelated := r.gh.Orphan(exportRemote, "unrelated", map[string]string{"x": "y"})
	r.gh.SetBranch(exportRemote, "main", unrelated)
	r.sync("GitHub's default branch of acme/app at "+short(unrelated)+" shares no history with main: nothing synced", true)
}

func TestGitHubSyncKeepsTheTokenOutOfItsFailure(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.reg.GitHub.API = "http://" + exportToken + ".invalid:1"
	_, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian")
	if err == nil {
		t.Fatal("GitHubSync succeeded with no GitHub")
	}
	if strings.Contains(err.Error(), exportToken+".invalid") && !strings.Contains(err.Error(), "[token]") {
		t.Errorf("error = %q leaks the token", err)
	}
	if res := r.mirror().SyncResult; !strings.HasPrefix(res, "failed: ") || strings.Contains(res, exportToken) {
		t.Errorf("stored result = %q", res)
	}
}

func TestGitHubSyncWithoutATaskStoreFilesNoCard(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.reg.Tasks = nil
	moved := r.gh.Commit(exportRemote, "main", "on GitHub", map[string]string{"NOTES": "n"})
	r.sync("Pull request #1 brings GitHub's default branch of acme/app at "+short(moved)+" to main: "+r.fj.URL+"/demo-app/demo-app/pulls/1", false)
	select {
	case id := <-r.wf.started:
		t.Errorf("workflow of %s started", id)
	default:
	}
}

func TestGitHubSyncFilesNoSecondCardForAPullRequestThatHasOne(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	if err := r.pg.CreateTask(context.Background(), kernel.Task{ID: "t-has", Kind: "agent", Status: "in-review", Repository: exportRepo, Objective: "has", Track: "direct", PRNumber: 1}); err != nil {
		t.Fatal(err)
	}
	moved := r.gh.Commit(exportRemote, "main", "on GitHub", map[string]string{"NOTES": "n"})
	r.sync("Pull request #1 brings GitHub's default branch of acme/app at "+short(moved)+" to main: "+r.fj.URL+"/demo-app/demo-app/pulls/1", false)
	select {
	case id := <-r.wf.started:
		t.Errorf("workflow of %s started", id)
	default:
	}
}

// A git that hangs ends at the sync's deadline, and its remote helper with
// it: GitHub sees the connection close.
func TestGitHubSyncEndsAGitThatHangsAtItsDeadline(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	closed := make(chan struct{})
	var once sync.Once
	r.gh.Handle("/"+exportRemote+".git/", func(_ http.ResponseWriter, req *http.Request) {
		<-req.Context().Done()
		once.Do(func() { close(closed) })
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if _, err := r.reg.GitHubSync(ctx, exportProject, "sebastian"); err == nil {
		t.Fatal("GitHubSync of a git that hangs succeeded")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("GitHubSync returned after %s, want soon after its 1s deadline", took)
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Error("GitHub's connection stayed open: the remote helper outlived the deadline")
	}
}

func (r *exportRig) forkSyncBranches() []string {
	var out []string
	for _, b := range r.fj.Branches(r.fork) {
		if strings.HasPrefix(b, "github/") {
			out = append(out, b)
		}
	}
	slices.Sort(out)
	return out
}

// forgejoWrites are the API requests to Forgejo that are not reads.
func (r *exportRig) forgejoWrites() []string {
	var out []string
	for _, q := range r.fj.Requests() {
		if q.Method != http.MethodGet && !strings.Contains(q.Path, ".git/") {
			out = append(out, q.Method+" "+q.Path+" "+q.Auth)
		}
	}
	return out
}

func TestGitHubSyncOfARefusedHistoryLeavesOnlyTheEarlierSyncBranchAndWritesNothing(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	moved := r.gh.Commit(exportRemote, "main", "on GitHub", map[string]string{"NOTES": "n"})
	r.sync("Pull request #1 brings GitHub's default branch of acme/app at "+short(moved)+" to main: "+r.fj.URL+"/demo-app/demo-app/pulls/1", false)
	writes := r.forgejoWrites()

	unrelated := r.gh.Orphan(exportRemote, "unrelated", map[string]string{"x": "y"})
	r.gh.SetBranch(exportRemote, "main", unrelated)
	r.sync("GitHub's default branch of acme/app at "+short(unrelated)+" shares no history with main: nothing synced", true)
	if got, want := r.forkSyncBranches(), []string{"github/sync-" + short(moved)}; !slices.Equal(got, want) {
		t.Errorf("fork branches = %q, want %q", got, want)
	}
	if got := r.forgejoWrites(); !slices.Equal(got, writes) {
		t.Errorf("Forgejo writes = %q, want only those of the first sync %q", got, writes)
	}
}

func TestGitHubSyncOfTwoAtOnceMakesOnePullRequestAsTheBot(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	moved := r.gh.Commit(exportRemote, "main", "on GitHub", map[string]string{"NOTES": "n"})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var posts []forgetest.Request
	for _, q := range r.fj.Requests() {
		if q.Method == http.MethodPost && q.Path == "/api/v1/repos/demo-app/demo-app/pulls" {
			posts = append(posts, q)
		}
	}
	if len(posts) != 1 {
		t.Fatalf("%d POSTs of a pull request, want 1", len(posts))
	}
	if want := "basic " + r.fj.BotUser; posts[0].Auth != want {
		t.Errorf("auth = %q, want %q", posts[0].Auth, want)
	}
	var got map[string]string
	if err := json.Unmarshal(posts[0].Body, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"head":  r.fork[:strings.Index(r.fork, "/")] + ":github/sync-" + short(moved),
		"base":  "main",
		"title": "Sync from GitHub " + short(moved),
		"body":  "GitHub's default branch of acme/app at " + moved + ", brought back for sebastian.",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}

func TestGitHubSyncGitRequestsCarryTheBasicLoginOfTheirHost(t *testing.T) {
	r := newExportRig(t)
	r.shareHistory()
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.gh.Commit(exportRemote, "main", "on GitHub", map[string]string{"NOTES": "n"})
	before := len(r.fj.Requests())
	if _, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian"); err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, q := range gitRequests(r.gh.Requests()) {
		if strings.HasSuffix(q, " basic u") {
			seen = true
		} else if !strings.HasSuffix(q, "info/refs ") {
			t.Errorf("GitHub git request %q, want the mirror's login u", q)
		}
	}
	if !seen {
		t.Error("no authenticated git request reached GitHub")
	}
	var push, fetch bool
	for _, q := range gitRequests(r.fj.Requests()[before:]) {
		switch {
		case strings.Contains(q, "/"+r.fork+".git/git-receive-pack"):
			push = true
			if !strings.HasSuffix(q, " basic "+r.fj.BotUser) {
				t.Errorf("push to the fork %q, want the bot's login", q)
			}
		case strings.Contains(q, "/"+exportRepo+".git/") && strings.Contains(q, "upload-pack"):
			fetch = true
			if !strings.HasSuffix(q, " basic "+projectsUser) {
				t.Errorf("fetch of the project %q, want the projects user's login", q)
			}
		}
	}
	if !push || !fetch {
		t.Errorf("push %v, fetch %v: the sync's git requests were not seen", push, fetch)
	}
}

func TestExportSyncBranchCleanupKeepsTheOnesOfAForkAndRunsOncePerFiveMinutes(t *testing.T) {
	r := newExportRig(t)
	if err := r.f.EnsureFork(context.Background(), kernel.Repo{Owner: "demo-app", Name: "demo-app"}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"github/sync-aaaaaaa", "github/sync-bbbbbbb"} {
		r.fj.SetBranch(r.fork, b, r.sha)
	}
	r.fj.Commit(r.fork, "github/sync-bbbbbbb", "sync", map[string]string{"s": "1"})
	r.fj.AddRepo("someone/demo-app", map[string]string{"a": "1"})
	r.fj.Commit("someone/demo-app", "github/sync-aaaaaaa", "theirs", map[string]string{"b": "2"})
	r.fj.AddPull(exportRepo, "someone/demo-app", "github/sync-aaaaaaa", "main", "someone", "From another fork")
	r.fj.AddPull(exportRepo, r.fork, "github/sync-bbbbbbb", "main", r.fj.BotUser, "Sync from GitHub bbbbbbb")
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.start()
	eventually(t, "the branch whose pull request is another owner's goes", func() bool { return r.fj.Branch(r.fork, "github/sync-aaaaaaa") == "" })
	if r.fj.Branch(r.fork, "github/sync-bbbbbbb") == "" {
		t.Error("the branch of the bot's own open pull request was deleted")
	}

	r.fj.SetBranch(r.fork, "github/sync-ccccccc", r.sha)
	passes := r.pushMirrorReads()
	eventually(t, "two more passes run", func() bool { return r.pushMirrorReads() >= passes+2 })
	if r.fj.Branch(r.fork, "github/sync-ccccccc") == "" {
		t.Error("a sync branch added after the cleanup was deleted inside the five minutes")
	}
}
