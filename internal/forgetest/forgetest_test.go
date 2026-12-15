package forgetest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
