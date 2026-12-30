package chain_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
)

// ownTokens are the names and scopes of user's tokens, sorted.
func (r *ciRig) ownTokens(user string) []string {
	var out []string
	for _, t := range r.fj.Tokens(user) {
		out = append(out, t.Name+": "+strings.Join(t.Scopes, ",")+" on "+strings.Join(t.Repositories, ","))
	}
	slices.Sort(out)
	return out
}

// mints are the scopes of the tokens made for user so far, in order.
func (r *ciRig) mints(user string) []string {
	var out []string
	for _, req := range r.fj.Requests() {
		if req.Method == http.MethodPost && strings.HasPrefix(req.Path, "/api/v1/users/"+user+"/tokens") {
			var b struct{ Scopes []string }
			_ = json.Unmarshal(req.Body, &b)
			out = append(out, strings.Join(b.Scopes, ","))
		}
	}
	return out
}

var readsOnly = []string{"ci-read sf/code: read:repository on sf/code", "ci-read sf/infra: read:repository on sf/infra"}

// The spawner holds one token for each repository, which reads that repository
// alone. A token that writes lives for one registration. None outlives the
// spawner, and a start revokes what a crash left.
func TestTheSpawnerHoldsNoTokenThatWrites(t *testing.T) {
	r := newCIRig(t)
	admin := forge.AdminAuth{User: r.fj.AdminUser, Password: r.fj.AdminPassword}
	if _, err := r.forgejo.AdminMintToken(context.Background(), admin, "factory-ci", "ci-write sf/gone", []string{"write:repository"}, nil); err != nil {
		t.Fatal(err)
	}
	r.run(func() {
		if got := r.ownTokens("factory-ci"); !slices.Equal(got, readsOnly) {
			t.Fatalf("tokens %q, want the two that read", got)
		}
		r.job(1, "check", "pr-untrusted")
		r.poll()
		if len(r.runners(ciCode)) != 1 || !slices.Equal(r.ownTokens("factory-ci"), readsOnly) {
			t.Errorf("runners %v, tokens %q; want the job's runner and no token that writes", r.runners(ciCode), r.ownTokens("factory-ci"))
		}
		if got := r.mints("factory-ci"); !slices.Equal(got, []string{"write:repository", "read:repository", "read:repository", "write:repository"}) {
			t.Errorf("tokens made %q, want the leftover, the two that read and one that writes for the registration", got)
		}
	})
	if got := r.ownTokens("factory-ci"); len(got) != 0 {
		t.Errorf("after the spawner's end: %q, want none", got)
	}
}

// A restore of Forgejo's database loses the tokens. The spawner makes new ones
// after the first refusal.
func TestTheSpawnerReplacesATokenThatForgejoRefuses(t *testing.T) {
	r := newCIRig(t)
	admin := forge.AdminAuth{User: r.fj.AdminUser, Password: r.fj.AdminPassword}
	r.run(func() {
		if _, err := r.forgejo.AdminDeleteTokens(context.Background(), admin, "factory-ci", "ci-read sf/code"); err != nil {
			t.Fatal(err)
		}
		r.job(1, "check", "pr-untrusted")
		r.poll()
		r.poll()
		if r.pod(1) == nil || !slices.Equal(r.ownTokens("factory-ci"), readsOnly) {
			t.Errorf("pods %v, tokens %q; want the job served by a new token", r.pods(), r.ownTokens("factory-ci"))
		}
	})
}

// With OpenBao sealed the spawner has no token and reads no job, so it cannot
// know what waits. That raises a cause of its own after ten minutes.
func TestASealedOpenBaoAtTheStartIsRaised(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.bao.down = true
	r.job(1, "check", "pr-untrusted")
	r.run(func() {
		r.wait(9 * time.Minute)
		if got := x.all(); len(got) != 0 {
			t.Fatalf("after 9 minutes: %+v", got)
		}
		r.poll()
		got := x.all()
		if len(got) != 1 || got[0].started || len(got[0].holds) != 1 || got[0].holds[0].Key != "unread" ||
			len(got[0].holds[0].Lines) != 2 || !strings.HasPrefix(got[0].holds[0].Lines[0], "the jobs of sf/code: the Forgejo admin's login: ") {
			t.Fatalf("after 10 minutes: %+v, want one cause that names both repositories", got)
		}
		r.bao.mu.Lock()
		r.bao.down = false
		r.bao.mu.Unlock()
		r.poll()
		if r.pod(1) == nil || len(x.last().holds) != 0 {
			t.Errorf("once OpenBao answers: pods %v, holds %+v", r.pods(), x.last().holds)
		}
	})
}
