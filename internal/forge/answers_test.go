package forge_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

func TestANonSuccessStatusOtherThanTheWantedIsAnError(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/sf/r", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"default_branch":"main"}`))
	})
	if _, err := c.RepoDefaultBranch(t.Context(), "sf", "r"); err == nil || !strings.Contains(err.Error(), "status 202") {
		t.Errorf("a 202 where 200 is wanted: %v", err)
	}
}

func TestAnAnswerPastItsReadLimit(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/sf/big", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"default_branch":"` + strings.Repeat("a", 1<<20) + `"}`))
	})
	_, err := c.RepoDefaultBranch(t.Context(), "sf", "big")
	if !errors.Is(err, factoryd.ErrAnswerTooLong) || !strings.HasSuffix(err.Error(), ": the answer is longer than its read limit of 1048576 bytes") {
		t.Errorf("err = %v", err)
	}
	f.Handle("GET /api/v1/repos/sf/exact", func(w http.ResponseWriter, _ *http.Request) {
		body := `{"default_branch":"x","pad":"` + strings.Repeat("a", 1<<20) + `"}`
		_, _ = w.Write([]byte(body[:1<<20-3] + `"}`))
	})
	if _, err := c.RepoDefaultBranch(t.Context(), "sf", "exact"); err != nil {
		t.Errorf("an answer of exactly the limit: %v", err)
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
	_, err = c.DefaultHead(t.Context(), "secret-token-value", factoryd.Repo{Owner: "sf", Name: "t"})
	if err == nil || strings.Contains(err.Error(), "secret-token-value") {
		t.Errorf("a token: %v", err)
	}
}

// RepoWriters reads the org's teams with the CI org token; a 401 that
// echoes the token reaches the caller without it.
func TestErrorsMaskTheOrgTokenARequestCarried(t *testing.T) {
	const token = "org-secret-tok-1234"
	f, c := newForge(t)
	c.CIOrgToken = token
	f.Handle("GET /api/v1/orgs/sf/teams", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"message":"bad credential %s"}`, strings.TrimPrefix(r.Header.Get("Authorization"), "token "))
	})
	_, err := c.RepoWriters(t.Context(), factoryd.Repo{Owner: "sf", Name: "r"}, "registrar")
	if err == nil || !strings.Contains(err.Error(), "status 401") || !strings.Contains(err.Error(), "bad credential [redacted]") || strings.Contains(err.Error(), token) {
		t.Errorf("org token: %v, want the 401 with the token masked", err)
	}
}

func TestACallToAHostThatIsDownFailsWithoutAStatus(t *testing.T) {
	f, c := newForge(t)
	bad := *c
	bad.BaseURL = "http://127.0.0.1:1"
	_, err := bad.RepoDefaultBranch(t.Context(), "sf", "r")
	if err == nil || errors.Is(err, kube.ErrRefused) || errors.Is(err, kernel.ErrNotFound) || !strings.Contains(err.Error(), "forgejo GET /api/v1/repos/sf/r") {
		t.Errorf("err = %v", err)
	}
	_ = f
}
