package projects_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
)

// registerKV is OpenBao's KV: the Forgejo admin's login at forge.AdminSecret.
type registerKV struct {
	mu    sync.Mutex
	data  map[string]string
	reads int
}

func (k *registerKV) KV(_ context.Context, path string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reads++
	if path != forge.AdminSecret {
		return nil, fmt.Errorf("no secret at %s", path)
	}
	return maps.Clone(k.data), nil
}

func (k *registerKV) read() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.reads
}

// registerRig is a Registrar over a fake Forgejo with no organisation yet, a
// fake cluster and a Postgres store holding the fixture's projects.
type registerRig struct {
	forge *forgetest.Forgejo
	kube  *kubetest.Server
	kc    *kube.InClusterKube
	store *projects.Store
	reg   *projects.Registrar
	kv    *registerKV
	log   *syncLog
	files map[string][]byte
	tree  policy.Tree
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

// factoryPull is the docker config of the factory namespace's pull secret,
// the registry-read login the factory's own pods pull with: a gate's
// namespace holds a copy of it, as its pods pull the factory's gate image.
const factoryPull = `{"auths":{"git.example":{"username":"fake","password":"fake",` +
	`"auth":"ZmFrZTpmYWtl"}}}`

// newRegisterRig records the fixture tree with demo-app's file as file and
// builds the Registrar over it. The fake Forgejo holds the site admin and
// the factory's bots, and no organisation; the fake cluster holds the
// factory namespace's pull secret alone.
func newRegisterRig(t *testing.T, file string) *registerRig {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	for path, text := range registerTemplate {
		files["templates/mini/"+path] = []byte(text)
	}
	delete(files, "projects/linkshort.yaml")
	r := &registerRig{kv: &registerKV{data: map[string]string{"username": "forgejo-admin", "password": "admin-pw"}}, log: &syncLog{}, files: files}
	r.store = &projects.Store{PGStore: factorydtest.Store(t, "projects")}
	var fj *forge.Forgejo
	r.forge, fj = newForge(t)
	for _, bot := range []string{"factory-merge", "factory-gate", "factory-chat"} {
		r.forge.AddUser(bot, bot+"-pw")
	}
	r.forge.AddUser("sebastian", "sebastian-pw")
	r.kube, r.kc = newKube(t)
	r.kube.Put("/api/v1/namespaces/factory/secrets/forgejo-registry",
		`{"type":"kubernetes.io/dockerconfigjson","data":{".dockerconfigjson":"`+base64.StdEncoding.EncodeToString([]byte(factoryPull))+`"}}`)
	r.record(t, file)
	r.reg = &projects.Registrar{Forgejo: fj, Kube: r.kc, Store: r.store, Releases: r.store, Cards: r.store, Policy: func() policy.Tree { return r.tree }, OpenBao: r.kv,
		WebhookURL: "http://factoryd.factory.svc.cluster.local:8080/webhooks/forgejo", WebhookSecret: "hook-secret",
		FactoryNamespace: "factory", PullSecret: "forgejo-registry", GitURL: "https://git.example", RegistryHost: "git.example",
		ProjectsUser: projectsUser,
		HostKey:      func(context.Context) (string, error) { return "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ", nil },
		GateImage:    "git.example/sf/gate@sha256:0000", ForgejoSSH: "forgejo-ssh.forgejo.svc.cluster.local:22"}
	log.SetOutput(r.log)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return r
}

// record puts file in force as demo-app's file, as a new policy version;
// an empty file takes demo-app's file out of the configuration.
func (r *registerRig) record(t *testing.T, file string) {
	t.Helper()
	r.files["projects/demo-app.yaml"] = []byte(policy.Header("projects/demo-app.yaml") + "\n" + file)
	if file == "" {
		delete(r.files, "projects/demo-app.yaml")
	}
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

// wantSettled fails for a log line that says the reconcile changed anything:
// the cluster's server-side apply writes every object, and the line says
// whether it changed.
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

// spec is the spec of the cluster object at path.
func (r *registerRig) spec(t *testing.T, path string) map[string]any {
	t.Helper()
	o, ok := r.kube.Object(path)
	if !ok {
		t.Fatalf("no object at %s", path)
	}
	s, _ := o["spec"].(map[string]any)
	return s
}

// specJSON is the spec of the object at path as sorted JSON.
func (r *registerRig) specJSON(t *testing.T, path string) string {
	t.Helper()
	b, err := json.Marshal(r.spec(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// secret is the data of the cluster's Secret ns/name, decoded.
func (r *registerRig) secret(t *testing.T, ns, name string) map[string]string {
	t.Helper()
	o, ok := r.kube.Object("/api/v1/namespaces/" + ns + "/secrets/" + name)
	if !ok {
		t.Fatalf("no secret %s/%s", ns, name)
	}
	out := map[string]string{}
	data, _ := o["data"].(map[string]any)
	for k, v := range data {
		b, err := base64.StdEncoding.DecodeString(v.(string))
		if err != nil {
			t.Fatal(err)
		}
		out[k] = string(b)
	}
	return out
}
