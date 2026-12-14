package projects_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

const (
	importRemote = "acme/app"
	importToken  = "ghp_1mp0rtT0ken"
	migrateCall  = "POST /api/v1/repos/migrate basic forgejo-admin"
	deleteCall   = "DELETE /api/v1/repos/demo-app/demo-app basic forgejo-admin"
	createCall   = "POST /api/v1/orgs/demo-app/repos basic forgejo-admin"
	contentsCall = "POST /api/v1/repos/demo-app/demo-app/contents"
	patchCall    = "PATCH /api/v1/repos/demo-app/demo-app token " + projectsToken
	protectCall  = "POST /api/v1/repos/demo-app/demo-app/branch_protections token " + projectsToken
	// registered is what a commit of registration's message ends with.
	registered = "\n\nFactory-Role: registration\n"
)

// importSource is a GitHub repository with a deploy/ directory and a file
// under .forgejo/ that the template does not have.
var importSource = map[string]string{"go.mod": "module app\n", "main.go": "package main\n", ".forgejo/CODEOWNERS": "* @demo-app\n",
	"deploy/base/kustomization.yaml": "resources: []\n"}

// workflowFiles are the files of the template mini that an imported
// repository with deploy/ and .forgejo/CODEOWNERS lacks.
var workflowFiles = []string{".forgejo/roll.sh", ".forgejo/workflows/ci.yml", ".forgejo/workflows/pr.yml", "AGENTS.md"}

// importRig is registerRig with the template mini, an import row of
// acme/app and a fake GitHub that the fake Forgejo's migrate copies from.
type importRig struct {
	*registerRig
	gh *forgetest.GitHub
}

type importOpts struct {
	source map[string]string // the GitHub repository's first commit, none when nil
	branch string            // its default branch, main when empty
	refuse bool              // GitHub does not know the row's token
}

func newImportRig(t *testing.T, o importOpts) *importRig {
	t.Helper()
	r := newRegisterRig(t, "import", registerSeeded())
	r.exec(t, "TRUNCATE project_mirrors")
	r.store.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	gh := forgetest.NewGitHub(t)
	if !o.refuse {
		gh.AddToken(importToken, "acme")
	}
	if o.branch == "" {
		o.branch = "main"
	}
	gh.AddRepoOn(importRemote, o.branch, o.source)
	r.forge.MigrateFrom(gh)
	r.reg.Mirrors = r.store
	r.reg.GitHub = &forge.GitHub{API: gh.URL, Git: gh.URL, Forgejo: r.forge.URL}
	row := factoryd.Mirror{Project: "demo-app", Direction: factoryd.MirrorImport, Remote: importRemote, Token: importToken, State: "pending"}
	if err := r.store.PutMirror(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	return &importRig{r, gh}
}

// mirror is the import row with its token.
func (r *importRig) mirror(t *testing.T) factoryd.Mirror {
	t.Helper()
	m, ok, err := r.store.MirrorToken(t.Context(), "demo-app", factoryd.MirrorImport)
	if err != nil || !ok {
		t.Fatalf("import row: %v, %v", ok, err)
	}
	return m
}

// wantImported fails unless the row forgot its token and says imported.
func (r *importRig) wantImported(t *testing.T) {
	t.Helper()
	if m := r.mirror(t); m.Token != "" || !strings.HasPrefix(m.State, "imported ") || m.LastError != "" {
		t.Fatalf("import row: token %q, state %q, error %q; want imported with no token\n%s", m.Token, m.State, m.LastError, r.log)
	}
}

// count is how many calls equal call (a prefix of one when it ends in /contents).
func (r *importRig) count(call string) int {
	n := 0
	for _, c := range r.forge.Calls() {
		if c == call || call == contentsCall && strings.HasPrefix(c, call) {
			n++
		}
	}
	return n
}

// backdate makes the repository's creation ago old.
func (r *importRig) backdate(ago time.Duration) {
	repo := r.forge.Repo(registerRepo)
	r.forge.Edit(func() { repo.CreatedAt = time.Now().Add(-ago) })
}

// setRow writes the import row's state as a start of factoryd leaves it, with
// the copy started at started.
func (r *importRig) setRow(t *testing.T, state string, started time.Time) {
	t.Helper()
	if err := r.store.SetMirrorState(t.Context(), "demo-app", factoryd.MirrorImport, state, "", started); err != nil {
		t.Fatal(err)
	}
}

// stamp is a time as the rows say it.
func stamp(at time.Time) string { return at.UTC().Format("2006-01-02 15:04 UTC") }

// wantCommit fails unless main's head is one commit of message that adds
// exactly the template's paths added, none of its others.
func (r *importRig) wantCommit(t *testing.T, message string, added ...string) string {
	t.Helper()
	head := r.forge.Branch(registerRepo, "main")
	if head == "" {
		t.Fatalf("main has no commit\n%s", r.log)
	}
	if got := r.forge.Message(registerRepo, head); got != message+registered {
		t.Errorf("head commit message %q, want %q", got, message+registered)
	}
	parents := r.forge.Parents(registerRepo, head)
	candidates := map[string]bool{}
	for p := range registerTemplate {
		candidates[p] = true
	}
	var got []string
	for p := range candidates {
		_, now := r.forge.File(registerRepo, head, p)
		after := false
		if len(parents) == 1 {
			_, after = r.forge.File(registerRepo, parents[0], p)
		}
		if now && !after {
			got = append(got, p)
		}
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(added))
	if !slices.Equal(got, want) {
		t.Errorf("the head commit adds %v, want %v", got, want)
	}
	for _, p := range added {
		if have, _ := r.forge.File(registerRepo, head, p); have != registerSeededFiles[p] {
			t.Errorf("%s = %q, want %q", p, have, registerSeededFiles[p])
		}
	}
	if n := r.count(contentsCall); n != 1 {
		t.Errorf("%d contents calls, want one commit", n)
	}
	return head
}

// wantNoToken fails when the GitHub token is in the log or in an error.
func (r *importRig) wantNoToken(t *testing.T, errs ...error) {
	t.Helper()
	if strings.Contains(r.log.String(), importToken) {
		t.Errorf("the token was logged:\n%s", r.log)
	}
	for _, err := range errs {
		if err != nil && strings.Contains(err.Error(), importToken) {
			t.Errorf("the token is in the error %v", err)
		}
	}
}

// sameRow is whether two readings of an import row say the same.
func sameRow(a, b factoryd.Mirror) bool {
	return a.State == b.State && a.Token == b.Token && a.LastError == b.LastError && a.LastUpdate.Equal(b.LastUpdate) && a.Remote == b.Remote
}
