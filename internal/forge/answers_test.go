package forge_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// The status of an answer decides what a caller may do with the error: a 404
// is ErrNotFound, a 4xx that retrying cannot mend is ErrRefused, a 403, 410
// and 422 refusal each with its own kind, and the rest are plain failures a
// retry may mend.
func TestAnAnswersStatusDecidesItsError(t *testing.T) {
	for _, tc := range []struct {
		code                         int
		refused, notFound, forbidden bool
		kind                         string
	}{
		{400, true, false, false, ""},
		{401, true, false, false, ""},
		{403, true, false, true, "forbidden"},
		{404, false, true, false, ""},
		{405, true, false, false, ""},
		{408, false, false, false, ""},
		{409, false, false, false, ""},
		{410, true, false, false, "gone"},
		{422, true, false, false, "unprocessable"},
		{429, false, false, false, ""},
		{500, false, false, false, ""},
		{502, false, false, false, ""},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			f, c := newForge(t)
			f.Fail("GET /api/v1/repos/sf/r", tc.code, `{"message":"no thanks"}`)
			_, err := c.RepoDefaultBranch(t.Context(), "sf", "r")
			if err == nil {
				t.Fatal("no error")
			}
			if got := errors.Is(err, kube.ErrRefused); got != tc.refused {
				t.Errorf("ErrRefused = %v, want %v: %v", got, tc.refused, err)
			}
			if got := errors.Is(err, kernel.ErrNotFound); got != tc.notFound {
				t.Errorf("ErrNotFound = %v, want %v: %v", got, tc.notFound, err)
			}
			if tc.refused && !strings.Contains(err.Error(), "no thanks") {
				t.Errorf("the refusal does not carry the answer's message: %v", err)
			}
			if !tc.notFound && !strings.Contains(err.Error(), fmt.Sprintf("status %d", tc.code)) && !tc.refused {
				t.Errorf("a plain failure does not name its status: %v", err)
			}
			if tc.forbidden != strings.Contains(err.Error(), "(forbidden)") || (tc.kind != "" && !strings.Contains(err.Error(), "("+tc.kind+")")) {
				t.Errorf("kind: %v, want %q", err, tc.kind)
			}
		})
	}
}

func TestAnAnswerPastItsReadLimit(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/sf/big", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"default_branch":"` + strings.Repeat("a", 1<<20) + `"}`))
	})
	_, err := c.RepoDefaultBranch(t.Context(), "sf", "big")
	if !errors.Is(err, forge.ErrAnswerTooLong) {
		t.Errorf("err = %v", err)
	}
}

// A plan's issue holds a comment of the whole plan for each revision:
// six comments of 200 KiB pass the 1 MiB of any other answer and are read.
func TestAnIssuesCommentsPastOneMebibyteAreRead(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/sf/r/issues/12/comments", func(w http.ResponseWriter, _ *http.Request) {
		one := `{"id":1,"body":"` + strings.Repeat("a", 200<<10) + `","user":{"login":"factory-agent"}}`
		_, _ = w.Write([]byte("[" + strings.Join([]string{one, one, one, one, one, one}, ",") + "]"))
	})
	got, err := c.ListIssueComments(t.Context(), "sf", "r", 12)
	if err != nil || len(got) != 6 || len(got[5].Body) != 200<<10 || got[5].Author != "factory-agent" {
		t.Fatalf("ListIssueComments = %d comments, err %v", len(got), err)
	}
}

// ChangedBetween asks Forgejo 17 for one commit of a path, which answers
// 404 FileCommitsCount where an empty list would be expected, and only
// that message makes the 404 the verdict "no commit touched it".
func TestAFileCommitsCountNotFoundIsNoCommitsNotAMissingRepository(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	main := f.Branch("sf/r", "main")
	f.Handle("GET /api/v1/repos/sf/gone/commits", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"The target couldn't be found."}`))
	})
	if changed, err := c.ChangedBetween(t.Context(), "sf", "r", main, main, "a"); err != nil || changed {
		t.Errorf("a range with no commit: %v, %v; want false", changed, err)
	}
	if _, err := c.ChangedBetween(t.Context(), "sf", "gone", main, main, "a"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("another 404: %v, want ErrNotFound", err)
	}
}

func TestErrorsMaskTheCredentialTheRequestCarried(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/sf/r", func(w http.ResponseWriter, r *http.Request) {
		_, pass, _ := r.BasicAuth()
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"message":"bad credential %s"}`, pass)
	})
	f.AddUser(f.BotUser, "long-bot-password")
	c.BotPassword = "long-bot-password"
	_, err := c.RepoDefaultBranch(t.Context(), "sf", "r")
	if err == nil || !strings.Contains(err.Error(), "bad credential [redacted]") || strings.Contains(err.Error(), "long-bot-password") {
		t.Errorf("basic auth: %v", err)
	}
	f.Handle("GET /api/v1/repos/sf/t", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, "the header was %s", r.Header.Get("Authorization"))
	})
	f.AddToken("secret-token-value", f.BotUser)
	_, err = c.DefaultHead(t.Context(), "secret-token-value", kernel.Repo{Owner: "sf", Name: "t"})
	if err == nil || strings.Contains(err.Error(), "secret-token-value") {
		t.Errorf("a token: %v", err)
	}
}
