package forge_test

import (
	"context"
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
