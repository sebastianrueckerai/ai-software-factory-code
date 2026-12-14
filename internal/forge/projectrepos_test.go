package forge_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

var appRepo = factoryd.Repo{Owner: "acme", Name: "app"}

// projectRepo is acme/app, owned by the projects user through its
// organisation, holding main with two files.
func projectRepo(t *testing.T) (*forgetest.Forgejo, *factoryd.Forgejo) {
	t.Helper()
	f, fg := newForge(t)
	f.AddOrg("acme", projectsUser)
	newRepo(t, f, "acme/app", map[string]string{"README.md": "hi\n", "deploy/base/kustomization.yaml": "resources: []\n"})
	return f, fg
}

func TestProjectRepoAccessSeesWhatTheProjectsTokenSees(t *testing.T) {
	f, fg := projectRepo(t)
	newRepo(t, f, "other/writable", nil)
	f.Grant("other/writable", projectsUser, "write")
	newRepo(t, f, "other/hidden", nil)
	for _, c := range []struct {
		repo          factoryd.Repo
		exists, admin bool
	}{
		{appRepo, true, true},
		{factoryd.Repo{Owner: "other", Name: "writable"}, true, false},
		{factoryd.Repo{Owner: "other", Name: "hidden"}, false, false},
		{factoryd.Repo{Owner: "acme", Name: "none"}, false, false},
	} {
		exists, admin, err := fg.ProjectRepoAccess(context.Background(), c.repo)
		if err != nil || exists != c.exists || admin != c.admin {
			t.Errorf("%s: exists %v admin %v err %v, want %v %v", c.repo, exists, admin, err, c.exists, c.admin)
		}
	}
	if got := f.Calls("GET")[0]; got != "GET /api/v1/repos/acme/app token "+projectsToken {
		t.Errorf("first call %q", got)
	}
}

func TestProjectRepoAccessRefusesABadToken(t *testing.T) {
	_, fg := projectRepo(t)
	fg.ProjectsToken = "wrong"
	if _, _, err := fg.ProjectRepoAccess(context.Background(), appRepo); err == nil || errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a token Forgejo does not know: %v", err)
	}
}

func TestProjectHooksAreMadeAgainWhenSaved(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	events := []string{"push", "package"}
	if err := fg.SaveProjectHook(ctx, appRepo, 0, "https://factory.example/hook", "s3cret", events); err != nil {
		t.Fatal(err)
	}
	hooks, err := fg.ProjectHooks(ctx, appRepo)
	if err != nil || len(hooks) != 1 {
		t.Fatalf("hooks %v err %v", hooks, err)
	}
	h := hooks[0]
	if h.Type != "forgejo" || !h.Active || !slices.Equal(h.Events, events) || h.Config.URL != "https://factory.example/hook" || h.Config.ContentType != "json" {
		t.Errorf("hook %+v", h)
	}
	var sent struct {
		BranchFilter string            `json:"branch_filter"`
		Config       map[string]string `json:"config"`
	}
	var post forgetest.Request
	for _, r := range f.Requests() {
		if r.Method == http.MethodPost {
			post = r
		}
	}
	if err := json.Unmarshal(post.Body, &sent); err != nil || sent.Config["secret"] != "s3cret" || sent.BranchFilter != "*" {
		t.Errorf("sent %+v err %v", sent, err)
	}

	f.Reset()
	if err := fg.SaveProjectHook(ctx, appRepo, h.ID, "https://factory.example/other", "s", events); err != nil {
		t.Fatal(err)
	}
	hooks, _ = fg.ProjectHooks(ctx, appRepo)
	if len(hooks) != 1 || hooks[0].ID == h.ID || hooks[0].Config.URL != "https://factory.example/other" {
		t.Errorf("after replacing: %+v", hooks)
	}
	if got := f.Calls(); len(got) != 2 || !strings.HasPrefix(got[0], "DELETE /api/v1/repos/acme/app/hooks/") || got[1] != "POST /api/v1/repos/acme/app/hooks token "+projectsToken {
		t.Errorf("calls %q", got)
	}

	if err := fg.SaveProjectHook(ctx, appRepo, 999, "https://factory.example/third", "s", events); err != nil {
		t.Errorf("a hook already gone: %v", err)
	}
	if hooks, _ = fg.ProjectHooks(ctx, appRepo); len(hooks) != 2 {
		t.Errorf("hooks %d, want the replaced one and the new one", len(hooks))
	}
	if err := fg.SaveProjectHook(ctx, appRepo, 0, "", "s", events); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a hook with no url: %v", err)
	}
}

func TestHooksReadWithTheTokenGiven(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	if err := fg.SaveProjectHook(ctx, appRepo, 0, "https://x.example/h", "s", []string{"push"}); err != nil {
		t.Fatal(err)
	}
	f.AddToken("admin-tok", f.AdminUser)
	if hooks, err := fg.Hooks(ctx, appRepo, "admin-tok"); err != nil || len(hooks) != 1 {
		t.Errorf("admin token: %v %v", hooks, err)
	}
	f.AddToken("bot-tok", f.BotUser)
	if _, err := fg.Hooks(ctx, appRepo, "bot-tok"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a writer who does not administer the repository: %v", err)
	}
}

func TestCollaboratorsOfAProject(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	f.AddUser("dev", "pw")
	f.AddUser("cia", "pw")

	if got, err := fg.ProjectCollaborators(ctx, appRepo); err != nil || !slices.Equal(got, []string{f.BotUser}) {
		t.Fatalf("collaborators %v err %v", got, err)
	}
	if err := fg.AddProjectCollaborator(ctx, appRepo, "dev", "write"); err != nil {
		t.Fatal(err)
	}
	if err := fg.AdminAddCollaborator(ctx, factoryd.AdminAuth{User: f.AdminUser, Password: f.AdminPassword}, appRepo, "cia", "read"); err != nil {
		t.Fatal(err)
	}
	if got, _ := fg.ProjectCollaborators(ctx, appRepo); !slices.Equal(got, []string{"cia", "dev", f.BotUser}) {
		t.Errorf("collaborators %v", got)
	}
	for user, want := range map[string]string{"dev": "write", "cia": "read", "nobody": ""} {
		if got, err := fg.CollaboratorPermission(ctx, appRepo, user); err != nil || got != want {
			t.Errorf("permission of %s: %q %v, want %q", user, got, err, want)
		}
	}
	if got := f.Repo("acme/app").Collaborators["cia"]; got != "read" {
		t.Errorf("admin-added permission %q", got)
	}
	if in, err := fg.IsCollaborator(ctx, appRepo, "dev"); err != nil || !in {
		t.Errorf("dev: %v %v", in, err)
	}
	if err := fg.RemoveProjectCollaborator(ctx, appRepo, "dev"); err != nil {
		t.Fatal(err)
	}
	if in, err := fg.IsCollaborator(ctx, appRepo, "dev"); err != nil || in {
		t.Errorf("dev after removal: %v %v", in, err)
	}
	if err := fg.RemoveProjectCollaborator(ctx, appRepo, "dev"); err != nil {
		t.Errorf("removing one already gone: %v", err)
	}
	if err := fg.AddProjectCollaborator(ctx, appRepo, "ghost", "write"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("an unknown user: %v", err)
	}
	if err := fg.AdminAddCollaborator(ctx, factoryd.AdminAuth{User: f.BotUser, Password: f.BotPassword}, appRepo, "dev", "write"); err == nil {
		t.Error("a writer made a collaborator")
	}
}

func TestBranchesOfAProject(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	main := f.Branch("acme/app", "main")

	for branch, want := range map[string]bool{"main": true, "deploy": false} {
		if got, err := fg.ProjectBranchExists(ctx, appRepo, branch); err != nil || got != want {
			t.Errorf("%s exists %v %v, want %v", branch, got, err, want)
		}
	}
	if c, err := fg.EnsureBranchFrom(ctx, appRepo, "main", "main"); err != nil || c != kube.Unchanged {
		t.Errorf("existing: %v %v", c, err)
	}
	if c, err := fg.EnsureBranchFrom(ctx, appRepo, "deploy", "absent"); err != nil || c != factoryd.NoMain {
		t.Errorf("no source: %v %v", c, err)
	}
	if f.Branch("acme/app", "deploy") != "" {
		t.Error("a branch was made from nothing")
	}
	if c, err := fg.EnsureBranchFrom(ctx, appRepo, "deploy", "main"); err != nil || c != kube.Created {
		t.Errorf("created: %v %v", c, err)
	}
	if got := f.Branch("acme/app", "deploy"); got != main {
		t.Errorf("deploy at %s, want main's %s", got, main)
	}
	if c, _ := fg.EnsureBranchFrom(ctx, appRepo, "deploy", "main"); c != kube.Unchanged {
		t.Errorf("again: %v", c)
	}
}

func TestBranchProtectionRoundTrip(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	if _, ok, err := fg.ProjectBranchProtection(ctx, appRepo, "main"); err != nil || ok {
		t.Fatalf("none yet: %v %v", ok, err)
	}
	want := factoryd.BranchProtection{
		EnablePush: true, EnablePushWhitelist: true, PushWhitelistUsernames: []string{"factory-agent"},
		EnableMergeWhitelist: true, MergeWhitelistUsernames: []string{"merger"}, EnableApprovalsWhitelist: true,
		ApprovalsWhitelistUsernames: []string{"gate"}, RequiredApprovals: 1, ApplyToAdmins: true, BlockOnRejectedReviews: true,
		DismissStaleApprovals: true, EnableStatusCheck: true, ProtectedFilePatterns: ".forgejo/**", UnprotectedFilePatterns: "docs/**",
		PushWhitelistDeployKeys: true,
	}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "main", want, false); err != nil {
		t.Fatal(err)
	}
	if got := f.Repo("acme/app").Protections["main"]["rule_name"]; got != "main" {
		t.Errorf("rule_name %v", got)
	}
	got, ok, err := fg.ProjectBranchProtection(ctx, appRepo, "main")
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %+v %v %v", got, ok, err)
	}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "main", want, false); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("creating twice: %v", err)
	}

	edit := factoryd.BranchProtection{EnablePush: true, RequiredApprovals: 2}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "main", edit, true); err != nil {
		t.Fatal(err)
	}
	got, _, _ = fg.ProjectBranchProtection(ctx, appRepo, "main")
	wantEdit := factoryd.BranchProtection{EnablePush: true, RequiredApprovals: 2,
		PushWhitelistUsernames: []string{}, MergeWhitelistUsernames: []string{}, ApprovalsWhitelistUsernames: []string{}}
	if !reflect.DeepEqual(got, wantEdit) {
		t.Errorf("edited %+v, want absent lists sent empty: %+v", got, wantEdit)
	}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "absent", edit, true); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("editing a protection that is not there: %v", err)
	}
}

func TestBranchProtectionOfASlashedBranch(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	b := factoryd.BranchProtection{EnablePush: true, RequiredApprovals: 1}
	if err := fg.SaveProjectBranchProtection(ctx, appRepo, "release/1", b, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Repo("acme/app").Protections["release/1"]; !ok {
		t.Fatalf("protections %v", f.Repo("acme/app").Protections)
	}
	if got, ok, err := fg.ProjectBranchProtection(ctx, appRepo, "release/1"); err != nil || !ok || got.RequiredApprovals != 1 {
		t.Errorf("read %+v %v %v", got, ok, err)
	}
}

func TestActionSecretsOfAProject(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	if got, err := fg.ActionSecretNames(ctx, appRepo); err != nil || len(got) != 0 {
		t.Fatalf("none yet: %v %v", got, err)
	}
	for _, s := range [][2]string{{"DEPLOY_KEY", "k1"}, {"ALPHA", "a"}, {"DEPLOY_KEY", "k2"}} {
		if err := fg.PutActionSecret(ctx, appRepo, s[0], s[1]); err != nil {
			t.Fatalf("%s: %v", s[0], err)
		}
	}
	if got, _ := fg.ActionSecretNames(ctx, appRepo); !slices.Equal(got, []string{"ALPHA", "DEPLOY_KEY"}) {
		t.Errorf("names %v", got)
	}
	if got := f.Repo("acme/app").Secrets["DEPLOY_KEY"]; got != "k2" {
		t.Errorf("replaced value %q", got)
	}
	if err := fg.PutActionSecret(ctx, appRepo, "GITHUB_TOKEN", "x"); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a reserved name: %v", err)
	}
}

func TestDeployKeysOfAProject(t *testing.T) {
	_, fg := projectRepo(t)
	ctx := context.Background()
	if err := fg.AddDeployKey(ctx, appRepo, "factory-deploy", "ssh-ed25519 AAAA"); err != nil {
		t.Fatal(err)
	}
	keys, err := fg.DeployKeys(ctx, appRepo)
	if err != nil || len(keys) != 1 || keys[0].Title != "factory-deploy" || keys[0].ReadOnly {
		t.Fatalf("keys %+v %v", keys, err)
	}
	if err := fg.AddDeployKey(ctx, appRepo, "empty", ""); !errors.Is(err, kube.ErrRefused) {
		t.Errorf("a key with no key: %v", err)
	}
	if err := fg.DeleteDeployKey(ctx, appRepo, keys[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := fg.DeleteDeployKey(ctx, appRepo, keys[0].ID); err != nil {
		t.Errorf("deleting one already gone: %v", err)
	}
	if keys, _ = fg.DeployKeys(ctx, appRepo); len(keys) != 0 {
		t.Errorf("keys %+v", keys)
	}
}

func TestProjectFileExists(t *testing.T) {
	_, fg := projectRepo(t)
	ctx := context.Background()
	for _, c := range []struct {
		ref, path string
		want      bool
	}{
		{"main", "README.md", true},
		{"main", "deploy/base/kustomization.yaml", true},
		{"main", "absent.md", false},
		{"nobranch", "README.md", false},
	} {
		if got, err := fg.ProjectFileExists(ctx, appRepo, c.ref, c.path); err != nil || got != c.want {
			t.Errorf("%s at %s: %v %v, want %v", c.path, c.ref, got, err, c.want)
		}
	}
}

func TestProjectRepoSizeIsWhatForgejoCounts(t *testing.T) {
	f, fg := projectRepo(t)
	ctx := context.Background()
	f.Repo("acme/app").SizeKiB = 4096
	if got, err := fg.ProjectRepoSize(ctx, appRepo); err != nil || got != 4096 {
		t.Errorf("size %d %v", got, err)
	}
	if _, err := fg.ProjectRepoSize(ctx, factoryd.Repo{Owner: "acme", Name: "none"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a repository that is not there: %v", err)
	}
}

func TestMajorVersionReadsTheVersionEndpoint(t *testing.T) {
	f, fg := newForge(t)
	ctx := context.Background()
	for version, want := range map[string]int{"17.0.1+gitea-1.22.0": 17, "v14.2.0": 14} {
		f.Version = version
		if got, err := fg.MajorVersion(ctx); err != nil || got != want {
			t.Errorf("%s: %d %v, want %d", version, got, err, want)
		}
	}
	f.Version = "nightly"
	if _, err := fg.MajorVersion(ctx); err == nil || !strings.Contains(err.Error(), "no major number") {
		t.Errorf("a version with no number: %v", err)
	}
	if got := f.Calls("GET"); len(got) == 0 || strings.Contains(got[0], "token") || strings.Contains(got[0], "basic") {
		t.Errorf("the version call carried a login: %q", got)
	}
}

func TestMajorVersionFailures(t *testing.T) {
	for status, body := range map[int]string{http.StatusInternalServerError: "down", http.StatusOK: "not json"} {
		f, fg := newForge(t)
		f.Fail("GET /api/v1/version", status, body)
		if _, err := fg.MajorVersion(context.Background()); err == nil {
			t.Errorf("status %d body %q: no error", status, body)
		}
	}
}
