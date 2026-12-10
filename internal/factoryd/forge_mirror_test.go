package factoryd

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// memMirrors are mirror rows by project, recording each state set as
// "project direction: state | last error | last update".
type memMirrors struct {
	MirrorStore
	mu   sync.Mutex
	rows map[string]Mirror
	set  []string
}

func (m *memMirrors) MirrorToken(_ context.Context, project, direction string) (Mirror, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.rows[project+" "+direction]
	return row, ok, nil
}

func (m *memMirrors) SetMirrorState(_ context.Context, project, direction, state, lastError string, lastUpdate time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := "never"
	if !lastUpdate.IsZero() {
		at = lastUpdate.UTC().Format(time.RFC3339)
	}
	m.set = append(m.set, project+" "+direction+": "+state+" | "+lastError+" | "+at)
	if row, ok := m.rows[project+" "+direction]; ok {
		row.State, row.LastError, row.LastUpdate = state, lastError, lastUpdate
		m.rows[project+" "+direction] = row
	}
	return nil
}

func (m *memMirrors) SetMirrorToken(_ context.Context, project, direction, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if row, ok := m.rows[project+" "+direction]; ok {
		row.Token = token
		m.rows[project+" "+direction] = row
	}
	return nil
}

// importedProject is demo-app with a template holding the factory's
// workflows, roll script and conventions, a file under .forgejo/ that the
// GitHub repository has too, and files of its own.
func importedProject() Project {
	p := demoProject()
	p.Template = "ts-go"
	p.TemplateFiles = map[string]string{
		".forgejo/workflows/ci.yml":         "image: [[.Image]]\n",
		".forgejo/workflows/pr.yml":         "on: pull_request\n",
		".forgejo/roll.sh":                  "#!/bin/sh\n",
		".forgejo/CODEOWNERS":               "* @[[.Name]]\n",
		"AGENTS.md":                         "# [[.Name]]\n",
		"README.md":                         "# template\n",
		"deploy/staging/kustomization.yaml": "namespace: [[index .Namespaces \"deploy/staging\"]]\n",
	}
	return p
}

const importToken = "ghp_imp0rtT0ken"

// registered is the trailer block of a registration's commits.
const registered = "\n\nFactory-Role: registration\n"

// fakeGitHub answers GitHub's commits of a repository with status and
// body, recording each call as its path and query, and its Authorization.
type fakeGitHub struct {
	mu     sync.Mutex
	status int
	body   string
	calls  []string
}

// importRig is a registration of demo-app whose row imports acme/app,
// a GitHub repository with main, a CODEOWNERS and manifests of its own;
// GitHub shows its commits.
func importRig(t *testing.T) (*registerRig, *memMirrors) {
	rig := newRegisterRig(t)
	rig.store.m["demo-app"] = importedProject()
	mirrors := &memMirrors{rows: map[string]Mirror{"demo-app import": {Project: "demo-app", Direction: MirrorImport, Remote: "acme/app",
		Token: importToken, State: "pending"}}}
	rig.reg.Mirrors = mirrors
	rig.fj.source, rig.fj.sourceBranch = []string{"go.mod", "main.go", ".forgejo/CODEOWNERS", "deploy/base/kustomization.yaml"}, "main"
	gh := &fakeGitHub{status: http.StatusOK, body: `[{"sha":"1mp0rt"}]`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gh.mu.Lock()
		defer gh.mu.Unlock()
		gh.calls = append(gh.calls, r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		w.WriteHeader(gh.status)
		io.WriteString(w, gh.body)
	}))
	t.Cleanup(srv.Close)
	rig.reg.GitHub, rig.gh = &GitHub{API: srv.URL}, gh
	return rig, mirrors
}

const (
	githubCall = "/repos/acme/app/commits?per_page=1 Bearer " + importToken
	deleteRepo = "DELETE /api/v1/repos/demo-app/demo-app by basic sebastian"
	migrateAs  = "POST /api/v1/repos/migrate by basic sebastian"
)

var factoryWorkflows = map[string]string{".forgejo/workflows/ci.yml": "image: git.aisoftwarefactory.world/demo-app/demo-app\n",
	".forgejo/workflows/pr.yml": "on: pull_request\n", ".forgejo/roll.sh": "#!/bin/sh\n", "AGENTS.md": "# demo-app\n"}

// A project with an import row is made by Forgejo's migrate of the GitHub
// repository as the site admin, never by the create. The seed adds only what the
// repository lacks, and a later registration migrates and seeds nothing.
func TestRegisterImportsFromGitHub(t *testing.T) {
	rig, mirrors := importRig(t)
	ctx := context.Background()
	if _, err := rig.reg.Register(ctx, "demo-app", false); err != nil {
		t.Fatalf("%v\n%s", err, rig.logs)
	}
	want := map[string]any{"clone_addr": "https://github.com/acme/app.git", "auth_token": importToken, "repo_owner": "demo-app",
		"repo_name": "demo-app", "service": "github", "private": true, "mirror": false}
	if len(rig.fj.migrated) != 1 || !reflect.DeepEqual(rig.fj.migrated[0], want) {
		t.Fatalf("migrates %v, want one with %v", rig.fj.migrated, want)
	}
	if !slices.Contains(rig.fj.writes, "POST /api/v1/repos/migrate by basic sebastian") || slices.Contains(rig.fj.writes, "POST /api/v1/orgs/demo-app/repos by basic sebastian") {
		t.Fatalf("writes %q: want the migrate as the admin and no create", rig.fj.writes)
	}
	if row := mirrors.rows["demo-app import"]; row.Token != "" || !strings.HasPrefix(row.State, "imported ") {
		t.Fatalf("import row after the migrate: token %q, state %q", row.Token, row.State)
	}
	if len(rig.fj.seeds) != 1 {
		t.Fatalf("contents calls %+v, want one", rig.fj.seeds)
	}
	c := rig.fj.seeds[0]
	if !reflect.DeepEqual(c.files, factoryWorkflows) || c.branch != "main" || c.message != "Factory workflows"+registered || c.by != "token projects-tok" {
		t.Fatalf("commit %q on %q by %q with %q\nwant %q", c.message, c.branch, c.by, c.files, factoryWorkflows)
	}
	seed := slices.Index(rig.fj.writes, "POST /api/v1/repos/demo-app/demo-app/contents by token projects-tok")
	protect := slices.Index(rig.fj.writes, "POST /api/v1/repos/demo-app/demo-app/branch_protections by token projects-tok")
	if seed < 0 || protect < 0 || seed > protect {
		t.Fatalf("workflows at %d, first protection at %d: %v", seed, protect, rig.fj.writes)
	}
	for _, line := range []string{"repository demo-app/demo-app: imported from acme/app",
		"seed: created 5eed: .forgejo/roll.sh, .forgejo/workflows/ci.yml, .forgejo/workflows/pr.yml, AGENTS.md from template ts-go"} {
		if !strings.Contains(rig.logs.String(), "project demo-app: "+line+"\n") {
			t.Errorf("log lacks %q:\n%s", line, rig.logs)
		}
	}
	if _, err := rig.reg.Register(ctx, "demo-app", true); err != nil {
		t.Fatalf("%v\n%s", err, rig.logs)
	}
	if len(rig.fj.migrated) != 1 || len(rig.fj.seeds) != 1 {
		t.Fatalf("a second registration migrated %d and seeded %d times", len(rig.fj.migrated), len(rig.fj.seeds))
	}
	if strings.Contains(rig.logs.String(), importToken) {
		t.Fatalf("the token was logged:\n%s", rig.logs)
	}
}

// A refused migrate leaves an empty repository and no seed, and the row says
// failed with the error cut and the token taken out. A reconcile deletes the
// leftover once it is old enough and migrates again.
func TestRegisterImportFailure(t *testing.T) {
	rig, mirrors := importRig(t)
	rig.fj.migrateFail = `{"message":"clone: https://oauth2:` + importToken + `@github.com/acme/app.git: authentication failed"}`
	ctx := context.Background()
	_, err := rig.reg.Register(ctx, "demo-app", false)
	const msg = `forgejo POST /api/v1/repos/migrate: status 500: {"message":"clone: https://oauth2:[token]@github.com/acme/app.git: authentication failed"}`
	if err == nil || !strings.Contains(err.Error(), "registration: repository demo-app/demo-app: "+msg) || rig.reg.ReconcileError("demo-app") != err.Error() {
		t.Fatalf("registration error %v, reconcile error %q", err, rig.reg.ReconcileError("demo-app"))
	}
	row := mirrors.rows["demo-app import"]
	const state = `failed: forgejo POST /api/v1/repos/migrate: status 500: {"message":"clone: https://oauth2:[token]@github.com/acme/app.git: authe…`
	if row.Token != importToken || row.State != state || row.LastError != msg || row.LastUpdate.IsZero() {
		t.Fatalf("import row: token kept %v, state %q, error %q, start %v\nwant state %q", row.Token == importToken, row.State, row.LastError, row.LastUpdate, state)
	}
	if !rig.fj.repo || len(rig.fj.branches) != 0 || len(rig.fj.seeds) != 0 || slices.Contains(rig.fj.writes, "POST /api/v1/orgs/demo-app/repos by basic sebastian") {
		t.Fatalf("after a refused migrate: repository %v, branches %v, seeds %d, writes %q", rig.fj.repo, rig.fj.branches, len(rig.fj.seeds), rig.fj.writes)
	}
	if strings.Contains(rig.logs.String(), importToken) || strings.Contains(err.Error(), importToken) {
		t.Fatalf("the token was logged:\n%s", rig.logs)
	}
	reconcile := func() error {
		err := rig.reg.Reconcile(ctx, rig.store.m["demo-app"])
		rig.reg.copies.Wait()
		return err
	}
	deletes := func() int {
		return len(slices.DeleteFunc(slices.Clone(rig.fj.writes), func(w string) bool { return w != deleteRepo }))
	}
	afterDelete := func() []string {
		for i := len(rig.fj.writes) - 1; i >= 0; i-- {
			if rig.fj.writes[i] == deleteRepo {
				return rig.fj.writes[i:]
			}
		}
		return nil
	}
	for i, migrates := range []int{2, 3} {
		if err := reconcile(); err == nil || !strings.Contains(err.Error(), "may still be copying") || len(rig.fj.migrated) != migrates-1 || deletes() != i {
			t.Fatalf("under 20 minutes, round %d: error %v, migrates %d, deletes %d", i, err, len(rig.fj.migrated), deletes())
		}
		rig.fj.created = time.Now().Add(-21 * time.Minute)
		if i == 1 {
			rig.fj.migrateFail = ""
		}
		if err := reconcile(); err != nil {
			t.Fatalf("round %d: %v\n%s", i, err, rig.logs)
		}
		if len(rig.fj.migrated) != migrates || deletes() != i+1 || len(rig.gh.calls) != 0 || !slices.Contains(afterDelete(), migrateAs) {
			t.Fatalf("round %d: migrates %d, deletes %d, GitHub calls %q, writes %q", i, len(rig.fj.migrated), deletes(), rig.gh.calls, rig.fj.writes)
		}
	}
	if row := mirrors.rows["demo-app import"]; row.Token != "" || !strings.HasPrefix(row.State, "imported ") {
		t.Fatalf("the last retry: token %q, state %q", row.Token, row.State)
	}
}

// The delete rests on a second read just before it. A repository that no longer
// reads empty is left alone and nothing is copied until the next reconcile looks.
func TestImportLeftoverChangedBeforeTheDelete(t *testing.T) {
	for name, change := range map[string]func(*forgejoState){
		"made anew": func(s *forgejoState) { s.created = time.Now() },
		"pushed":    func(s *forgejoState) { s.branches["main"] = "pu5h" },
	} {
		rig, mirrors := importRig(t)
		rig.fj.repo, rig.fj.created = true, time.Now().Add(-21*time.Minute)
		reads := 0
		rig.fj.repoRead = func() {
			if reads++; reads == 2 {
				change(rig.fj)
			}
		}
		want := mirrors.rows["demo-app import"]
		err := rig.reg.Reconcile(context.Background(), rig.store.m["demo-app"])
		if err == nil || !strings.Contains(err.Error(), "registration: repository demo-app/demo-app: the repository changed while registration read it") ||
			reads != 2 || slices.Contains(rig.fj.writes, deleteRepo) || len(rig.fj.migrated) != 0 || mirrors.rows["demo-app import"] != want {
			t.Fatalf("%s: error %v, reads %d, writes %q, migrates %d, import row %+v", name, err, reads, rig.fj.writes, len(rig.fj.migrated), mirrors.rows["demo-app import"])
		}
	}
}

// A GitHub repository whose default branch is not main gets main from it,
// as the default branch, before the workflows; an empty one is seeded
// whole from the template as a new project is.
func TestImportedMain(t *testing.T) {
	all := map[string]string{"README.md": "# template\n", "deploy/staging/kustomization.yaml": "namespace: demo-staging\n", ".forgejo/CODEOWNERS": "* @demo-app\n"}
	maps.Copy(all, factoryWorkflows)
	for _, c := range []struct {
		name, branch, message, head string
		source                      []string
		want                        map[string]string
	}{
		{"master", "master", "Factory workflows" + registered, "1mp0rt", []string{"go.mod", ".forgejo/CODEOWNERS", "deploy/base/kustomization.yaml"}, factoryWorkflows},
		{"empty", "main", "Seed from template ts-go (registration)" + registered, "5eed", nil, all},
	} {
		rig, _ := importRig(t)
		rig.fj.source, rig.fj.sourceBranch = c.source, c.branch
		if _, err := rig.reg.Register(context.Background(), "demo-app", false); err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, rig.logs)
		}
		if len(rig.fj.seeds) != 1 || !reflect.DeepEqual(rig.fj.seeds[0].files, c.want) || rig.fj.seeds[0].message != c.message || rig.fj.seeds[0].branch != "main" {
			t.Fatalf("%s: commits %+v, want %q with %q", c.name, rig.fj.seeds, c.message, c.want)
		}
		if rig.fj.defaultBranch != "main" || rig.fj.branches[c.branch] != c.head {
			t.Errorf("%s: default branch %q, branches %v", c.name, rig.fj.defaultBranch, rig.fj.branches)
		}
		patched := slices.Contains(rig.fj.writes, "PATCH /api/v1/repos/demo-app/demo-app by token projects-tok")
		if patched != (c.name == "master") {
			t.Errorf("%s: default branch set %v: %q", c.name, patched, rig.fj.writes)
		}
	}
}

// A migrate that outlived its caller left the repository. The next registration
// takes a non-empty one as the import with no second migrate. An empty one made
// just now may still be copying, so the registration fails and seeds nothing.
func TestRegisterImportExists(t *testing.T) {
	rig, mirrors := importRig(t)
	rig.fj.repo, rig.fj.defaultBranch, rig.fj.branches["main"] = true, "main", "1mp0rt"
	for _, f := range rig.fj.source {
		rig.fj.files[f] = true
	}
	if _, err := rig.reg.Register(context.Background(), "demo-app", false); err != nil {
		t.Fatalf("%v\n%s", err, rig.logs)
	}
	if len(rig.fj.migrated) != 0 || slices.Contains(rig.fj.writes, "POST /api/v1/orgs/demo-app/repos by basic sebastian") {
		t.Fatalf("migrates %v, writes %q: want neither migrate nor create", rig.fj.migrated, rig.fj.writes)
	}
	if row := mirrors.rows["demo-app import"]; row.Token != "" || !strings.HasPrefix(row.State, "imported ") {
		t.Fatalf("import row: token %q, state %q", row.Token, row.State)
	}
	if len(rig.fj.seeds) != 1 || !reflect.DeepEqual(rig.fj.seeds[0].files, factoryWorkflows) || rig.fj.seeds[0].message != "Factory workflows"+registered || rig.fj.seeds[0].branch != "main" {
		t.Fatalf("commits %+v, want one \"Factory workflows\" with %q", rig.fj.seeds, factoryWorkflows)
	}

	rig, mirrors = importRig(t)
	rig.fj.repo, rig.fj.created = true, time.Now()
	_, err := rig.reg.Register(context.Background(), "demo-app", false)
	const msg = "registration: repository demo-app/demo-app: the repository exists, empty: a migrate of github.com/acme/app may still be copying; the next reconcile looks again"
	if err == nil || !strings.Contains(err.Error(), msg) || rig.reg.ReconcileError("demo-app") != err.Error() {
		t.Fatalf("registration error %v, reconcile error %q", err, rig.reg.ReconcileError("demo-app"))
	}
	want := Mirror{Project: "demo-app", Direction: MirrorImport, Remote: "acme/app", Token: importToken, State: "pending"}
	if row := mirrors.rows["demo-app import"]; row != want || len(mirrors.set) != 0 {
		t.Fatalf("import row %+v, states set %q; want %+v unchanged", row, mirrors.set, want)
	}
	if len(rig.fj.migrated) != 0 || len(rig.fj.seeds) != 0 || slices.Contains(rig.fj.writes, "POST /api/v1/orgs/demo-app/repos by basic sebastian") ||
		slices.Contains(rig.fj.writes, "POST /api/v1/repos/demo-app/demo-app/branch_protections by token projects-tok") {
		t.Fatalf("an empty repository: migrates %v, seeds %d, writes %q", rig.fj.migrated, len(rig.fj.seeds), rig.fj.writes)
	}
}

// Mirror rows without an import, production's path: create, seed whole.
func TestRegisterMirrorsWithoutImport(t *testing.T) {
	rig := newRegisterRig(t)
	rig.store.m["demo-app"] = importedProject()
	rig.reg.Mirrors = &memMirrors{rows: map[string]Mirror{"demo-app export": {Project: "demo-app", Direction: MirrorExport, Remote: "acme/app",
		Username: "u", Token: "ghp-s3cret", State: "created"}}}
	if _, err := rig.reg.Register(context.Background(), "demo-app", false); err != nil {
		t.Fatalf("%v\n%s", err, rig.logs)
	}
	if len(rig.fj.migrated) != 0 || !slices.Contains(rig.fj.writes, "POST /api/v1/orgs/demo-app/repos by basic sebastian") {
		t.Fatalf("migrates %v, writes %q: want the create and no migrate", rig.fj.migrated, rig.fj.writes)
	}
	want := map[string]string{"README.md": "# template\n", "deploy/staging/kustomization.yaml": "namespace: demo-staging\n", ".forgejo/CODEOWNERS": "* @demo-app\n"}
	maps.Copy(want, factoryWorkflows)
	if len(rig.fj.seeds) != 1 || rig.fj.seeds[0].message != "Seed from template ts-go (registration)"+registered || rig.fj.seeds[0].branch != "main" || !reflect.DeepEqual(rig.fj.seeds[0].files, want) {
		t.Fatalf("commits %+v, want one seed with %q", rig.fj.seeds, want)
	}
}

// After a restart the row is read against Forgejo. A non-empty repository is the
// copy's and is imported. A young empty one waits. An older empty one is asked of
// GitHub once, and the answer decides to import, delete and copy again, or fail.
func TestRegisterImportAfterRestart(t *testing.T) {
	rig, mirrors := importRig(t)
	rig.fj.migrateFail = `{"message":"cut"}`
	before := time.Now().Truncate(time.Second)
	if _, err := rig.reg.Register(context.Background(), "demo-app", false); err == nil || len(mirrors.set) != 2 {
		t.Fatalf("registration error %v, states set %q", err, mirrors.set)
	}
	state, at, _ := strings.Cut(strings.TrimPrefix(mirrors.set[0], "demo-app import: "), " |  | ")
	if start, err := time.Parse(time.RFC3339, at); err != nil || start.Before(before) || start.After(time.Now()) ||
		state != "copying since "+start.Format("2006-01-02 15:04")+" UTC" || !strings.HasPrefix(mirrors.set[1], "demo-app import: failed: ") ||
		!strings.HasSuffix(mirrors.set[1], " | "+at) {
		t.Fatalf("states set %q: want copying since the migrate's start, then failed with it", mirrors.set)
	}

	all := map[string]string{"README.md": "# template\n", "deploy/staging/kustomization.yaml": "namespace: demo-staging\n", ".forgejo/CODEOWNERS": "* @demo-app\n"}
	maps.Copy(all, factoryWorkflows)
	started := func(ago time.Duration, empty bool, state string, github int) (*registerRig, *memMirrors, Mirror) {
		rig, mirrors := importRig(t)
		rig.fj.repo, rig.fj.created, rig.gh.status = true, time.Now().Add(-ago), github
		if github == http.StatusConflict {
			rig.gh.body = `{"message":"Git Repository is empty."}`
		}
		if !empty {
			rig.fj.defaultBranch, rig.fj.branches["main"] = "main", "1mp0rt"
			for _, f := range rig.fj.source {
				rig.fj.files[f] = true
			}
		}
		row := mirrors.rows["demo-app import"]
		if state != "pending" {
			row.LastUpdate = rig.fj.created
		}
		row.State = strings.ReplaceAll(state, "T", row.LastUpdate.UTC().Format("2006-01-02 15:04 UTC"))
		mirrors.rows["demo-app import"] = row
		return rig, mirrors, row
	}
	for _, c := range []struct {
		ago      time.Duration
		empty    bool
		state    string
		github   int
		seed     string
		files    map[string]string
		calls    int
		deletion bool
	}{
		{21 * time.Minute, false, "copying since T", http.StatusOK, "Factory workflows" + registered, factoryWorkflows, 0, false},
		{19 * time.Minute, false, "copying since T", http.StatusOK, "Factory workflows" + registered, factoryWorkflows, 0, false},
		{2 * time.Minute, false, "copying since T", http.StatusOK, "Factory workflows" + registered, factoryWorkflows, 0, false},
		{21 * time.Minute, true, "copying since T", http.StatusConflict, "Seed from template ts-go (registration)" + registered, all, 1, false},
		{21 * time.Minute, true, "pending", http.StatusOK, "Factory workflows" + registered, factoryWorkflows, 1, true},
		{21 * time.Minute, true, "copying since T", http.StatusOK, "Factory workflows" + registered, factoryWorkflows, 1, true},
		{21 * time.Minute, true, "failed: cut", http.StatusConflict, "Factory workflows" + registered, factoryWorkflows, 0, true},
	} {
		rig, mirrors, _ := started(c.ago, c.empty, c.state, c.github)
		if _, err := rig.reg.Register(context.Background(), "demo-app", false); err != nil {
			t.Fatalf("%q %v ago, empty %v: %v\n%s", c.state, c.ago, c.empty, err, rig.logs)
		}
		migrates := map[bool]int{true: 1}[c.deletion]
		if row := mirrors.rows["demo-app import"]; len(rig.fj.migrated) != migrates || row.Token != "" || !strings.HasPrefix(row.State, "imported ") ||
			len(rig.gh.calls) != c.calls || slices.Contains(rig.fj.writes, deleteRepo) != c.deletion {
			t.Fatalf("%q %v ago, empty %v: migrates %d, import row token %q, state %q, GitHub calls %q, writes %q",
				c.state, c.ago, c.empty, len(rig.fj.migrated), row.Token, row.State, rig.gh.calls, rig.fj.writes)
		}
		if len(rig.fj.seeds) != 1 || rig.fj.seeds[0].message != c.seed || rig.fj.seeds[0].branch != "main" || !reflect.DeepEqual(rig.fj.seeds[0].files, c.files) {
			t.Fatalf("%q %v ago, empty %v: commits %+v, want one %q with %q", c.state, c.ago, c.empty, rig.fj.seeds, c.seed, c.files)
		}
	}

	rig, mirrors, want := started(21*time.Minute, true, "copying since T", http.StatusUnauthorized)
	err := rig.reg.Reconcile(context.Background(), rig.store.m["demo-app"])
	if row := mirrors.rows["demo-app import"]; err == nil || !strings.Contains(err.Error(), "GitHub answers 401 Unauthorized to the commits of acme/app") ||
		row != want || len(mirrors.set) != 0 || len(rig.gh.calls) != 1 || len(rig.fj.migrated) != 0 || slices.Contains(rig.fj.writes, deleteRepo) {
		t.Fatalf("GitHub refusing: error %v, import row %+v, states set %q, GitHub calls %q, migrates %d, writes %q",
			err, row, mirrors.set, rig.gh.calls, len(rig.fj.migrated), rig.fj.writes)
	}

	for _, ago := range []time.Duration{2 * time.Minute, 19 * time.Minute} {
		rig, mirrors, want := started(ago, true, "copying since T", http.StatusOK)
		if err := rig.reg.Reconcile(context.Background(), rig.store.m["demo-app"]); err != nil || rig.reg.ReconcileError("demo-app") != "" {
			t.Fatalf("started %v ago: reconcile error %v, %q", ago, err, rig.reg.ReconcileError("demo-app"))
		}
		line := "registration: repository demo-app/demo-app: copying github.com/acme/app since " + want.LastUpdate.UTC().Format("2006-01-02 15:04 UTC")
		if row := mirrors.rows["demo-app import"]; row != want || len(mirrors.set) != 0 || len(rig.fj.migrated) != 0 || len(rig.fj.seeds) != 0 ||
			len(rig.gh.calls) != 0 || !strings.Contains(rig.logs.String(), "project demo-app: "+line+"\n") {
			t.Fatalf("started %v ago: import row %+v, states set %q, migrates %d, seeds %d, GitHub calls %q; want %+v unchanged, none set, the line %q\n%s",
				ago, row, mirrors.set, len(rig.fj.migrated), len(rig.fj.seeds), rig.gh.calls, want, line, rig.logs)
		}
		if _, err := rig.reg.Register(context.Background(), "demo-app", false); err == nil || err.Error() != line {
			t.Fatalf("started %v ago: register-project's error %v, want %q", ago, err, line)
		}
	}
}

// The copy runs beside the reconciles. A project's reconcile starts it and returns
// with the row copying, another project's reconcile is not blocked, and a second
// reconcile starts no second migrate.
func TestImportCopiesAside(t *testing.T) {
	rig, mirrors := importRig(t)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	rig.fj.migrateGate = gate
	rig.store.m["other"] = Project{Name: "other", Repository: "other/other", Objects: policy.ObjectsFactory, File: true,
		PullToken: "pull", GitToken: "git", MergeToken: "merge", GateToken: "gate", ChatToken: "chat"}
	ctx := context.Background()
	reconcile := func(name string) {
		t.Helper()
		p, done := rig.store.m[name], make(chan error, 1)
		go func() { done <- rig.reg.Reconcile(ctx, p) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s's reconcile: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s's reconcile still waits after 5 s", name)
		}
	}
	before := time.Now().Truncate(time.Second)
	reconcile("demo-app")
	row, _, _ := mirrors.MirrorToken(ctx, "demo-app", MirrorImport)
	if row.LastUpdate.Before(before) || row.LastUpdate.After(time.Now()) || row.State != "copying since "+row.LastUpdate.UTC().Format("2006-01-02 15:04")+" UTC" ||
		row.Token != importToken || rig.reg.ReconcileError("demo-app") != "" {
		t.Fatalf("during the copy: import row %+v, reconcile error %q", row, rig.reg.ReconcileError("demo-app"))
	}
	reconcile("other")
	reconcile("demo-app")
	release()
	rig.reg.copies.Wait()
	if row := mirrors.rows["demo-app import"]; len(rig.fj.migrated) != 1 || row.Token != "" || !strings.HasPrefix(row.State, "imported ") {
		t.Fatalf("after the copy: migrates %d, import row token %q, state %q", len(rig.fj.migrated), row.Token, row.State)
	}
	if len(rig.fj.seeds) != 1 || rig.fj.seeds[0].message != "Factory workflows"+registered || rig.reg.ReconcileError("demo-app") != "" {
		t.Fatalf("after the copy: commits %+v, reconcile error %q\n%s", rig.fj.seeds, rig.reg.ReconcileError("demo-app"), rig.logs)
	}
	for _, line := range []string{"project other: repository other/other: " + string(Waiting),
		"project demo-app: repository demo-app/demo-app: imported from acme/app"} {
		if !strings.Contains(rig.logs.String(), line+"\n") {
			t.Errorf("log lacks %q:\n%s", line, rig.logs)
		}
	}
}

// factoryd's stop cuts a running copy: its row stays copying, no failure
// written, no reconcile error, for the next start to read against Forgejo.
func TestImportCopyStopsWithFactoryd(t *testing.T) {
	rig, mirrors := importRig(t)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	rig.fj.migrateGate = gate
	ctx, stop := context.WithCancel(context.Background())
	if err := rig.reg.Reconcile(ctx, rig.store.m["demo-app"]); err != nil {
		t.Fatalf("%v\n%s", err, rig.logs)
	}
	copying, _, _ := mirrors.MirrorToken(ctx, "demo-app", MirrorImport)
	stop()
	rig.reg.copies.Wait()
	const line = "project demo-app: repository demo-app/demo-app: the copy of github.com/acme/app stopped with factoryd; its row stays copying\n"
	if row := mirrors.rows["demo-app import"]; !strings.HasPrefix(row.State, "copying since ") || row != copying || len(mirrors.set) != 1 ||
		rig.reg.ReconcileError("demo-app") != "" || !strings.Contains(rig.logs.String(), line) {
		t.Fatalf("after the stop: import row %+v, states set %q, reconcile error %q\n%s", row, mirrors.set, rig.reg.ReconcileError("demo-app"), rig.logs)
	}
	if _, running := rig.reg.copying.Load("demo-app"); running {
		t.Fatal("the stopped copy still counts as running")
	}
}

// An imported repository without deploy/ gets the template's deploy/
// files, rendered, in the workflows' commit, "Factory workflows and
// manifests"; one with deploy/ keeps its own: "Factory workflows".
func TestImportedManifests(t *testing.T) {
	withManifests := map[string]string{"deploy/base/kustomization.yaml": "resources: [deployment.yaml]\n",
		"deploy/base/deployment.yaml":       "image: git.aisoftwarefactory.world/demo-app/demo-app\n",
		"deploy/staging/kustomization.yaml": "namespace: demo-staging\n"}
	maps.Copy(withManifests, factoryWorkflows)
	for _, c := range []struct {
		source  []string
		message string
		want    map[string]string
	}{
		{[]string{"go.mod", ".forgejo/CODEOWNERS"}, "Factory workflows and manifests" + registered, withManifests},
		{[]string{"go.mod", ".forgejo/CODEOWNERS", "deploy/k8s.yaml"}, "Factory workflows" + registered, factoryWorkflows},
	} {
		rig, _ := importRig(t)
		files := rig.store.m["demo-app"].TemplateFiles
		files["deploy/base/kustomization.yaml"], files["deploy/base/deployment.yaml"] = "resources: [deployment.yaml]\n", "image: [[.Image]]\n"
		rig.fj.source = c.source
		if _, err := rig.reg.Register(context.Background(), "demo-app", false); err != nil {
			t.Fatalf("%v\n%s", err, rig.logs)
		}
		if len(rig.fj.seeds) != 1 || rig.fj.seeds[0].message != c.message || !reflect.DeepEqual(rig.fj.seeds[0].files, c.want) {
			t.Fatalf("source %q: commits %+v, want one %q with %q", c.source, rig.fj.seeds, c.message, c.want)
		}
	}
}

// infraReads answers the reads of the infra repository sf/infra, whose
// configuration is directory factory of main, by path and query: a
// string answer is the body, a number the status; any other path is a
// 404. It records each read as "<path> <Authorization>".
func infraReads(t *testing.T, answers map[string]any) (*ForgejoConfig, func() []string) {
	var mu sync.Mutex
	var reads []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		reads = append(reads, req.URL.RequestURI()+" "+req.Header.Get("Authorization"))
		mu.Unlock()
		switch a := answers[req.URL.RequestURI()].(type) {
		case string:
			io.WriteString(w, a)
		case int:
			http.Error(w, "boom", a)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	return &ForgejoConfig{Forgejo: &Forgejo{BaseURL: srv.URL}, Token: "config-tok", Repo: Repo{"sf", "infra"}, Branch: "main", Dir: "factory"},
		func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(reads)
		}
}

// putAged puts each row, deleted again at the test's end, and backdates
// its last write by 30 days.
func putAged(t *testing.T, s *PGStore, rows []Mirror) {
	ctx := context.Background()
	for _, m := range rows {
		if err := s.PutMirror(ctx, m); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.DeleteMirror(ctx, m.Project, m.Direction) })
		if _, err := s.db.ExecContext(ctx, `UPDATE project_mirrors SET updated_at = now() - interval '30 days' WHERE project = $1 AND direction = $2`,
			m.Project, m.Direction); err != nil {
			t.Fatal(err)
		}
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). The poll reads the
// infra pull request each import row records. A closed unmerged one deletes the
// row and its token. An open one, or one Forgejo does not answer for, keeps it.
func TestPollDeletesImportsOfClosedFilings(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	logs := captureLog(t)
	infra, reads := infraReads(t, map[string]any{
		"/api/v1/repos/sf/infra/pulls/11":                                       `{"number":11,"state":"closed","merged":false}`,
		"/api/v1/repos/sf/infra/pulls/12":                                       `{"number":12,"state":"open","merged":false}`,
		"/api/v1/repos/sf/infra/pulls/13":                                       `{"number":13,"state":"closed","merged":true}`,
		"/api/v1/repos/sf/infra/contents/factory/projects/merged.yaml?ref=main": `{"name":"merged.yaml"}`,
		"/api/v1/repos/sf/infra/pulls/14":                                       http.StatusInternalServerError,
	})
	rows := []struct {
		m    Mirror
		gone bool
	}{
		{Mirror{Project: "closed", Direction: MirrorImport, Remote: "acme/closed", Token: "ghp_cl0sedT0ken", State: "pending", PR: 11}, true},
		{Mirror{Project: "closed", Direction: MirrorExport, Remote: "acme/closed", Username: "u", Token: "ghp-exp0rt", State: "created"}, false},
		{Mirror{Project: "open", Direction: MirrorImport, Remote: "acme/open", Token: "ghp_0penT0ken", State: "pending", PR: 12}, false},
		{Mirror{Project: "merged", Direction: MirrorImport, Remote: "acme/merged", State: "pending", PR: 13}, false},
		{Mirror{Project: "unread", Direction: MirrorImport, Remote: "acme/unread", State: "pending", PR: 14}, false},
		{Mirror{Project: "unlinked", Direction: MirrorImport, Remote: "acme/unlinked", State: "pending"}, false},
		{Mirror{Project: "filed", Direction: MirrorImport, Remote: "acme/filed", State: "pending", PR: 11}, false},
		{Mirror{Project: "done", Direction: MirrorImport, Remote: "acme/done", State: "imported 2026-10-01 10:00 UTC", PR: 11}, false},
	}
	var ms []Mirror
	for _, r := range rows {
		ms = append(ms, r.m)
	}
	putAged(t, s, ms)
	r := &Registrar{Store: &memProjects{m: map[string]Project{"filed": {Name: "filed", File: true}}}, Mirrors: s, Infra: infra}
	r.poll(ctx)
	for _, row := range rows {
		if _, ok, err := s.Mirror(ctx, row.m.Project, row.m.Direction); err != nil || ok == row.gone {
			t.Errorf("%s %s row kept %v, %v; want %v", row.m.Project, row.m.Direction, ok, err, !row.gone)
		}
	}
	const pulls = "/api/v1/repos/sf/infra/pulls/"
	if want := []string{pulls + "11 token config-tok", pulls + "13 token config-tok",
		"/api/v1/repos/sf/infra/contents/factory/projects/merged.yaml?ref=main token config-tok", pulls + "12 token config-tok",
		pulls + "14 token config-tok"}; !slices.Equal(reads(), want) {
		t.Errorf("Forgejo reads %q, want %q", reads(), want)
	}
	lines := []string{"project closed: import row of github.com/acme/closed deleted: sf/infra#11 closed unmerged\n",
		"project unlinked: import row of github.com/acme/unlinked kept: it records no pull request on sf/infra, so none tells its filing merged or closed\n",
		"project unread: import row of github.com/acme/unread kept: sf/infra#14 unread: "}
	for _, line := range lines {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("log lacks %q", line)
		}
	}
	if strings.Count(logs.String(), "import row") != 3 || strings.Contains(logs.String(), "T0ken") || strings.Contains(logs.String(), "exp0rt") {
		t.Fatalf("log:\n%s\nwant only the lines %q, no token", logs, lines)
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). A filing whose pull
// request merged but whose file main no longer holds was undone, so the poll
// deletes its import row. A merged filing whose file main holds keeps its row.
func TestPollDeletesImportsOfUndoneFilings(t *testing.T) {
	s, ctx := chatStore(t), context.Background()
	logs := captureLog(t)
	const contents = "/api/v1/repos/sf/infra/contents/factory/projects/"
	infra, reads := infraReads(t, map[string]any{
		"/api/v1/repos/sf/infra/pulls/21":     `{"number":21,"state":"closed","merged":true}`,
		"/api/v1/repos/sf/infra/pulls/22":     `{"number":22,"state":"closed","merged":true}`,
		"/api/v1/repos/sf/infra/pulls/23":     `{"number":23,"state":"closed","merged":true}`,
		"/api/v1/repos/sf/infra/pulls/24":     `{"number":24,"state":"closed","merged":true}`,
		contents + "loading.yaml?ref=main":    `{"name":"loading.yaml"}`,
		contents + "unreadable.yaml?ref=main": http.StatusInternalServerError,
	})
	rows := []struct {
		m    Mirror
		gone bool
	}{
		{Mirror{Project: "undone", Direction: MirrorImport, Remote: "acme/undone", Token: "ghp_und0neT0ken", State: "pending", PR: 21}, true},
		{Mirror{Project: "cut", Direction: MirrorImport, Remote: "acme/cut", Token: "ghp_cutT0ken", State: "copying since 2026-10-01 10:00 UTC", PR: 22}, true},
		{Mirror{Project: "loading", Direction: MirrorImport, Remote: "acme/loading", Token: "ghp_l0adingT0ken", State: "pending", PR: 23}, false},
		{Mirror{Project: "unreadable", Direction: MirrorImport, Remote: "acme/unreadable", State: "pending", PR: 24}, false},
	}
	var ms []Mirror
	for _, r := range rows {
		ms = append(ms, r.m)
	}
	putAged(t, s, ms)
	r := &Registrar{Store: &memProjects{m: map[string]Project{"cut": {Name: "cut"}}}, Mirrors: s, Infra: infra}
	r.poll(ctx)
	for _, row := range rows {
		if _, ok, err := s.Mirror(ctx, row.m.Project, row.m.Direction); err != nil || ok == row.gone {
			t.Errorf("%s row kept %v, %v; want %v", row.m.Project, ok, err, !row.gone)
		}
	}
	const pulls = "/api/v1/repos/sf/infra/pulls/"
	if want := []string{pulls + "22 token config-tok", contents + "cut.yaml?ref=main token config-tok",
		pulls + "23 token config-tok", contents + "loading.yaml?ref=main token config-tok",
		pulls + "21 token config-tok", contents + "undone.yaml?ref=main token config-tok",
		pulls + "24 token config-tok", contents + "unreadable.yaml?ref=main token config-tok"}; !slices.Equal(reads(), want) {
		t.Errorf("Forgejo reads %q, want %q", reads(), want)
	}
	lines := []string{"project cut: import row of github.com/acme/cut deleted: sf/infra#22 merged, and main no longer holds projects/cut.yaml\n",
		"project undone: import row of github.com/acme/undone deleted: sf/infra#21 merged, and main no longer holds projects/undone.yaml\n",
		"project unreadable: import row of github.com/acme/unreadable kept: sf/infra main's projects/unreadable.yaml unread: "}
	for _, line := range lines {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("log lacks %q", line)
		}
	}
	if strings.Count(logs.String(), "import row") != 3 || strings.Contains(logs.String(), "T0ken") {
		t.Fatalf("log:\n%s\nwant only the lines %q, no token", logs, lines)
	}
}
