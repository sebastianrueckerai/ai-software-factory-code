package projects_test

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// A refused migrate leaves an empty repository and no seed, and the row says
// failed with the error cut and the token taken out. A reconcile deletes the
// leftover once it is old enough and migrates again.
func TestRegisterImportFailure(t *testing.T) {
	r := newImportRig(t, importOpts{source: importSource, refuse: true})
	_, err := r.reg.Register(t.Context(), "demo-app", false)
	const msg = `forgejo POST /api/v1/repos/migrate: status 500: {"message":"clone: https://oauth2:[token]@github.com/acme/app.git: authentication failed","url":"https://forgejo.example/api/swagger"}`
	if err == nil || !strings.Contains(err.Error(), "registration: repository demo-app/demo-app: "+msg) || r.reg.ReconcileError("demo-app") != err.Error() {
		t.Fatalf("registration error %v, reconcile error %q", err, r.reg.ReconcileError("demo-app"))
	}
	const state = `failed: forgejo POST /api/v1/repos/migrate: status 500: {"message":"clone: https://oauth2:[token]@github.com/acme/app.git: authe…`
	row := r.mirror(t)
	if row.Token != importToken || row.State != state || strings.TrimSpace(row.LastError) != msg || row.LastUpdate.IsZero() {
		t.Fatalf("import row: token kept %v, state %q, error %q, start %v\nwant state %q", row.Token == importToken, row.State, row.LastError, row.LastUpdate, state)
	}
	if repo := r.forge.Repo(registerRepo); repo == nil || len(r.forge.Branches(registerRepo)) != 0 || r.count(contentsCall) != 0 || r.count(createCall) != 0 {
		t.Fatalf("after a refused migrate: repository %v, branches %v, calls %q", repo != nil, r.forge.Branches(registerRepo), r.forge.Calls())
	}
	r.wantNoToken(t, err)

	reconcile := func() error { return r.reg.Reconcile(t.Context(), r.row(t)) }
	for i, migrates := range []int{2, 3} {
		if err := reconcile(); err == nil || !strings.Contains(err.Error(), "may still be copying") || r.count(migrateCall) != migrates-1 || r.count(deleteCall) != i {
			t.Fatalf("under 20 minutes, round %d: error %v, migrates %d, deletes %d", i, err, r.count(migrateCall), r.count(deleteCall))
		}
		r.backdate(21 * time.Minute)
		if i == 1 {
			r.gh.AddToken(importToken, "acme")
		}
		before := r.mirror(t).LastUpdate
		if err := reconcile(); err != nil {
			t.Fatalf("round %d: %v\n%s", i, err, r.log)
		}
		clusterEventually(t, "the copy ends", func() bool {
			m := r.mirror(t)
			return r.count(migrateCall) == migrates && m.LastUpdate.After(before) && (i == 0 && strings.HasPrefix(m.State, "failed") || i == 1 && strings.HasPrefix(m.State, "imported"))
		})
		if r.count(deleteCall) != i+1 || len(r.gh.Calls()) != 0 {
			t.Fatalf("round %d: deletes %d, GitHub calls %q", i, r.count(deleteCall), r.gh.Calls())
		}
	}
	r.register(t)
	r.wantImported(t)
	calls, lastDelete := r.forge.Calls("POST", "DELETE"), -1
	for i, c := range calls {
		if c == deleteCall {
			lastDelete = i
		}
	}
	if lastDelete < 0 || !slices.Contains(calls[lastDelete:], migrateCall) {
		t.Errorf("no migrate after the last delete: %q", calls)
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
// as the default branch, before the workflows; an empty one is seeded
// whole from the template as a new project is.
func TestImportedMain(t *testing.T) {
	t.Run("master", func(t *testing.T) {
		r := newImportRig(t, importOpts{source: importSource, branch: "master"})
		r.register(t)
		master := r.gh.Branch(importRemote, "master")
		if got := r.forge.Branch(registerRepo, "master"); got != master {
			t.Errorf("master %q, want the import's %q", got, master)
		}
		if got := r.forge.Repo(registerRepo).DefaultBranch; got != "main" {
			t.Errorf("default branch %q, want main", got)
		}
		head := r.wantCommit(t, "Factory workflows", workflowFiles...)
		if got := r.forge.Parents(registerRepo, head); !slices.Equal(got, []string{master}) {
			t.Errorf("the workflows commit has parents %v, want main made from master %v", got, master)
		}
		if !slices.Contains(r.forge.Calls("PATCH"), patchCall) {
			t.Errorf("the default branch was not set: %q", r.forge.Calls("PATCH"))
		}
	})
	t.Run("empty", func(t *testing.T) {
		r := newImportRig(t, importOpts{})
		r.register(t)
		r.wantImported(t)
		head := r.wantCommit(t, "Seed from template mini (registration)", slices.Sorted(maps.Keys(registerSeededFiles))...)
		if got := r.forge.Parents(registerRepo, head); len(got) != 0 {
			t.Errorf("the seed commit has parents %v, want the first commit", got)
		}
		if got := r.forge.Repo(registerRepo).DefaultBranch; got != "main" {
			t.Errorf("default branch %q, want main", got)
		}
		if slices.Contains(r.forge.Calls("PATCH"), patchCall) {
			t.Errorf("the default branch was set: %q", r.forge.Calls("PATCH"))
		}
	})
}

// A migrate that outlived its caller left the repository. The next
// registration takes a non-empty one as the import with no second migrate.
// An empty one made just now may still be copying, so the registration fails
// and seeds nothing.
func TestRegisterImportExists(t *testing.T) {
	t.Run("non-empty", func(t *testing.T) {
		r := newImportRig(t, importOpts{source: importSource})
		r.existing(importSource)
		r.register(t)
		if r.count(migrateCall) != 0 || r.count(createCall) != 0 {
			t.Fatalf("calls %q: want neither migrate nor create", r.forge.Calls())
		}
		r.wantImported(t)
		r.wantCommit(t, "Factory workflows", workflowFiles...)
	})
	t.Run("empty and young", func(t *testing.T) {
		r := newImportRig(t, importOpts{source: importSource})
		r.existing(nil)
		want := r.mirror(t)
		_, err := r.reg.Register(t.Context(), "demo-app", false)
		const msg = "registration: repository demo-app/demo-app: the repository exists, empty: a migrate of github.com/acme/app may still be copying; the next reconcile looks again"
		if err == nil || !strings.Contains(err.Error(), msg) || r.reg.ReconcileError("demo-app") != err.Error() {
			t.Fatalf("registration error %v, reconcile error %q", err, r.reg.ReconcileError("demo-app"))
		}
		if got := r.mirror(t); !sameRow(got, want) || got.State != "pending" {
			t.Fatalf("import row %+v, want %+v unchanged", got, want)
		}
		if r.count(migrateCall) != 0 || r.count(contentsCall) != 0 || r.count(createCall) != 0 || r.count(protectCall) != 0 {
			t.Fatalf("an empty repository: calls %q", r.forge.Calls())
		}
	})
}

// Mirror rows without an import, production's path: create, seed whole.
func TestRegisterMirrorsWithoutImport(t *testing.T) {
	r := newImportRig(t, importOpts{source: importSource})
	r.exec(t, "TRUNCATE project_mirrors")
	export := factoryd.Mirror{Project: "demo-app", Direction: factoryd.MirrorExport, Remote: importRemote, Username: "u", Token: "ghp-s3cret", State: "created"}
	if err := r.store.PutMirror(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	r.register(t)
	if r.count(migrateCall) != 0 || r.count(createCall) != 1 {
		t.Fatalf("calls %q: want the create and no migrate", r.forge.Calls())
	}
	r.wantCommit(t, "Seed from template mini (registration)", slices.Sorted(maps.Keys(registerSeededFiles))...)
}

// After a restart the row is read against Forgejo. A non-empty repository is
// the copy's and is imported. A young empty one waits. An older empty one is
// asked of GitHub once, and the answer decides to import, delete and copy
// again, or fail.
func TestRegisterImportAfterRestart(t *testing.T) {
	t.Run("a cut copy's states", func(t *testing.T) {
		r := newImportRig(t, importOpts{source: importSource, refuse: true})
		var copying factoryd.Mirror
		r.forge.Before("POST /api/v1/repos/migrate", func(int) { copying = r.mirror(t) })
		before := time.Now().Truncate(time.Second)
		if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil {
			t.Fatal("registration passed a refused migrate")
		}
		failed := r.mirror(t)
		if copying.LastUpdate.Before(before) || copying.LastUpdate.After(time.Now()) || copying.State != "copying since "+stamp(copying.LastUpdate) || copying.Token != importToken {
			t.Errorf("the row at the migrate: %+v, want copying since the migrate's start", copying)
		}
		if !strings.HasPrefix(failed.State, "failed: ") || !failed.LastUpdate.Equal(copying.LastUpdate) {
			t.Errorf("the row after it: %+v, want failed, with the start %v", failed, copying.LastUpdate)
		}
	})

	for _, c := range []struct {
		name     string
		ago      time.Duration
		empty    bool
		state    string // "T" is the copy's start
		ghEmpty  bool
		seed     string
		added    []string
		calls    int
		deletion bool
	}{
		{"nonempty over 20 minutes", 21 * time.Minute, false, "copying since T", false, "Factory workflows", workflowFiles, 0, false},
		{"nonempty under 20 minutes", 19 * time.Minute, false, "copying since T", false, "Factory workflows", workflowFiles, 0, false},
		{"nonempty just made", 2 * time.Minute, false, "copying since T", false, "Factory workflows", workflowFiles, 0, false},
		{"empty source", 21 * time.Minute, true, "copying since T", true, "Seed from template mini (registration)", slices.Sorted(maps.Keys(registerSeededFiles)), 1, false},
		{"pending, cut", 21 * time.Minute, true, "pending", false, "Factory workflows", workflowFiles, 1, true},
		{"copying, cut", 21 * time.Minute, true, "copying since T", false, "Factory workflows", workflowFiles, 1, true},
		{"failed", 21 * time.Minute, true, "failed: cut", false, "Factory workflows", workflowFiles, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := restarted(t, c.ago, c.empty, c.state, c.ghEmpty)
			r.register(t)
			migrates := map[bool]int{true: 1}[c.deletion]
			r.wantImported(t)
			if r.count(migrateCall) != migrates || len(r.gh.Calls()) != c.calls || (r.count(deleteCall) == 1) != c.deletion {
				t.Fatalf("migrates %d, GitHub calls %q, deletes %d", r.count(migrateCall), r.gh.Calls(), r.count(deleteCall))
			}
			r.wantCommit(t, c.seed, c.added...)
		})
	}

	t.Run("GitHub refuses", func(t *testing.T) {
		r := restarted(t, 21*time.Minute, true, "copying since T", false)
		if err := r.store.SetMirrorToken(t.Context(), "demo-app", factoryd.MirrorImport, "ghp_unknown"); err != nil {
			t.Fatal(err)
		}
		want := r.mirror(t)
		_, err := r.reg.Register(t.Context(), "demo-app", false)
		if err == nil || !strings.Contains(err.Error(), "GitHub answers 401 Unauthorized to the commits of acme/app") {
			t.Fatalf("error %v", err)
		}
		if got := r.mirror(t); !sameRow(got, want) || len(r.gh.Calls()) != 1 || r.count(migrateCall) != 0 || r.count(deleteCall) != 0 {
			t.Fatalf("import row %+v, want %+v; GitHub calls %q, migrates %d, deletes %d", got, want, r.gh.Calls(), r.count(migrateCall), r.count(deleteCall))
		}
	})

	for _, ago := range []time.Duration{2 * time.Minute, 19 * time.Minute} {
		t.Run("copying since "+ago.String(), func(t *testing.T) {
			r := restarted(t, ago, true, "copying since T", false)
			want := r.mirror(t)
			if err := r.reg.Reconcile(t.Context(), r.row(t)); err != nil || r.reg.ReconcileError("demo-app") != "" {
				t.Fatalf("reconcile error %v, %q", err, r.reg.ReconcileError("demo-app"))
			}
			line := "registration: repository demo-app/demo-app: copying github.com/acme/app since " + stamp(want.LastUpdate)
			r.wantLines(t, line)
			if got := r.mirror(t); !sameRow(got, want) || r.count(migrateCall) != 0 || r.count(contentsCall) != 0 || len(r.gh.Calls()) != 0 {
				t.Fatalf("import row %+v, want %+v unchanged; calls %q, GitHub calls %q", got, want, r.forge.Calls(), r.gh.Calls())
			}
			if _, err := r.reg.Register(t.Context(), "demo-app", false); err == nil || err.Error() != line {
				t.Fatalf("register-project's error %v, want %q", err, line)
			}
		})
	}
}

// restarted is the rig after a restart cut a copy ago: Forgejo's repository
// empty or the copy's, the row in state ("T" is the copy's start), GitHub's
// repository with its commit or without.
func restarted(t *testing.T, ago time.Duration, empty bool, state string, ghEmpty bool) *importRig {
	t.Helper()
	opts := importOpts{source: importSource}
	if ghEmpty {
		opts.source = nil
	}
	r := newImportRig(t, opts)
	if empty {
		r.existing(nil)
	} else {
		r.existing(importSource)
	}
	r.backdate(ago)
	started := time.Now().Add(-ago).Truncate(time.Minute)
	if state != "pending" {
		r.setRow(t, strings.ReplaceAll(state, "T", stamp(started)), started)
	}
	return r
}

// The copy runs beside the reconciles. A project's reconcile starts it and
// returns with the row copying, another project's reconcile is not blocked,
// and a second reconcile starts no second migrate.
func TestImportCopiesAside(t *testing.T) {
	r := newImportRig(t, importOpts{source: importSource})
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	r.forge.Before("POST /api/v1/repos/migrate", func(int) { <-gate })
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"demo-app"}); err != nil {
		t.Fatal(err)
	}
	reconcile := func(name string, wantErr bool) {
		t.Helper()
		p, ok, err := r.store.Project(t.Context(), name)
		if err != nil || !ok {
			t.Fatalf("%s: %v, %v", name, ok, err)
		}
		done := make(chan error, 1)
		go func() { done <- r.reg.Reconcile(t.Context(), p) }()
		select {
		case err := <-done:
			if (err != nil) != wantErr {
				t.Fatalf("%s's reconcile: %v", name, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s's reconcile still waits after 30 s", name)
		}
	}
	before := time.Now().Truncate(time.Second)
	reconcile("demo-app", false)
	row := r.mirror(t)
	if row.LastUpdate.Before(before) || row.LastUpdate.After(time.Now()) || row.State != "copying since "+stamp(row.LastUpdate) || row.Token != importToken || r.reg.ReconcileError("demo-app") != "" {
		t.Fatalf("during the copy: import row %+v, reconcile error %q", row, r.reg.ReconcileError("demo-app"))
	}
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"ai-software-factory-code"}); err != nil {
		t.Fatal(err)
	}
	reconcile("ai-software-factory-code", true) // its repositories are not on the fake: it fails, and returns
	reconcile("demo-app", false)
	release()
	r.register(t)
	if r.count(migrateCall) != 1 {
		t.Fatalf("%d migrates, want one", r.count(migrateCall))
	}
	r.wantImported(t)
	r.wantCommit(t, "Factory workflows", workflowFiles...)
	if got := r.reg.ReconcileError("demo-app"); got != "" {
		t.Errorf("reconcile error %q", got)
	}
	r.wantLines(t, "repository demo-app/demo-app: imported from acme/app")
}

// factoryd's stop cuts a running copy: its row stays copying, no failure
// written, no reconcile error, for the next start to read against Forgejo.
func TestImportCopyStopsWithFactoryd(t *testing.T) {
	r := newImportRig(t, importOpts{source: importSource})
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	r.forge.Before("POST /api/v1/repos/migrate", func(n int) {
		if n == 1 {
			<-gate
		}
	})
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"demo-app"}); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	if err := r.reg.Reconcile(ctx, r.row(t)); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	copying := r.mirror(t)
	clusterEventually(t, "the migrate arrives", func() bool { return r.count(migrateCall) == 1 })
	stop()
	clusterEventually(t, "the copy stops", func() bool {
		return strings.Contains(r.log.String(), "project demo-app: repository demo-app/demo-app: the copy of github.com/acme/app stopped with factoryd; its row stays copying\n")
	})
	if got := r.mirror(t); !sameRow(got, copying) || !strings.HasPrefix(got.State, "copying since ") || r.reg.ReconcileError("demo-app") != "" {
		t.Fatalf("after the stop: import row %+v, want %+v; reconcile error %q", got, copying, r.reg.ReconcileError("demo-app"))
	}
	r.register(t)
	if r.count(migrateCall) != 2 {
		t.Fatalf("%d migrates, want the stopped one and the next start's", r.count(migrateCall))
	}
	r.wantImported(t)
}

// An imported repository without deploy/ gets the template's deploy/ files,
// rendered, in the workflows' commit, "Factory workflows and manifests"; one
// with deploy/ keeps its own: "Factory workflows".
func TestImportedManifests(t *testing.T) {
	r := newImportRig(t, importOpts{source: map[string]string{"go.mod": "module app\n", ".forgejo/CODEOWNERS": "* @demo-app\n"}})
	r.register(t)
	r.wantCommit(t, "Factory workflows and manifests", slices.Sorted(maps.Keys(registerSeededFiles))...)

	r = newImportRig(t, importOpts{source: map[string]string{"go.mod": "module app\n", ".forgejo/CODEOWNERS": "* @demo-app\n", "deploy/k8s.yaml": "kind: Deployment\n"}})
	r.register(t)
	r.wantCommit(t, "Factory workflows", workflowFiles...)
}
