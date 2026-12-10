package forge_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const writersOrgToken = "org-read"

// writersForge is org sf, owned by the projects user, with the repository
// sf/r and the teams and collaborators below. Hand-derived: the writers of
// sf/r are exactly dave (team devs, code write, on sf/r), sebastian and
// factory-ci (team owners, code owner, on every repository), and
// factory-agent (a write collaborator in no team that reads or has no
// code access). rita and carol sit in the read-only team, carol also a
// write collaborator: the team's read keeps her out. kim, a write
// collaborator, is in a team with no code unit, which keeps her out too.
// ivan writes code on sf/other only, erin only reads sf/r.
func writersForge(t *testing.T) (*forgetest.Forgejo, *factoryd.Forgejo) {
	t.Helper()
	f, c := newForge(t)
	c.CIOrgToken = writersOrgToken
	f.AddToken(writersOrgToken, projectsUser)
	f.AddToken("registrar", f.BotUser)
	for _, u := range []string{"sebastian", "factory-ci", "rita", "carol", "dave", "ivan", "judy", "kim", "erin"} {
		f.AddUser(u, u+"-pw")
	}
	f.AddOrg("sf", projectsUser)
	newRepo(t, f, "sf/r", map[string]string{"README.md": "r"})
	f.AddRepo("sf/other", map[string]string{"README.md": "o"})
	for login, perm := range map[string]string{"carol": "write", "erin": "read", "kim": "write"} {
		f.Grant("sf/r", login, perm)
	}
	f.AddTeam("sf", forgetest.Team{Name: "Owners", Permission: "owner", IncludesAllRepositories: true,
		UnitsMap: map[string]string{"repo.code": "owner", "repo.pulls": "owner"}, Members: []string{"sebastian", "factory-ci"}})
	f.AddTeam("sf", forgetest.Team{Name: "reviewers", Permission: "read",
		UnitsMap: map[string]string{"repo.code": "read"}, Repos: []string{"sf/other", "sf/r"}, Members: []string{"rita", "carol"}})
	f.AddTeam("sf", forgetest.Team{Name: "devs", Permission: "read",
		UnitsMap: map[string]string{"repo.code": "write", "repo.issues": "read"}, Repos: []string{"sf/other", "sf/r"}, Members: []string{"dave"}})
	f.AddTeam("sf", forgetest.Team{Name: "infra", Permission: "write",
		UnitsMap: map[string]string{"repo.code": "write"}, Repos: []string{"sf/other"}, Members: []string{"ivan"}})
	f.AddTeam("sf", forgetest.Team{Name: "triage", Permission: "write", IncludesAllRepositories: true,
		UnitsMap: map[string]string{"repo.issues": "write"}, Members: []string{"judy", "kim"}})
	return f, c
}

func TestRepoWritersTrustsCodeWritersOnly(t *testing.T) {
	f, c := writersForge(t)
	f.MaxItems = 2
	f.Reset()
	got, err := c.RepoWriters(context.Background(), factoryd.Repo{Owner: "sf", Name: "r"}, "registrar")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"dave", "factory-agent", "factory-ci", "sebastian"}; !slices.Equal(got, want) {
		t.Errorf("writers %v, want %v", got, want)
	}
	for _, r := range f.Requests() {
		wantAuth := "token registrar"
		if strings.HasPrefix(r.Path, "/api/v1/orgs/") || strings.HasPrefix(r.Path, "/api/v1/teams/") {
			wantAuth = "token " + writersOrgToken
		}
		if r.Auth != wantAuth {
			t.Errorf("%s authenticated as %q, want %q", r.Path, r.Auth, wantAuth)
		}
	}
	// Teams that list their repositories are asked which; the team of every
	// repository is not.
	var asked []string
	for _, r := range f.Requests() {
		if strings.HasSuffix(r.Path, "/repos") && strings.HasPrefix(r.Path, "/api/v1/teams/") {
			asked = append(asked, r.Path)
		}
	}
	slices.Sort(asked)
	asked = slices.Compact(asked)
	var want []string
	for _, team := range f.Teams("sf") {
		if !team.IncludesAllRepositories {
			want = append(want, "/api/v1/teams/"+strconv.FormatInt(team.ID, 10)+"/repos")
		}
	}
	slices.Sort(want)
	if !slices.Equal(asked, want) {
		t.Errorf("team repositories read %v, want %v", asked, want)
	}
}

func TestRepoWritersOfAnOwnerThatIsNoOrganisation(t *testing.T) {
	_, c := writersForge(t)
	_, err := c.RepoWriters(context.Background(), factoryd.Repo{Owner: "nobody", Name: "r"}, "registrar")
	if !errors.Is(err, kernel.ErrNotFound) || !strings.HasPrefix(err.Error(), "forgejo writers of nobody/r: ") {
		t.Errorf("error %v", err)
	}
}

func TestRepoWritersNamesWhichReadFailed(t *testing.T) {
	for _, tc := range []struct{ name, pattern string }{
		{"team repositories", "GET /api/v1/teams/{id}/repos"},
		{"team members", "GET /api/v1/teams/{id}/members"},
		{"assignees", "GET /api/v1/repos/sf/r/assignees"},
		{"collaborators", "GET /api/v1/repos/sf/r/collaborators"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := writersForge(t)
			f.Fail(tc.pattern, http.StatusInternalServerError, `{"message":"boom"}`)
			got, err := c.RepoWriters(context.Background(), factoryd.Repo{Owner: "sf", Name: "r"}, "registrar")
			if err == nil || !strings.HasPrefix(err.Error(), "forgejo writers of sf/r: ") || !strings.Contains(err.Error(), "status 500") {
				t.Errorf("error %v", err)
			}
			if got != nil {
				t.Errorf("writers %v with an error", got)
			}
		})
	}
}

func TestRepoWritersFailsOnAnUnreadableAssigneeList(t *testing.T) {
	f, c := writersForge(t)
	f.Fail("GET /api/v1/repos/sf/r/assignees", http.StatusOK, `{"not":"a list"}`)
	if _, err := c.RepoWriters(context.Background(), factoryd.Repo{Owner: "sf", Name: "r"}, "registrar"); err == nil {
		t.Error("an assignee answer that is no list was taken")
	}
}

func TestRepoWritersFailsOnAnUnreadableTeamList(t *testing.T) {
	f, c := writersForge(t)
	f.Fail("GET /api/v1/orgs/sf/teams", http.StatusOK, `{"not":"a list"}`)
	if _, err := c.RepoWriters(context.Background(), factoryd.Repo{Owner: "sf", Name: "r"}, "registrar"); err == nil ||
		!strings.HasPrefix(err.Error(), "forgejo writers of sf/r: ") {
		t.Errorf("error %v", err)
	}
}

// codeWrite is reached through the units' modes: write, admin and owner
// write code, read and none do not.
func TestRepoWritersCountsAWriteAdminOrOwnerCodeUnit(t *testing.T) {
	f, c := newForge(t)
	c.CIOrgToken = writersOrgToken
	f.AddToken(writersOrgToken, projectsUser)
	f.AddToken("registrar", f.BotUser)
	f.AddOrg("sf", projectsUser)
	newRepo(t, f, "sf/r", map[string]string{"README.md": "r"})
	for _, mode := range []string{"read", "write", "admin", "owner", ""} {
		login := "u-" + mode
		if mode == "" {
			login = "u-none"
		}
		f.AddUser(login, "pw")
		f.AddTeam("sf", forgetest.Team{Name: login, Permission: "read", IncludesAllRepositories: true,
			UnitsMap: map[string]string{"repo.code": mode}, Members: []string{login}})
	}
	got, err := c.RepoWriters(context.Background(), factoryd.Repo{Owner: "sf", Name: "r"}, "registrar")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"factory-agent", "u-admin", "u-owner", "u-write"}; !slices.Equal(got, want) {
		t.Errorf("writers %v, want %v", got, want)
	}
}

func TestAccessOfAFactoryProjectUsesItsOwnTokens(t *testing.T) {
	c := &factoryd.Forgejo{ProjectsToken: "projects-tok", Seeded: map[string]string{"forgejo-config": "config-tok"}}
	got := c.Access(factoryd.Project{Objects: policy.ObjectsFactory, MergeToken: "own-merge", GateToken: "own-gate", ChatToken: "own-chat"})
	want := factoryd.ProjectAccess{Read: "own-merge", Actions: "projects-tok", Merge: "own-merge", Gate: "own-gate", Chat: "own-chat"}
	if got != want {
		t.Errorf("access %+v, want %+v", got, want)
	}
}

func TestAccessOfASeedProjectReadsTheSeededSecretsItNames(t *testing.T) {
	c := &factoryd.Forgejo{ProjectsToken: "projects-tok", Seeded: map[string]string{
		"forgejo-registrar": "registrar-tok", "forgejo-merge": "merge-tok", "forgejo-gate": "gate-tok",
		"forgejo-chat": "chat-tok", "forgejo-config": "config-tok",
	}}
	for _, tc := range []struct {
		name string
		p    factoryd.Project
		want factoryd.ProjectAccess
	}{
		{"every token named", factoryd.Project{Objects: policy.ObjectsSeed, Tokens: policy.SeedTokens{
			Read: "forgejo-registrar", Actions: "forgejo-registrar", Merge: "forgejo-merge", Gate: "forgejo-gate", Chat: "forgejo-chat"}},
			factoryd.ProjectAccess{Read: "registrar-tok", Actions: "registrar-tok", Merge: "merge-tok", Gate: "gate-tok", Chat: "chat-tok"}},
		{"only some named", factoryd.Project{Objects: policy.ObjectsSeed, Tokens: policy.SeedTokens{Read: policy.SecretConfig, Chat: policy.SecretChat}},
			factoryd.ProjectAccess{Read: "config-tok", Chat: "chat-tok"}},
		{"names that are no secret", factoryd.Project{Objects: policy.ObjectsSeed, Tokens: policy.SeedTokens{
			Read: "ProjectsToken", Actions: "projects-tok", Merge: "MergeToken", Gate: "GateToken", Chat: "ChatToken"}},
			factoryd.ProjectAccess{}},
		{"the factory's own token fields are no seed's", factoryd.Project{Objects: policy.ObjectsSeed, MergeToken: "own-merge", ChatToken: "own-chat"},
			factoryd.ProjectAccess{}},
	} {
		if got := c.Access(tc.p); got != tc.want {
			t.Errorf("%s: access %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestWritersOfAFactoryProjectAreItsAssignedCollaborators(t *testing.T) {
	f, c := writersForge(t)
	f.AddToken("own-merge", f.BotUser)
	p := factoryd.Project{Name: "factory", Repository: "sf/r", Objects: policy.ObjectsFactory, MergeToken: "own-merge"}
	f.Reset()
	got, err := c.Writers(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	// carol and kim write as collaborators; the teams are not read for a
	// factory project, so no team keeps them out.
	if want := []string{"carol", "factory-agent", "kim"}; !slices.Equal(got, want) {
		t.Errorf("writers %v, want %v", got, want)
	}
	for _, r := range f.Requests() {
		if r.Auth != "token own-merge" || strings.Contains(r.Path, "/orgs/") || strings.Contains(r.Path, "/teams/") {
			t.Errorf("request %v", r)
		}
	}
}

func TestWritersOfASeedProjectAreTheRepositoryWriters(t *testing.T) {
	f, c := writersForge(t)
	c.Seeded = map[string]string{"forgejo-registrar": "registrar"}
	p := factoryd.Project{Name: "code", Repository: "sf/r", Objects: policy.ObjectsSeed, Tokens: policy.SeedTokens{Read: "forgejo-registrar"}}
	got, err := c.Writers(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"dave", "factory-agent", "factory-ci", "sebastian"}; !slices.Equal(got, want) {
		t.Errorf("writers %v, want %v", got, want)
	}
	if n := len(f.Calls("POST", "PUT", "PATCH", "DELETE")); n != 0 {
		t.Errorf("%d writes", n)
	}
}

func TestWritersNeedAReadTokenAndNameWhoseFailed(t *testing.T) {
	f, c := writersForge(t)
	p := factoryd.Project{Name: "code", Repository: "sf/r", Objects: policy.ObjectsSeed, Tokens: policy.SeedTokens{Read: "forgejo-registrar"}}
	f.Reset()
	if _, err := c.Writers(context.Background(), p); err == nil || err.Error() != "forgejo writers of sf/r: project code has no read token" {
		t.Errorf("error %v", err)
	}
	if n := len(f.Requests()); n != 0 {
		t.Errorf("%d requests without a token", n)
	}
	f.AddToken("own-merge", f.BotUser)
	f.Fail("GET /api/v1/repos/sf/r/assignees", http.StatusInternalServerError, `{"message":"boom"}`)
	fp := factoryd.Project{Name: "factory", Repository: "sf/r", Objects: policy.ObjectsFactory, MergeToken: "own-merge"}
	if _, err := c.Writers(context.Background(), fp); err == nil || !strings.HasPrefix(err.Error(), "forgejo writers of sf/r: ") ||
		!strings.Contains(err.Error(), "status 500") {
		t.Errorf("error %v", err)
	}
}

func TestAsActsWithTheTokenAndLeavesTheClientAlone(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"README.md": "r"})
	f.AddUser("alice", "alice-pw")
	f.AddToken("alice-tok", "alice")
	f.Grant("sf/r", "alice", "write")
	ctx := context.Background()

	as := c.As("alice", "alice-tok")
	if err := as.CreateLabel(ctx, "sf", "r", "mine", "#112233"); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateLabel(ctx, "sf", "r", "bots", "#112233"); err != nil {
		t.Fatal(err)
	}
	var auths []string
	for _, r := range f.Requests() {
		auths = append(auths, r.Method+" "+r.Auth)
	}
	if want := []string{"POST token alice-tok", "POST basic factory-agent"}; !slices.Equal(auths, want) {
		t.Errorf("requests %v, want %v", auths, want)
	}
	if as.BotUser != "alice" || as.BotPassword != "" || c.BotUser != f.BotUser || c.BotPassword != f.BotPassword {
		t.Errorf("as %q/%q, original %q/%q", as.BotUser, as.BotPassword, c.BotUser, c.BotPassword)
	}
}
