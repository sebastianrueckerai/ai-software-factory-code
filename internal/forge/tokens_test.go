package forge_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// tokensForge is a fake with the repositories sf/a and sf/b, the bot
// writing both.
func tokensForge(t *testing.T) (*forgetest.Forgejo, *factoryd.Forgejo) {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, "sf/a", map[string]string{"README.md": "a"})
	newRepo(t, f, "sf/b", map[string]string{"README.md": "b"})
	return f, c
}

func tokenNames(f *forgetest.Forgejo) []string {
	var names []string
	for _, tok := range f.Tokens(f.BotUser) {
		names = append(names, tok.Name)
	}
	return names
}

func TestMintTokenIsScopedToItsRepositoriesAndScope(t *testing.T) {
	f, c := tokensForge(t)
	ctx := context.Background()
	tok, err := c.MintToken(ctx, "task-t1", "write:repository", []factoryd.Repo{{Owner: "sf", Name: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	got := f.Tokens(f.BotUser)
	if len(got) != 1 {
		t.Fatalf("tokens of the bot: %+v", got)
	}
	m := got[0]
	if m.ID != tok.ID || m.Secret != tok.Secret || tok.Secret == "" {
		t.Errorf("minted %+v, the fake holds %+v", tok, m)
	}
	if m.Name != "task-t1" || !slices.Equal(m.Scopes, []string{"write:repository"}) || !slices.Equal(m.Repositories, []string{"sf/a"}) {
		t.Errorf("token as made: name %q scopes %v repositories %v", m.Name, m.Scopes, m.Repositories)
	}
	if auth := f.Requests()[0].Auth; auth != "basic factory-agent" {
		t.Errorf("mint authenticated as %q, want the bot's login", auth)
	}

	as := c.As(f.BotUser, tok.Secret)
	if err := as.CreateLabel(ctx, "sf", "a", "from-token", "#112233"); err != nil {
		t.Errorf("the write token labels its own repository: %v", err)
	}
	if _, err := as.ListLabels(ctx, "sf", "b"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("the token reads a repository it is not scoped to: %v", err)
	}
}

func TestMintTokenWithReadScopeCannotWrite(t *testing.T) {
	f, c := tokensForge(t)
	ctx := context.Background()
	tok, err := c.MintToken(ctx, "task-t1-base", "read:repository", []factoryd.Repo{{Owner: "sf", Name: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Tokens(f.BotUser)[0].Scopes; !slices.Equal(got, []string{"read:repository"}) {
		t.Errorf("scopes %v, want exactly read:repository", got)
	}
	as := c.As(f.BotUser, tok.Secret)
	if _, err := as.ListLabels(ctx, "sf", "a"); err != nil {
		t.Errorf("the read token reads: %v", err)
	}
	if err := as.CreateLabel(ctx, "sf", "a", "nope", "#112233"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("the read token writes: %v", err)
	}
}

func TestMintTokenNeedsARepositoryAndCallsNothingWithout(t *testing.T) {
	f, c := tokensForge(t)
	_, err := c.MintToken(context.Background(), "task-t1", "write:repository", nil)
	if err == nil || !strings.Contains(err.Error(), "at least one repository is required") {
		t.Errorf("error %v", err)
	}
	if n := len(f.Requests()); n != 0 {
		t.Errorf("%d requests went out", n)
	}
}

func TestMintTokenRefusals(t *testing.T) {
	f, c := tokensForge(t)
	ctx := context.Background()
	a := []factoryd.Repo{{Owner: "sf", Name: "a"}}
	if _, err := c.MintToken(ctx, "task-t1", "write:repository", a); err != nil {
		t.Fatal(err)
	}
	_, err := c.MintToken(ctx, "task-t1", "write:repository", a)
	if !errors.Is(err, kube.ErrRefused) || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "name has been used already") {
		t.Errorf("a second token of one name: %v", err)
	}
	_, err = c.MintToken(ctx, "task-t2", "write:repository", []factoryd.Repo{{Owner: "sf", Name: "missing"}})
	if !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a token for a repository that does not exist: %v", err)
	}
	if got := tokenNames(f); !slices.Equal(got, []string{"task-t1"}) {
		t.Errorf("tokens left %v", got)
	}
}

func TestMintTokenRefusesAnAnswerWithoutASecret(t *testing.T) {
	a := []factoryd.Repo{{Owner: "sf", Name: "a"}}
	for _, tc := range []struct{ answer, want string }{
		{`{"id":5}`, "response carries no token secret"},
		{`{"sha1":"s"}`, "response carries no token secret"},
		{`{"id":"five"}`, "forgejo mint t"},
	} {
		f, c := tokensForge(t)
		f.Fail("POST /api/v1/users/factory-agent/tokens", http.StatusCreated, tc.answer)
		_, err := c.MintToken(context.Background(), "t", "write:repository", a)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("answer %s: error %v, want it to contain %q", tc.answer, err, tc.want)
		}
	}
}

func TestListTokensReadsEveryPage(t *testing.T) {
	f, c := tokensForge(t)
	f.MaxItems = 2
	ctx := context.Background()
	var want []string
	for i := range 5 {
		name := fmt.Sprintf("t%d", i)
		want = append(want, name)
		if _, err := c.MintToken(ctx, name, "write:repository", []factoryd.Repo{{Owner: "sf", Name: "a"}}); err != nil {
			t.Fatal(err)
		}
	}
	f.Reset()
	refs, err := c.ListTokens(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range refs {
		names = append(names, r.Name)
		if r.ID == 0 {
			t.Errorf("token %q has no id", r.Name)
		}
	}
	if !slices.Equal(names, want) {
		t.Errorf("names %v, want %v", names, want)
	}
	// Five tokens at two a page: pages 1 to 3 hold them, page 4 is empty.
	var pages []string
	for _, r := range f.Requests() {
		if r.Path != "/api/v1/users/factory-agent/tokens" || r.Query.Get("limit") != "50" {
			t.Errorf("request %v", r)
		}
		pages = append(pages, r.Query.Get("page"))
	}
	if !slices.Equal(pages, []string{"1", "2", "3", "4"}) {
		t.Errorf("pages read %v", pages)
	}
}

func TestListTokensFailsOnAnUnreadableAnswer(t *testing.T) {
	for _, tc := range []struct {
		status int
		answer string
		want   string
	}{
		{http.StatusOK, `{"not":"a list"}`, "forgejo GET /api/v1/users/factory-agent/tokens?"},
		{http.StatusInternalServerError, `{"message":"boom"}`, "status 500"},
	} {
		f, c := tokensForge(t)
		f.Fail("GET /api/v1/users/factory-agent/tokens", tc.status, tc.answer)
		if _, err := c.ListTokens(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("answer %d: error %v, want it to contain %q", tc.status, err, tc.want)
		}
	}
}

func TestRevokeTokenDeletesByID(t *testing.T) {
	f, c := tokensForge(t)
	ctx := context.Background()
	a := []factoryd.Repo{{Owner: "sf", Name: "a"}}
	keep, _ := c.MintToken(ctx, "keep", "write:repository", a)
	gone, err := c.MintToken(ctx, "gone", "write:repository", a)
	if err != nil {
		t.Fatal(err)
	}
	f.Reset()
	if err := c.RevokeToken(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("DELETE /api/v1/users/factory-agent/tokens/%d basic factory-agent", gone.ID)
	if calls := f.Calls(); !slices.Equal(calls, []string{want}) {
		t.Errorf("calls %v, want %q", calls, want)
	}
	if got := f.Tokens(f.BotUser); len(got) != 1 || got[0].ID != keep.ID {
		t.Errorf("tokens left %+v, want only %d", got, keep.ID)
	}
	// A token already gone is a revocation done.
	if err := c.RevokeToken(ctx, gone.ID); err != nil {
		t.Errorf("revoking it again: %v", err)
	}
}

func TestRevokeTokenReportsARefusal(t *testing.T) {
	f, c := tokensForge(t)
	f.Fail("DELETE /api/v1/users/factory-agent/tokens/1", http.StatusForbidden, `{"message":"no"}`)
	err := c.RevokeToken(context.Background(), 1)
	if !errors.Is(err, kube.ErrRefused) || !strings.Contains(err.Error(), "status 403") {
		t.Errorf("error %v", err)
	}
}

func TestRevokeTokenNamedRevokesEveryTokenOfTheName(t *testing.T) {
	f, c := tokensForge(t)
	ctx := context.Background()
	a := []factoryd.Repo{{Owner: "sf", Name: "a"}}
	t1, _ := c.MintToken(ctx, "task-1", "write:repository", a)
	t2, _ := c.MintToken(ctx, "task-2", "write:repository", a)
	t3, err := c.MintToken(ctx, "other", "write:repository", a)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RevokeTokenNamed(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	if got := tokenNames(f); !slices.Equal(got, []string{"task-1", "task-2"}) {
		t.Errorf("tokens left %v", got)
	}
	f.Reset()
	if err := c.RevokeTokenNamed(ctx, "nobody"); err != nil {
		t.Fatal(err)
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Errorf("a name no token carries changed something: %v", calls)
	}

	// Forgejo keeps names unique, but the loop does not rely on that.
	f.Handle("GET /api/v1/users/factory-agent/tokens", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") != "1" {
			_, _ = w.Write([]byte("[]"))
			return
		}
		fmt.Fprintf(w, `[{"id":%d,"name":"dup"},{"id":%d,"name":"dup"},{"id":%d,"name":"keep"}]`, t1.ID, t2.ID, t3.ID)
	})
	f.Reset()
	if err := c.RevokeTokenNamed(ctx, "dup"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		fmt.Sprintf("DELETE /api/v1/users/factory-agent/tokens/%d basic factory-agent", t1.ID),
		fmt.Sprintf("DELETE /api/v1/users/factory-agent/tokens/%d basic factory-agent", t2.ID),
	}
	if calls := f.Calls(); !slices.Equal(calls, want) {
		t.Errorf("calls %v, want %v", calls, want)
	}
	if got := f.Tokens(f.BotUser); len(got) != 0 {
		t.Errorf("tokens left %+v", got)
	}
}

func TestRevokeTokenNamedReportsWhatFailed(t *testing.T) {
	f, c := tokensForge(t)
	ctx := context.Background()
	tok, err := c.MintToken(ctx, "task-1", "write:repository", []factoryd.Repo{{Owner: "sf", Name: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	f.Fail("DELETE /api/v1/users/factory-agent/tokens/{id}", http.StatusForbidden, `{"message":"no"}`)
	if err := c.RevokeTokenNamed(ctx, "task-1"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a refused delete: %v", err)
	}
	f.Fail("GET /api/v1/users/factory-agent/tokens", http.StatusInternalServerError, `{"message":"boom"}`)
	if err := c.RevokeTokenNamed(ctx, "task-1"); err == nil || !strings.HasPrefix(err.Error(), "list tokens: ") {
		t.Errorf("an unreadable list: %v", err)
	}
	if got := f.Tokens(f.BotUser); len(got) != 1 || got[0].ID != tok.ID {
		t.Errorf("tokens %+v", got)
	}
}

func TestRepoStringIsOwnerSlashName(t *testing.T) {
	if got := (factoryd.Repo{Owner: "sf", Name: "r"}).String(); got != "sf/r" {
		t.Errorf("String = %q", got)
	}
}
