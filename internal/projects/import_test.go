package projects_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// A project with an import row is made by Forgejo's migrate of the GitHub
// repository as the site admin, never by the create. The seed adds only what
// the repository lacks, and a later registration migrates and seeds nothing.
func TestRegisterImportsFromGitHub(t *testing.T) {
	r := newImportRig(t, importOpts{source: importSource})
	r.register(t)
	want := map[string]any{"clone_addr": "https://github.com/acme/app.git", "auth_token": importToken, "repo_owner": "demo-app",
		"repo_name": "demo-app", "service": "github", "private": true, "mirror": false}
	if got := r.forge.Repo(registerRepo).Migrated; !reflect.DeepEqual(got, want) {
		t.Fatalf("migrate %v, want %v", got, want)
	}
	if r.count(migrateCall) != 1 || r.count(createCall) != 0 {
		t.Fatalf("calls %q: want one migrate by the admin and no create", r.forge.Calls())
	}
	r.wantImported(t)
	head := r.wantCommit(t, "Factory workflows", workflowFiles...)
	if got, want := r.forge.Parents(registerRepo, head), []string{r.gh.Branch(importRemote, "main")}; !slices.Equal(got, want) {
		t.Errorf("the workflows commit has parents %v, want the import's head %v", got, want)
	}
	calls := r.forge.Calls("POST")
	seed, protect := slices.Index(calls, contentsCall+" token "+projectsToken), slices.Index(calls, protectCall)
	if seed < 0 || protect < 0 || seed > protect {
		t.Errorf("workflows at %d, first protection at %d: %q", seed, protect, calls)
	}
	r.wantLines(t, "repository demo-app/demo-app: imported from acme/app",
		"seed: created "+head+": .forgejo/roll.sh, .forgejo/workflows/ci.yml, .forgejo/workflows/pr.yml, AGENTS.md from template mini")
	r.wantNoToken(t)

	r.log.Reset()
	if _, err := r.reg.Register(t.Context(), "demo-app", true); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if r.count(migrateCall) != 1 || r.count(contentsCall) != 1 {
		t.Fatalf("a second registration migrated %d and seeded %d times", r.count(migrateCall), r.count(contentsCall))
	}
}

// The delete rests on a second read just before it. A repository that no
// longer reads empty is left alone and nothing is copied until the next
// reconcile looks.
func TestImportLeftoverChangedBeforeTheDelete(t *testing.T) {
	for name, change := range map[string]func(r *importRig){
		"made anew": func(r *importRig) { r.backdate(0) },
		"pushed":    func(r *importRig) { r.forge.Commit(registerRepo, "main", "pushed", map[string]string{"x": "y\n"}) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newImportRig(t, importOpts{source: importSource})
			r.existing(nil)
			r.backdate(21 * time.Minute)
			var reads int
			r.forge.Before("GET /api/v1/repos/demo-app/demo-app", func(n int) {
				reads = n
				if n == 2 {
					change(r)
				}
			})
			want := r.mirror(t)
			if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil ||
				!strings.Contains(err.Error(), "registration: repository demo-app/demo-app: the repository changed while registration read it") {
				t.Fatalf("error %v\n%s", err, r.log)
			}
			if got := r.mirror(t); reads < 2 || r.count(deleteCall) != 0 || r.count(migrateCall) != 0 || !sameRow(got, want) {
				t.Fatalf("reads %d, deletes %d, migrates %d, import row %+v, want %+v", reads, r.count(deleteCall), r.count(migrateCall), got, want)
			}
		})
	}
}

// A GitHub repository whose default branch is not main gets main from it,
// as the default branch, before the workflows.
func TestImportedMasterGetsMain(t *testing.T) {
	r := newImportRig(t, importOpts{source: importSource, branch: "master"})
	r.register(t)
	master := r.gh.Branch(importRemote, "master")
	if got := r.forge.Repo(registerRepo).DefaultBranch; got != "main" {
		t.Errorf("default branch %q, want main", got)
	}
	head := r.wantCommit(t, "Factory workflows", workflowFiles...)
	if got := r.forge.Parents(registerRepo, head); !slices.Equal(got, []string{master}) {
		t.Errorf("the workflows commit has parents %v, want main made from master %v", got, master)
	}
}
