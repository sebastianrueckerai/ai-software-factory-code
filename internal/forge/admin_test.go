package forge_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

func adminAuth(f *forgetest.Forgejo) factoryd.AdminAuth {
	return factoryd.AdminAuth{User: f.AdminUser, Password: f.AdminPassword}
}

func TestAdminEnsureOrg(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	a := adminAuth(f)
	if c, err := fg.AdminEnsureOrg(ctx, a, "acme", projectsUser); err != nil || c != kube.Created {
		t.Fatalf("first: %v %v", c, err)
	}
	if o := f.Org("acme"); o == nil || o.Owner != projectsUser || o.Visibility != "private" {
		t.Errorf("org %+v", o)
	}
	if c, err := fg.AdminEnsureOrg(ctx, a, "acme", projectsUser); err != nil || c != kube.Unchanged {
		t.Errorf("again: %v %v", c, err)
	}
	if _, err := fg.AdminEnsureOrg(ctx, a, "acme", "someone-else"); err == nil || !strings.Contains(err.Error(), "does not own it") {
		t.Errorf("an organisation of another owner: %v", err)
	}
	if _, err := fg.AdminEnsureOrg(ctx, a, "fresh", "ghost"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an owner that is no user: %v", err)
	}
	for _, line := range f.Calls() {
		if !strings.HasSuffix(line, " basic "+f.AdminUser) {
			t.Errorf("call %q is not the site admin's", line)
		}
	}
}

func TestAdminEnsureRepo(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	a := adminAuth(f)
	f.AddOrg("acme", projectsUser)
	if c, err := fg.AdminEnsureRepo(ctx, a, appRepo); err != nil || c != kube.Created {
		t.Fatalf("first: %v %v", c, err)
	}
	r := f.Repo("acme/app")
	if r == nil || !r.Private || r.DefaultBranch != "main" || len(f.Branches("acme/app")) != 0 {
		t.Errorf("repo %+v branches %v, want private, main, empty", r, f.Branches("acme/app"))
	}
	if c, err := fg.AdminEnsureRepo(ctx, a, appRepo); err != nil || c != kube.Unchanged {
		t.Errorf("again: %v %v", c, err)
	}
	if _, err := fg.AdminEnsureRepo(ctx, a, factoryd.Repo{Owner: "noorg", Name: "app"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an organisation that is not there: %v", err)
	}
}

func TestAdminMigrateRepoCopiesFromGitHub(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	f.AddOrg("acme", projectsUser)
	if err := fg.AdminMigrateRepo(ctx, adminAuth(f), appRepo, "https://github.com/up/app.git", "ghp_tok"); err != nil {
		t.Fatal(err)
	}
	r := f.Repo("acme/app")
	if r == nil || !r.Private {
		t.Fatalf("repo %+v", r)
	}
	m := r.Migrated
	if m["clone_addr"] != "https://github.com/up/app.git" || m["auth_token"] != "ghp_tok" || m["service"] != "github" ||
		m["mirror"] != false || m["private"] != true || m["repo_owner"] != "acme" || m["repo_name"] != "app" {
		t.Errorf("migration body %v", m)
	}
	if err := fg.AdminMigrateRepo(ctx, adminAuth(f), appRepo, "https://github.com/up/app.git", ""); !errors.Is(err, kube.ErrRefused) && (err == nil || !strings.Contains(err.Error(), "409")) {
		t.Errorf("a repository that exists: %v", err)
	}
}

func TestAdminMigrateRepoUsesTheClientOfTheForge(t *testing.T) {
	f, fg := newForge(t)
	fg.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("custom transport used")
	})}
	if err := fg.AdminMigrateRepo(context.Background(), adminAuth(f), appRepo, "https://github.com/up/app.git", ""); err == nil || !strings.Contains(err.Error(), "custom transport used") {
		t.Errorf("err %v", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }

func TestMainAsDefault(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	f.AddOrg("acme", projectsUser)

	create := func(name, body string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, f.URL+"/api/v1/orgs/acme/repos", strings.NewReader(body))
		req.SetBasicAuth(f.AdminUser, f.AdminPassword)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil || res.StatusCode != http.StatusCreated {
			t.Fatalf("create %s: %v %v", name, res, err)
		}
		res.Body.Close()
	}
	create("trunk", `{"name":"trunk","private":true,"auto_init":true,"default_branch":"master"}`)
	create("empty", `{"name":"empty","private":true,"default_branch":"master"}`)

	trunk := factoryd.Repo{Owner: "acme", Name: "trunk"}
	if ok, err := fg.MainAsDefault(ctx, trunk); err != nil || !ok {
		t.Fatalf("trunk: %v %v", ok, err)
	}
	if r := f.Repo("acme/trunk"); r.DefaultBranch != "main" || f.Branch("acme/trunk", "main") == "" || f.Branch("acme/trunk", "main") != f.Branch("acme/trunk", "master") {
		t.Errorf("default %q main %q master %q", r.DefaultBranch, f.Branch("acme/trunk", "main"), f.Branch("acme/trunk", "master"))
	}
	if ok, err := fg.MainAsDefault(ctx, trunk); err != nil || !ok {
		t.Errorf("again: %v %v", ok, err)
	}

	f.Reset()
	if ok, err := fg.MainAsDefault(ctx, factoryd.Repo{Owner: "acme", Name: "empty"}); err != nil || ok {
		t.Errorf("empty: %v %v", ok, err)
	}
	if got := f.Calls(); len(got) != 0 {
		t.Errorf("an empty repository was changed: %q", got)
	}
	if _, err := fg.MainAsDefault(ctx, factoryd.Repo{Owner: "acme", Name: "none"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repository that is not there: %v", err)
	}
}

func TestAdminEnsureUser(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	a := adminAuth(f)
	if c, err := fg.AdminEnsureUser(ctx, a, "ci-app"); err != nil || c != kube.Created {
		t.Fatalf("first: %v %v", c, err)
	}
	u := f.User("ci-app")
	if u == nil || u.Email != "ci-app@factory.local" || u.Visibility != "private" || u.MustChangePassword || len(u.Password) != 48 {
		t.Errorf("user %+v, want its own email, private, a 48-char hex password", u)
	}
	if c, err := fg.AdminEnsureUser(ctx, a, "ci-app"); err != nil || c != kube.Unchanged {
		t.Errorf("again: %v %v", c, err)
	}
	f.AddUser("human", "pw")
	f.User("human").Email = "human@example.com"
	if _, err := fg.AdminEnsureUser(ctx, a, "human"); err == nil || !strings.Contains(err.Error(), "refusing to adopt") {
		t.Errorf("a user registration did not make: %v", err)
	}
	if _, err := fg.AdminEnsureUser(ctx, factoryd.AdminAuth{User: f.BotUser, Password: f.BotPassword}, "other"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a login that is no admin: %v", err)
	}
	if f.User("other") != nil {
		t.Error("a non-admin made a user")
	}
}

func TestAdminEnsurePackageTeam(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	a := adminAuth(f)
	f.AddOrg("acme", projectsUser)
	f.AddUser("ci-app", "pw")
	f.AddUser("ci-two", "pw")

	if c, err := fg.AdminEnsurePackageTeam(ctx, a, "acme", "packages", "ci-app"); err != nil || c != kube.Created {
		t.Fatalf("first: %v %v", c, err)
	}
	teams := f.Teams("acme")
	if len(teams) != 1 {
		t.Fatalf("teams %+v", teams)
	}
	team := teams[0]
	if team.Name != "packages" || team.IncludesAllRepositories || team.CanCreateOrgRepo || team.UnitsMap["repo.packages"] != "write" ||
		!slices.Equal(team.Units, []string{"repo.packages"}) || !slices.Equal(team.Members, []string{"ci-app"}) {
		t.Errorf("team %+v", team)
	}
	if c, err := fg.AdminEnsurePackageTeam(ctx, a, "acme", "packages", "ci-app"); err != nil || c != kube.Unchanged {
		t.Errorf("again: %v %v", c, err)
	}
	if c, err := fg.AdminEnsurePackageTeam(ctx, a, "acme", "packages", "ci-two"); err != nil || c != kube.Updated {
		t.Errorf("a new member: %v %v", c, err)
	}
	if got := f.Team(team.ID).Members; !slices.Equal(got, []string{"ci-app", "ci-two"}) {
		t.Errorf("members %v", got)
	}
	if _, err := fg.AdminEnsurePackageTeam(ctx, a, "acme", "packages", "ghost"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a member that is no user: %v", err)
	}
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

func TestAdminEnsurePackageTeamAdoptsOtherUnitsAtNone(t *testing.T) {
	f, fg := newForge(t)
	f.AddOrg("acme", projectsUser)
	f.AddUser("ci-app", "pw")
	f.AddTeam("acme", forgetest.Team{Name: "packages", UnitsMap: map[string]string{"repo.packages": "write", "repo.code": "none", "repo.issues": "none"}})
	if c, err := fg.AdminEnsurePackageTeam(context.Background(), adminAuth(f), "acme", "packages", "ci-app"); err != nil || c != kube.Updated {
		t.Errorf("%v %v", c, err)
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
	if _, err := fg.AdminMintToken(ctx, a, "ci-app", "scoped", []string{"read:repository"}, []factoryd.Repo{appRepo, {Owner: "acme", Name: "lib"}}); err != nil {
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

func TestAdminMintTokenRefusals(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	f.AddUser("ci-app", "pw")
	if _, err := fg.AdminMintToken(ctx, adminAuth(f), "ci-app", "t", []string{"read:repository"}, []factoryd.Repo{{Owner: "acme", Name: "gone"}}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repository that is not there: %v", err)
	}
	if _, err := fg.AdminMintToken(ctx, factoryd.AdminAuth{User: f.BotUser, Password: f.BotPassword}, "ci-app", "t", nil, nil); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a login that is no admin: %v", err)
	}
	if _, err := fg.AdminTokenNames(ctx, factoryd.AdminAuth{User: f.BotUser, Password: f.BotPassword}, "ci-app"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("listing as no admin: %v", err)
	}
	f.Handle("POST /api/v1/users/{user}/tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"sha1":""}`))
	})
	if _, err := fg.AdminMintToken(ctx, adminAuth(f), "ci-app", "t", nil, nil); err == nil || !strings.Contains(err.Error(), "no token in the answer") {
		t.Errorf("an answer with no token: %v", err)
	}
}
