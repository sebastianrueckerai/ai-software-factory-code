package forge_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

func short(sha string) string { return sha[:7] }

func TestGitHubSyncKeepsTheTokenOutOfItsFailure(t *testing.T) {
	r := newExportRig(t)
	r.put(factoryd.Mirror{Remote: exportRemote, State: "created"})
	r.reg.GitHub.API = "http://" + exportToken + ".invalid:1"
	_, err := r.reg.GitHubSync(context.Background(), exportProject, "sebastian")
	if err == nil {
		t.Fatal("GitHubSync succeeded with no GitHub")
	}
	if strings.Contains(err.Error(), exportToken) {
		t.Errorf("error = %q leaks the token", err)
	}
	if res := r.mirror().SyncResult; !strings.HasPrefix(res, "failed: ") || strings.Contains(res, exportToken) {
		t.Errorf("stored result = %q", res)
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
