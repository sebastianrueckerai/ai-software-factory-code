package projects_test

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"maps"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// registerKV is OpenBao's KV: the Forgejo admin's login at factoryd.AdminSecret.
type registerKV struct {
	mu    sync.Mutex
	data  map[string]string
	err   error
	reads int
}

func (k *registerKV) KV(_ context.Context, path string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reads++
	if k.err != nil {
		return nil, k.err
	}
	if path != factoryd.AdminSecret {
		return nil, fmt.Errorf("no secret at %s", path)
	}
	return maps.Clone(k.data), nil
}

// registerLog is factoryd's log while a rig lives.
type registerLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *registerLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *registerLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *registerLog) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

// registerRig is a Registrar over a fake Forgejo with no organisation yet, a
// fake cluster and a Postgres store holding the fixture's projects.
type registerRig struct {
	forge *forgetest.Forgejo
	kube  *kubetest.Server
	store *factoryd.PGStore
	reg   *factoryd.Registrar
	kv    *registerKV
	log   *registerLog
	files map[string][]byte
	tree  policy.Tree
	db    string
	n     int
}

// registerDemoFile is the fixture's demo-app file with the given lines added.
func registerDemoFile(extra string) string {
	return `repository: demo-app/demo-app
merge_rule: auto
autonomy: autonomous
objects: factory
agents: coder
process: maintenance
namespaces: [demo-staging, demo-prod]
environments:
  - {namespace: demo-staging, path: deploy/staging, hostname: demo-staging.example.org}
  - {namespace: demo-prod, path: deploy/prod}
quota: {cpu: "2", memory: 4Gi, storage: 10Gi}
secrets: [demo-write-token/token]
` + extra
}

// newRegisterRig records the fixture tree with demo-app's file as file, in db, and
// builds the Registrar over it. The fake Forgejo holds the site admin and
// the factory's bots, and no organisation.
func newRegisterRig(t *testing.T, db, file string) *registerRig {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	for path, text := range registerTemplate {
		files["templates/mini/"+path] = []byte(text)
	}
	delete(files, "projects/linkshort.yaml")
	r := &registerRig{kv: &registerKV{data: map[string]string{"username": "forgejo-admin", "password": "admin-pw"}}, log: &registerLog{}, files: files, db: db}
	r.store = pgStore(t, db, "TRUNCATE projects, policy_activations, policy_versions CASCADE")
	var fj *forge.Forgejo
	r.forge, fj = newForge(t)
	for _, bot := range []string{"factory-merge", "factory-gate", "factory-chat"} {
		r.forge.AddUser(bot, bot+"-pw")
	}
	r.forge.AddUser("sebastian", "sebastian-pw")
	var k *kube.InClusterKube
	r.kube, k = newKube(t)
	r.record(t, file)
	r.reg = &factoryd.Registrar{Forgejo: fj, Kube: k, Store: r.store, Policy: func() policy.Tree { return r.tree }, OpenBao: r.kv,
		WebhookURL: "http://factoryd.factory.svc.cluster.local:8080/webhooks/forgejo", WebhookSecret: "hook-secret",
		FactoryNamespace: "factory", PullSecret: "forgejo-registry", GitURL: "https://git.example", RegistryHost: "git.example",
		ProjectsUser: projectsUser,
		HostKey:      func(context.Context) (string, error) { return "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ", nil }}
	log.SetOutput(r.log)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return r
}

// record puts file in force as demo-app's file, as a new policy version.
func (r *registerRig) record(t *testing.T, file string) {
	t.Helper()
	r.files["projects/demo-app.yaml"] = []byte(policy.Header("projects/demo-app.yaml") + "\n" + file)
	tree, err := policy.ParseTree(r.files)
	if err != nil {
		t.Fatal(err)
	}
	r.n++
	if _, _, err := r.store.RecordPolicy(t.Context(), fmt.Sprintf("c%d", r.n), tree); err != nil {
		t.Fatal(err)
	}
	r.tree = tree
}

// register registers demo-app and returns its row.
func (r *registerRig) register(t *testing.T) kernel.Project {
	t.Helper()
	p, err := r.reg.Register(t.Context(), "demo-app", false)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	return p
}

// row is demo-app's stored project.
func (r *registerRig) row(t *testing.T) kernel.Project {
	t.Helper()
	p, ok, err := r.store.Project(t.Context(), "demo-app")
	if err != nil || !ok {
		t.Fatalf("row: %v, %v", ok, err)
	}
	return p
}

// reconcile reconciles demo-app's stored project.
func (r *registerRig) reconcile(t *testing.T) error {
	t.Helper()
	return r.reg.Reconcile(t.Context(), r.row(t))
}

// lines is the log's lines for demo-app without the prefix.
func (r *registerRig) lines() []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(r.log.String()), "\n") {
		if _, text, ok := strings.Cut(l, " project demo-app: "); ok {
			out = append(out, text)
		}
	}
	return out
}

// wantLines fails for each of want that no log line has as its text.
func (r *registerRig) wantLines(t *testing.T, want ...string) {
	t.Helper()
	have := r.lines()
	for _, w := range want {
		found := false
		for _, l := range have {
			if l == w {
				found = true
			}
		}
		if !found {
			t.Errorf("log lacks %q:\n%s", w, r.log)
		}
	}
}

// wantSettled fails for a log line that says the reconcile changed anything.
func (r *registerRig) wantSettled(t *testing.T) {
	t.Helper()
	for _, l := range r.lines() {
		if !strings.HasSuffix(l, ": no change") && !strings.HasSuffix(l, ": ready") {
			t.Errorf("a settled reconcile logged %q", l)
		}
	}
}

// registerTemplate is the template mini, which uses every field of the
// template data and one Actions expression, which passes through.
var registerTemplate = map[string]string{
	".forgejo/workflows/ci.yml":         "env:\n  IMAGE: [[.Image]]\n  GIT_SSH_REPO: [[.Repository]]\n  TOKEN: ${{ secrets.X }}\n",
	"deploy/staging/kustomization.yaml": "namespace: [[index .Namespaces \"deploy/staging\"]]\n",
	"deploy/prod/kustomization.yaml":    "namespace: [[index .Namespaces \"deploy/prod\"]]\n",
	"AGENTS.md":                         "# [[.Name]]\n",
	".forgejo/workflows/pr.yml":         "name: pr\n",
	".forgejo/roll.sh":                  "#!/bin/sh\n",
	"deploy/base/kustomization.yaml":    "resources: []\n",
}

// exec runs a statement on the rig's database.
func (r *registerRig) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("pgx", schematest.DSN(t, "projects_"+r.db))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// existing makes the organisation and the repository before registration
// does, the repository holding files (empty without).
func (r *registerRig) existing(files map[string]string) {
	r.forge.AddOrg("demo-app", projectsUser)
	r.forge.AddRepo(registerRepo, files)
}

// minted is how many tokens registration made: every live token but the
// projects user's own.
func (r *registerRig) minted() int {
	n := -1
	for _, u := range []string{"ci-demo-app", projectsUser, "factory-merge", "factory-gate", "factory-chat"} {
		n += len(r.forge.Tokens(u))
	}
	return n
}

const registerRepo = "demo-app/demo-app"
