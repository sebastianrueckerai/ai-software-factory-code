package forge_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func adminAuth(f *forgetest.Forgejo) forge.AdminAuth {
	return forge.AdminAuth{User: f.AdminUser, Password: f.AdminPassword}
}

func TestAdminEnsurePackageTeamRefusesWiderTeams(t *testing.T) {
	for name, team := range map[string]forgetest.Team{
		"all repositories": {Name: "packages", IncludesAllRepositories: true, UnitsMap: map[string]string{"repo.packages": "write"}},
		"code read":        {Name: "packages", UnitsMap: map[string]string{"repo.packages": "write", "repo.code": "read"}},
		"packages read":    {Name: "packages", UnitsMap: map[string]string{"repo.packages": "read"}},
		"no units":         {Name: "packages"},
	} {
		t.Run(name, func(t *testing.T) {
			f, fg := newForge(t)
			f.AddOrg("acme", projectsUser)
			f.AddUser("ci-app", "pw")
			f.AddTeam("acme", team)
			_, err := fg.AdminEnsurePackageTeam(context.Background(), adminAuth(f), "acme", "packages", "ci-app")
			if err == nil || !strings.Contains(err.Error(), "refusing to adopt") {
				t.Errorf("err %v", err)
			}
			if got := f.Team(f.Teams("acme")[0].ID).Members; len(got) != 0 {
				t.Errorf("a refused team got members %v", got)
			}
		})
	}
}

func TestAdminTokensAreMintedAsTheUser(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	a := adminAuth(f)
	f.AddUser("ci-app", "pw")
	newRepo(t, f, "acme/app", nil)
	newRepo(t, f, "acme/lib", nil)

	if got, err := fg.AdminTokenNames(ctx, a, "ci-app"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("none yet: %#v %v", got, err)
	}
	first, err := fg.AdminMintToken(ctx, a, "ci-app", "push", []string{"write:package"}, nil)
	if err != nil || len(first) != 40 {
		t.Fatalf("mint %q %v", first, err)
	}
	if _, err := fg.AdminMintToken(ctx, a, "ci-app", "scoped", []string{"read:repository"}, []kernel.Repo{appRepo, {Owner: "acme", Name: "lib"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := fg.AdminTokenNames(ctx, a, "ci-app"); !slices.Equal(got, []string{"push", "scoped"}) {
		t.Errorf("names %v", got)
	}
	toks := f.Tokens("ci-app")
	if !slices.Equal(toks[0].Scopes, []string{"write:package"}) || len(toks[0].Repositories) != 0 ||
		!slices.Equal(toks[1].Scopes, []string{"read:repository"}) || !slices.Equal(toks[1].Repositories, []string{"acme/app", "acme/lib"}) {
		t.Errorf("tokens %+v", toks)
	}

	second, err := fg.AdminMintToken(ctx, a, "ci-app", "push", []string{"write:package"}, nil)
	if err != nil || second == first {
		t.Fatalf("remint %q %v", second, err)
	}
	if got, _ := fg.AdminTokenNames(ctx, a, "ci-app"); len(got) != 2 {
		t.Errorf("a remint left %v, want the old one revoked", got)
	}
	for _, tok := range f.Tokens("ci-app") {
		if tok.Secret == first {
			t.Error("the first token still lives")
		}
	}
	for _, line := range f.Calls() {
		if !strings.HasSuffix(line, " basic "+f.AdminUser) {
			t.Errorf("call %q is not the site admin's", line)
		}
	}
	for _, r := range f.Requests() {
		if r.Query.Get("sudo") != "ci-app" {
			t.Errorf("%s without sudo", r)
		}
	}
}

const runName = "run-1767225600-0123abcd"

// The list holds every user with a run account's name, past the first page, and
// no other user.
func TestAdminRunAccountsListsTheRunAccountsAlone(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	var want []string
	for i := range 60 {
		name := fmt.Sprintf("run-1767225600-%08x", i)
		want = append(want, name)
		f.AddUser(name, "pw")
	}
	for _, other := range []string{"run-1", "run-of-a-human", "ci-app", "run-1767225600-0123abcde", "xrun-1767225600-0123abcd"} {
		f.AddUser(other, "pw")
	}
	made, err := fg.AdminCreateRunAccount(ctx, adminAuth(f), runName, "factory-agents-ci-1")
	no := false
	if want := (forge.RunAccount{ID: f.User(runName).ID, Name: runName, Namespace: "factory-agents-ci-1", Email: runName + "@factory.local", Admin: &no}); err != nil || !reflect.DeepEqual(made, want) {
		t.Fatalf("made %+v, %v", made, err)
	}
	got, err := fg.AdminRunAccounts(ctx, adminAuth(f))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, u := range got {
		names = append(names, u.Name)
		if u.Name == runName && !reflect.DeepEqual(u, made) {
			t.Errorf("listed %+v, made %+v", u, made)
		}
	}
	slices.Sort(names)
	if want = append(want, runName); !slices.Equal(names, slices.Sorted(slices.Values(want))) {
		t.Errorf("accounts %v, want the 61 of runs", names)
	}
}

// A run account goes with its tokens and its own packages, and its organisation
// stays with its packages. Forgejo refuses the delete without a purge. An
// account that goes before the delete is no error; one that is gone at the check
// fails it, and the next list lacks it.
func TestAdminPurgeRunAccountDeletesItWithItsTokens(t *testing.T) {
	f, fg := newForge(t)
	ctx, a := context.Background(), adminAuth(f)
	f.AddOrg("acme", projectsUser)
	u, err := fg.AdminCreateRunAccount(ctx, a, runName, "factory-agents-ci-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fg.AdminEnsurePackageTeam(ctx, a, "acme", "packages", runName); err != nil {
		t.Fatal(err)
	}
	if _, err := fg.AdminMintToken(ctx, a, runName, "store", []string{"write:package"}, nil); err != nil {
		t.Fatal(err)
	}
	f.AddPackage(runName, "generic", "stolen", "1")
	f.AddPackage("acme", "generic", "app", "1")
	if _, err := fg.AdminDeleteUser(ctx, a, runName); err == nil || !strings.Contains(err.Error(), "422") {
		t.Fatalf("without a purge: %v, want Forgejo's 422", err)
	}
	if err := fg.AdminPurgeRunAccount(ctx, a, u); err != nil {
		t.Fatal(err)
	}
	if f.User(runName) != nil || len(f.Tokens(runName)) != 0 || len(f.Packages(runName)) != 0 || len(f.Teams("acme")[0].Members) != 0 {
		t.Errorf("left: user %v, tokens %v, packages %v, team %v", f.User(runName), f.Tokens(runName), f.Packages(runName), f.Teams("acme")[0].Members)
	}
	if err := fg.AdminPurgeRunAccount(ctx, a, u); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("gone at the check: %v, want not found", err)
	}
	f.Fail("GET /api/v1/users/{user}/orgs", 200, "[]")
	if err := fg.AdminPurgeRunAccount(ctx, a, u); err != nil {
		t.Errorf("gone at the delete: %v, want no error", err)
	}
	if f.Org("acme") == nil || len(f.Packages("acme")) != 1 {
		t.Errorf("organisation %v with the packages %v, want both kept", f.Org("acme"), f.Packages("acme"))
	}
}

// Each check protects an account on its own: nothing is deleted. A check whose
// read fails protects it too.
func TestAdminPurgeRunAccountRefusesAnAccountNoRunLeft(t *testing.T) {
	member := func(f *forgetest.Forgejo, org string) {
		f.AddOrg(org, projectsUser)
		f.AddTeam(org, forgetest.Team{Name: "packages", Members: []string{runName}})
	}
	for name, tc := range map[string]struct {
		prepare func(f *forgetest.Forgejo, u *forge.RunAccount)
		want    string
		failed  bool // a read failed: no ErrNotRunAccount
	}{
		"the name":          {func(_ *forgetest.Forgejo, u *forge.RunAccount) { u.Name = "ci-app" }, "its name is not one that factoryd gives", false},
		"the email":         {func(_ *forgetest.Forgejo, u *forge.RunAccount) { u.Email = "x@example.org" }, `its email is "x@example.org"`, false},
		"a site admin":      {func(_ *forgetest.Forgejo, u *forge.RunAccount) { yes := true; u.Admin = &yes }, "it is a site admin", false},
		"admin unsaid":      {func(_ *forgetest.Forgejo, u *forge.RunAccount) { u.Admin = nil }, "does not say is_admin", true},
		"two organisations": {func(f *forgetest.Forgejo, _ *forge.RunAccount) { member(f, "acme"); member(f, "beta") }, "it is in more than one organisation", false},
		"an owner":          {func(f *forgetest.Forgejo, _ *forge.RunAccount) { f.AddOrg("acme", runName) }, "it owns the organisation acme", false},
		"organisations unread": {func(f *forgetest.Forgejo, _ *forge.RunAccount) {
			f.Fail("GET /api/v1/users/{user}/orgs", 500, `{"message":"down"}`)
		}, "500", true},
		"organisations null": {func(f *forgetest.Forgejo, _ *forge.RunAccount) {
			f.Fail("GET /api/v1/users/{user}/orgs", 200, "null")
		}, "is no list", true},
		"rights unsaid": {func(f *forgetest.Forgejo, _ *forge.RunAccount) {
			member(f, "acme")
			f.Fail("GET /api/v1/users/{user}/orgs/{org}/permissions", 200, `{"can_write":true}`)
		}, "does not say is_owner", true},
		"permissions unread": {func(f *forgetest.Forgejo, _ *forge.RunAccount) {
			member(f, "acme")
			f.Fail("GET /api/v1/users/{user}/orgs/{org}/permissions", 404, `{"message":"no"}`)
		}, "permissions", true},
	} {
		t.Run(name, func(t *testing.T) {
			f, fg := newForge(t)
			f.AddUser("ci-app", "pw")
			u, err := fg.AdminCreateRunAccount(context.Background(), adminAuth(f), runName, "factory-agents-ci-1")
			if err != nil {
				t.Fatal(err)
			}
			tc.prepare(f, &u)
			err = fg.AdminPurgeRunAccount(context.Background(), adminAuth(f), u)
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, forge.ErrNotRunAccount) == tc.failed {
				t.Errorf("err %v, want %q", err, tc.want)
			}
			if deletes := f.Calls("DELETE"); len(deletes) != 0 || f.User(runName) == nil {
				t.Errorf("deletes %v, account %v; want it kept", deletes, f.User(runName))
			}
		})
	}
}
