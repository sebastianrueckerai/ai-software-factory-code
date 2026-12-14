package chain_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const (
	projectsUser  = "factory-projects"
	projectsToken = "projects-tok"
)

// projectsForge is a fake Forgejo whose projects user reads sf/code; the
// client speaks as that user.
func projectsForge(t *testing.T, files map[string]string) (*forgetest.Forgejo, *factoryd.Forgejo) {
	t.Helper()
	f := forgetest.New(t)
	f.AddUser(projectsUser, "pw")
	f.AddToken(projectsToken, projectsUser)
	f.AddRepo(codeRepo, files)
	f.Grant(codeRepo, projectsUser, "read")
	return f, &factoryd.Forgejo{BaseURL: f.URL, ProjectsToken: projectsToken}
}

var code = kernel.Repo{Owner: "sf", Name: "code"}

// The workflow list names main's YAML files of both directories Forgejo
// runs, .forgejo first; other files and other branches do not count.
func TestTheWorkflowListNamesMainsWorkflowFilesOfBothDirectories(t *testing.T) {
	f, c := projectsForge(t, map[string]string{
		".forgejo/workflows/main.yml":     "on: push\n",
		".forgejo/workflows/pr.yaml":      "on: pull_request\n",
		".forgejo/workflows/README.md":    "notes\n",
		".forgejo/workflows/lib/x.yml":    "nested\n",
		".gitea/workflows/nightly.yml":    "on: schedule\n",
		".github/workflows/elsewhere.yml": "on: push\n",
	})
	f.Commit(codeRepo, "other", "a branch", map[string]string{".forgejo/workflows/branch.yml": "on: push\n"})
	got, err := c.WorkflowList(context.Background(), code)
	want := []string{".forgejo/workflows/main.yml", ".forgejo/workflows/pr.yaml", ".gitea/workflows/nightly.yml"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("WorkflowList = %v, %v; want %v", got, err, want)
	}
	for _, r := range f.Requests() {
		if strings.Contains(r.Path, "/contents/") && r.Query.Get("ref") != "main" {
			t.Fatalf("%s reads ref %q; want main", r, r.Query.Get("ref"))
		}
	}
}

// A repository without either directory, or with no commit at all, runs
// nothing: its list is empty.
func TestARepositoryWithoutWorkflowsHasAnEmptyList(t *testing.T) {
	for name, files := range map[string]map[string]string{"no directory": {"README.md": "x\n"}, "empty": nil} {
		_, c := projectsForge(t, files)
		if got, err := c.WorkflowList(context.Background(), code); err != nil || len(got) != 0 {
			t.Fatalf("%s: WorkflowList = %v, %v; want empty", name, got, err)
		}
	}
}

// A failing read or an answer that is not a listing fails the list.
func TestAWorkflowListThatCannotBeReadFails(t *testing.T) {
	f, c := projectsForge(t, nil)
	f.Fail("GET /api/v1/repos/sf/code/contents/.forgejo/workflows", http.StatusInternalServerError, `{"message":"boom"}`)
	if _, err := c.WorkflowList(context.Background(), code); err == nil {
		t.Fatal("WorkflowList of a failing forge succeeded")
	}

	f, c = projectsForge(t, nil)
	f.Handle("GET /api/v1/repos/sf/code/contents/.gitea/workflows", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"name":"ci.yml"}`))
	})
	if _, err := c.WorkflowList(context.Background(), code); err == nil || !strings.Contains(err.Error(), "forgejo workflows sf/code") {
		t.Fatalf("WorkflowList of an answer that is no listing = %v; want forgejo workflows sf/code", err)
	}
}

// The projects token sees a repository it may read; one it cannot see
// reads invisible, not failed, and a failing forge fails.
func TestARepositoryIsVisibleOnlyToATokenThatMayReadIt(t *testing.T) {
	f, c := projectsForge(t, nil)
	f.AddRepo("sf/secret", nil)
	ctx := context.Background()
	if ok, err := c.RepoVisible(ctx, code); err != nil || !ok {
		t.Fatalf("RepoVisible(sf/code) = %v, %v; want visible", ok, err)
	}
	for _, r := range []kernel.Repo{{Owner: "sf", Name: "secret"}, {Owner: "sf", Name: "gone"}} {
		if ok, err := c.RepoVisible(ctx, r); err != nil || ok {
			t.Fatalf("RepoVisible(%s) = %v, %v; want invisible", r, ok, err)
		}
	}
	f.Fail("GET /api/v1/repos/sf/code", http.StatusBadGateway, "")
	if ok, err := c.RepoVisible(ctx, code); err == nil || ok {
		t.Fatalf("RepoVisible of a failing forge = %v, %v; want an error", ok, err)
	}
}
