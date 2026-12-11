package forgetest_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

func adminJSON(t *testing.T, f *forgetest.Forgejo, method, path string, payload any) (int, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, f.URL+path, body)
	req.SetBasicAuth(f.AdminUser, f.AdminPassword)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func migrateBody(token string) map[string]any {
	return map[string]any{"clone_addr": "https://github.com/acme/app.git", "auth_token": token, "repo_owner": "demo-app", "repo_name": "demo-app",
		"service": "github", "private": true}
}

// A site admin's migrate copies every branch of the GitHub repository and
// takes its default branch; a token GitHub does not know leaves the empty
// repository and carries the address with the token in the error, as Forgejo's
// does. The bot may not migrate.
func TestMigrateCopiesFromGitHubForASiteAdminOnly(t *testing.T) {
	g := forgetest.NewGitHub(t)
	g.AddToken("ghp_ok", "acme")
	g.AddRepoOn("acme/app", "master", map[string]string{"go.mod": "module app\n"})
	g.SetBranch("acme/app", "dev", g.Branch("acme/app", "master"))
	f := forgetest.New(t)
	f.AddOrg("demo-app", f.AdminUser)
	f.MigrateFrom(g)

	if code, _ := call(t, f, http.MethodPost, "/api/v1/repos/migrate", migrateBody("ghp_ok")); code != http.StatusForbidden {
		t.Fatalf("the bot's migrate: %d, want 403", code)
	}
	if code, body := adminJSON(t, f, http.MethodPost, "/api/v1/repos/migrate", migrateBody("ghp_bad")); code != http.StatusInternalServerError ||
		!strings.Contains(string(body), "clone: https://oauth2:ghp_bad@github.com/acme/app.git: authentication failed") {
		t.Fatalf("a bad token: %d %s", code, body)
	}
	var repo struct {
		Empty         bool      `json:"empty"`
		DefaultBranch string    `json:"default_branch"`
		CreatedAt     time.Time `json:"created_at"`
	}
	read := func() int {
		code, body := adminJSON(t, f, http.MethodGet, "/api/v1/repos/demo-app/demo-app", nil)
		if code == http.StatusOK {
			if err := json.Unmarshal(body, &repo); err != nil {
				t.Fatal(err)
			}
		}
		return code
	}
	if read() != http.StatusOK || !repo.Empty || repo.CreatedAt.IsZero() || time.Since(repo.CreatedAt) > time.Minute {
		t.Fatalf("after the refused migrate: %+v", repo)
	}
	if code, _ := adminJSON(t, f, http.MethodDelete, "/api/v1/repos/demo-app/demo-app", nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if read() != http.StatusNotFound {
		t.Fatal("the deleted repository still reads")
	}
	if code, body := adminJSON(t, f, http.MethodPost, "/api/v1/repos/migrate", migrateBody("ghp_ok")); code != http.StatusCreated {
		t.Fatalf("migrate: %d %s", code, body)
	}
	if read() != http.StatusOK || repo.Empty || repo.DefaultBranch != "master" {
		t.Fatalf("after the migrate: %+v", repo)
	}
	if got := f.Branches("demo-app/demo-app"); !slices.Equal(got, []string{"dev", "master"}) {
		t.Errorf("branches %v, want dev and master", got)
	}
	if got, ok := f.File("demo-app/demo-app", "master", "go.mod"); !ok || got != "module app\n" {
		t.Errorf("go.mod = %q, %v", got, ok)
	}
}

// A private repository is hidden from the bot, so its delete is a 404 that
// keeps it; the site admin deletes it, and its git data goes.
func TestASiteAdminDeletesARepositoryTheBotCannotSee(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("acme/app", map[string]string{"a": "b\n"})
	if code, _ := call(t, f, http.MethodDelete, "/api/v1/repos/acme/app", nil); code != http.StatusNotFound || f.Repo("acme/app") == nil {
		t.Fatalf("the bot's delete: %d, repository kept %v", code, f.Repo("acme/app") != nil)
	}
	if code, _ := adminJSON(t, f, http.MethodDelete, "/api/v1/repos/acme/app", nil); code != http.StatusNoContent || f.Repo("acme/app") != nil {
		t.Fatalf("the admin's delete: %d", code)
	}
	if code, _ := adminJSON(t, f, http.MethodDelete, "/api/v1/repos/acme/app", nil); code != http.StatusNotFound {
		t.Fatalf("a second delete: %d, want 404", code)
	}
}

// Before runs for the nth matching request, before the fake serves it and
// outside its lock, so it may wait or change the fake.
func TestBeforeRunsForEachMatchingRequestOutsideTheLock(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("acme/app", nil)
	var mu sync.Mutex
	var seen []int
	f.Before("GET /api/v1/repos/acme/app", func(n int) {
		mu.Lock()
		seen = append(seen, n)
		mu.Unlock()
		if n == 2 {
			f.Commit("acme/app", "main", "second read", map[string]string{"x": "y\n"})
		}
	})
	empty := func() bool {
		_, body := adminJSON(t, f, http.MethodGet, "/api/v1/repos/acme/app", nil)
		var r struct{ Empty bool }
		_ = json.Unmarshal(body, &r)
		return r.Empty
	}
	if !empty() || empty() {
		t.Fatal("the commit made at the second read: want the first read empty and the second not")
	}
	adminJSON(t, f, http.MethodGet, "/api/v1/repos/acme/other", nil)
	if !slices.Equal(seen, []int{1, 2}) {
		t.Errorf("hook ran for %v, want the two reads of acme/app", seen)
	}
}

// GitHub's commits answer the head of the default branch, 409 "Git
// Repository is empty." for a repository with no commit, and 401 for a
// token it does not know.
func TestGitHubCommitsOfAnEmptyRepositoryAre409(t *testing.T) {
	g := forgetest.NewGitHub(t)
	g.AddToken("ghp_ok", "acme")
	g.AddRepo("acme/full", map[string]string{"a": "b\n"})
	g.AddRepo("acme/empty", nil)
	get := func(path, token string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, g.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	head := g.Branch("acme/full", "main")
	if code, body := get("/repos/acme/full/commits?per_page=1", "ghp_ok"); code != 200 || !strings.Contains(body, `"sha":"`+head+`"`) {
		t.Errorf("full: %d %s, want 200 with %s", code, body, head)
	}
	if code, body := get("/repos/acme/empty/commits?per_page=1", "ghp_ok"); code != 409 || !strings.Contains(body, "Git Repository is empty.") {
		t.Errorf("empty: %d %s", code, body)
	}
	if code, _ := get("/repos/acme/full/commits?per_page=1", "nope"); code != 401 {
		t.Errorf("unknown token: %d, want 401", code)
	}
	if code, _ := get("/repos/acme/none/commits", "ghp_ok"); code != 404 {
		t.Errorf("unknown repository: %d, want 404", code)
	}
}
