package forge_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// tokensForge is a fake with the repositories sf/a and sf/b, the bot
// writing both.
func tokensForge(t *testing.T) (*forgetest.Forgejo, *forge.Forgejo) {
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
	tok, err := c.MintToken(ctx, "task-t1", "write:repository", []kernel.Repo{{Owner: "sf", Name: "a"}})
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

func TestRevokeTokenNamedRevokesEveryTokenOfTheName(t *testing.T) {
	f, c := tokensForge(t)
	ctx := context.Background()
	a := []kernel.Repo{{Owner: "sf", Name: "a"}}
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
