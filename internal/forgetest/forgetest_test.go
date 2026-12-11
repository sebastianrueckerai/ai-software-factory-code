package forgetest_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// call sends one API request as the bot and answers the status and body.
func call(t *testing.T, f *forgetest.Forgejo, method, path string, payload any) (int, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, f.URL+path, body)
	req.SetBasicAuth(f.BotUser, f.BotPassword)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func shas(t *testing.T, body []byte) []string {
	t.Helper()
	var cs []struct{ SHA string }
	if err := json.Unmarshal(body, &cs); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	var out []string
	for _, c := range cs {
		out = append(out, c.SHA)
	}
	return out
}

// Forgejo 17's commit list: sha and not bound the range, path keeps the
// commits that touch it, and a path no commit of the range touched answers
// 404 {"message":"FileCommitsCount"} rather than an empty list. The
// factory's commit reads were measured against a Forgejo 17.0.1 container
// with these answers.
func TestTheCommitListAnswersAsForgejo17(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/r", map[string]string{"README.md": "r\n"})
	f.Grant("sf/r", f.BotUser, "write")
	start := f.Branch("sf/r", "main")
	a := f.Commit("sf/r", "main", "add a.go", map[string]string{"a.go": "a\n"})
	b := f.Commit("sf/r", "main", "add b.go", map[string]string{"b.go": "b\n"})
	q := func(v url.Values) string { return "/api/v1/repos/sf/r/commits?" + v.Encode() }

	if code, body := call(t, f, http.MethodGet, q(url.Values{"sha": {b}, "not": {start}}), nil); code != 200 || fmt.Sprint(shas(t, body)) != fmt.Sprint([]string{b, a}) {
		t.Fatalf("range = %d %s, want 200 [b a]", code, body)
	}
	if code, body := call(t, f, http.MethodGet, q(url.Values{"sha": {b}, "not": {start}, "path": {"a.go"}}), nil); code != 200 || fmt.Sprint(shas(t, body)) != fmt.Sprint([]string{a}) {
		t.Fatalf("path a.go = %d %s, want 200 [a]", code, body)
	}
	if code, body := call(t, f, http.MethodGet, q(url.Values{"sha": {b}, "not": {start}, "path": {"never.go"}}), nil); code != 404 || !strings.Contains(string(body), `"message":"FileCommitsCount"`) {
		t.Fatalf("untouched path = %d %s, want 404 FileCommitsCount", code, body)
	}
	if code, body := call(t, f, http.MethodGet, q(url.Values{"sha": {b}, "limit": {"1"}, "page": {"2"}}), nil); code != 200 || fmt.Sprint(shas(t, body)) != fmt.Sprint([]string{a}) {
		t.Fatalf("page 2 of 1 = %d %s, want 200 [a]", code, body)
	}
}

// A list page holds at most MAX_RESPONSE_ITEMS (50) items whatever limit
// asks, and a page past the end is an empty list.
func TestAListPageIsCappedAndAPagePastTheEndIsEmpty(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/r", map[string]string{"README.md": "r\n"})
	f.Grant("sf/r", f.BotUser, "write")
	for i := range 60 {
		f.AddIssue("sf/r", f.BotUser, fmt.Sprintf("issue %d", i), "")
	}
	count := func(path string) int {
		code, body := call(t, f, http.MethodGet, path, nil)
		var items []any
		if code != 200 || json.Unmarshal(body, &items) != nil {
			t.Fatalf("%s = %d %s", path, code, body)
		}
		return len(items)
	}
	if n := count("/api/v1/repos/sf/r/issues?state=open&type=issues&limit=100&page=1"); n != 50 {
		t.Fatalf("limit 100 gave %d items, want 50", n)
	}
	if n := count("/api/v1/repos/sf/r/issues?state=open&type=issues&limit=50&page=2"); n != 10 {
		t.Fatalf("page 2 gave %d items, want 10", n)
	}
	if n := count("/api/v1/repos/sf/r/issues?state=open&type=issues&limit=50&page=3"); n != 0 {
		t.Fatalf("page 3 gave %d items, want 0", n)
	}
}

// Forgejo refuses an empty comment body with 422 "[Body]: Required" and
// takes a blank one; a PATCH on a closed issue answers 201 and applies, as
// a Forgejo 17 container answered them.
func TestIssueWritesAnswerAsForgejo17(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/r", map[string]string{"README.md": "r\n"})
	f.Grant("sf/r", f.BotUser, "write")
	f.AddIssue("sf/r", f.BotUser, "first", "body")
	if code, body := call(t, f, http.MethodPost, "/api/v1/repos/sf/r/issues/1/comments", map[string]string{"body": ""}); code != 422 || !strings.Contains(string(body), `"message":"[Body]: Required"`) {
		t.Fatalf("empty comment = %d %s, want 422 [Body]: Required", code, body)
	}
	for _, blank := range []string{" ", "\n"} {
		if code, body := call(t, f, http.MethodPost, "/api/v1/repos/sf/r/issues/1/comments", map[string]string{"body": blank}); code != 201 {
			t.Fatalf("comment %q = %d %s, want 201", blank, code, body)
		}
	}
	if code, _ := call(t, f, http.MethodPatch, "/api/v1/repos/sf/r/issues/1", map[string]string{"state": "closed"}); code != 201 {
		t.Fatalf("close = %d, want 201", code)
	}
	if code, _ := call(t, f, http.MethodPatch, "/api/v1/repos/sf/r/issues/1", map[string]string{"title": "second", "body": "edited"}); code != 201 {
		t.Fatalf("edit of the closed issue = %d, want 201", code)
	}
	if is := f.Issue("sf/r", 1); is.State != "closed" || is.Title != "second" || is.Body != "edited" {
		t.Fatalf("issue = %+v, want closed, second, edited", is)
	}
}

// FailTimes fails the first requests it matches, and the fake answers the
// later ones.
func TestFailTimesFailsTheFirstRequestsOnly(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/r", map[string]string{"README.md": "r\n"})
	f.Grant("sf/r", f.BotUser, "write")
	f.AddIssue("sf/r", f.BotUser, "first", "body")
	f.FailTimes("POST /api/v1/repos/sf/r/issues/1/comments", 2, http.StatusInternalServerError, `{"message":"blip"}`)
	for i, want := range []int{500, 500, 201} {
		if code, body := call(t, f, http.MethodPost, "/api/v1/repos/sf/r/issues/1/comments", map[string]string{"body": "c"}); code != want {
			t.Fatalf("comment %d = %d %s, want %d", i+1, code, body, want)
		}
	}
	if is := f.Issue("sf/r", 1); len(is.Comments) != 1 || is.Comments[0].Body != "c" {
		t.Fatalf("comments = %+v, want the third request's alone", is.Comments)
	}
}

// The contents API commits several created files as one commit, and into
// an empty repository it makes main.
func TestTheContentsAPIMakesMainInAnEmptyRepository(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/empty", nil)
	f.Grant("sf/empty", f.BotUser, "write")
	files := []map[string]string{
		{"operation": "create", "path": "deploy/base/kustomization.yaml", "content": base64.StdEncoding.EncodeToString([]byte("resources: []\n"))},
		{"operation": "create", "path": ".forgejo/workflows/pr.yml", "content": base64.StdEncoding.EncodeToString([]byte("name: pr\n"))},
	}
	code, body := call(t, f, http.MethodPost, "/api/v1/repos/sf/empty/contents", map[string]any{"branch": "main", "message": "Seed", "files": files})
	var res struct{ Commit struct{ SHA string } }
	if code != 201 || json.Unmarshal(body, &res) != nil || res.Commit.SHA != f.Branch("sf/empty", "main") {
		t.Fatalf("contents = %d %s, want 201 with main's new head", code, body)
	}
	if got := f.Parents("sf/empty", res.Commit.SHA); len(got) != 0 {
		t.Fatalf("parents = %v, want none", got)
	}
	if got, _ := f.File("sf/empty", "main", ".forgejo/workflows/pr.yml"); got != "name: pr\n" {
		t.Fatalf("pr.yml = %q", got)
	}
}

// A merge names the head it merges: a head that moved since is refused
// with 409, and the merge commit has the base and the head as parents.
func TestAMergeAtAStaleHeadIsRefused(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/r", map[string]string{"README.md": "r\n"})
	f.Grant("sf/r", f.BotUser, "write")
	old := f.Commit("sf/r", "feature", "one", map[string]string{"a.go": "a\n"})
	f.AddPull("sf/r", "", "feature", "main", f.BotUser, "Feature")
	head := f.Commit("sf/r", "feature", "two", map[string]string{"a.go": "b\n"})
	if code, body := call(t, f, http.MethodPost, "/api/v1/repos/sf/r/pulls/1/merge", map[string]string{"Do": "merge", "head_commit_id": old}); code != 409 {
		t.Fatalf("merge at the old head = %d %s, want 409", code, body)
	}
	base := f.Branch("sf/r", "main")
	if code, body := call(t, f, http.MethodPost, "/api/v1/repos/sf/r/pulls/1/merge", map[string]string{"Do": "merge", "head_commit_id": head}); code != 200 {
		t.Fatalf("merge = %d %s, want 200", code, body)
	}
	if got := f.Parents("sf/r", f.Branch("sf/r", "main")); fmt.Sprint(got) != fmt.Sprint([]string{base, head}) {
		t.Fatalf("merge parents = %v, want [%s %s]", got, base, head)
	}
}

// A wrong password and an unknown token are refused with 401.
func TestAWrongCredentialIsRefused(t *testing.T) {
	f := forgetest.New(t)
	for name, auth := range map[string]func(*http.Request){
		"password": func(r *http.Request) { r.SetBasicAuth(f.BotUser, "wrong") },
		"token":    func(r *http.Request) { r.Header.Set("Authorization", "token unknown") },
	} {
		req, _ := http.NewRequest(http.MethodGet, f.URL+"/api/v1/users/"+f.BotUser+"/tokens", nil)
		auth(req)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf("%s: status %d, want 401", name, res.StatusCode)
		}
	}
}

// A clone over HTTP needs a user that may read the repository, and a push
// one that may write it; the pushed branch moves the open pull request.
func TestGitOverHTTPChecksTheUserAndMovesThePullRequest(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/r", map[string]string{"README.md": "r\n"})
	f.Grant("sf/r", f.BotUser, "write")
	f.Commit("sf/r", "feature", "one", map[string]string{"a.go": "a\n"})
	f.AddPull("sf/r", "", "feature", "main", f.BotUser, "Feature")
	dir := t.TempDir()
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		return nil
	}
	u, _ := url.Parse(f.GitURL("sf/r"))
	if err := git("clone", "-q", u.String(), "anon"); err == nil {
		t.Fatal("an anonymous clone of a private repository worked")
	}
	u.User = url.UserPassword(f.BotUser, f.BotPassword)
	if err := git("clone", "-q", "-b", "feature", u.String(), "w"); err != nil {
		t.Fatal(err)
	}
	dir += "/w"
	if err := git("commit", "-q", "--allow-empty", "-m", "two"); err != nil {
		t.Fatal(err)
	}
	if err := git("push", "-q", "origin", "feature"); err != nil {
		t.Fatal(err)
	}
	head := f.Branch("sf/r", "feature")
	if got := f.Issue("sf/r", 1).Pull.HeadSHA; got != head {
		t.Fatalf("pull request head = %s, want the pushed %s", got, head)
	}
}

// GitHub answers a bad token with 401 {"message":"Bad credentials"}
// (docs.github.com, REST API, "Troubleshooting").
func TestGitHubRefusesABadTokenAsGitHubDoes(t *testing.T) {
	g := forgetest.NewGitHub(t)
	g.AddRepo("acme/app", map[string]string{"go.mod": "module app\n"})
	req, _ := http.NewRequest(http.MethodGet, g.URL+"/repos/acme/app", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 401 || !strings.Contains(string(b), `"message":"Bad credentials"`) {
		t.Fatalf("status %d %s, want 401 Bad credentials", res.StatusCode, b)
	}
}

// A dependency is added with 201, listed with its state, refused a second
// time with 409 and removed with 200.
func TestIssueDependenciesAreAddedListedAndRemoved(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo("sf/r", map[string]string{"README.md": "r\n"})
	f.Grant("sf/r", f.BotUser, "write")
	f.AddIssue("sf/r", f.BotUser, "card", "body")
	f.AddIssue("sf/r", f.BotUser, "foundation", "body")
	dep := map[string]any{"owner": "sf", "repo": "r", "index": 2}
	const path = "/api/v1/repos/sf/r/issues/1/dependencies"
	for i, want := range []int{201, 409} {
		if code, body := call(t, f, http.MethodPost, path, dep); code != want {
			t.Fatalf("add %d = %d %s, want %d", i+1, code, body, want)
		}
	}
	f.Close("sf/r", 2, f.BotUser)
	code, body := call(t, f, http.MethodGet, path, nil)
	var got []struct {
		Number     int64
		State      string
		Repository struct{ Owner, Name string }
	}
	if code != 200 || json.Unmarshal(body, &got) != nil || len(got) != 1 || got[0].Number != 2 || got[0].State != "closed" || got[0].Repository.Owner != "sf" || got[0].Repository.Name != "r" {
		t.Fatalf("list = %d %s, want issue 2 closed in sf/r", code, body)
	}
	if code, body := call(t, f, http.MethodDelete, path, dep); code != 200 {
		t.Fatalf("remove = %d %s, want 200", code, body)
	}
	if is := f.Issue("sf/r", 1); len(is.DependsOn) != 0 {
		t.Fatalf("dependencies = %+v, want none", is.DependsOn)
	}
}
