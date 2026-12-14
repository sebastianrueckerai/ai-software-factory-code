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
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// clusterKV is OpenBao's KV: the Forgejo admin's login at factoryd.AdminSecret.
type clusterKV struct {
	mu   sync.Mutex
	data map[string]string
}

func (k *clusterKV) KV(_ context.Context, path string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if path != factoryd.AdminSecret {
		return nil, fmt.Errorf("no secret at %s", path)
	}
	return maps.Clone(k.data), nil
}

// clusterRig is a Registrar over a fake Forgejo, a fake cluster and a
// Postgres store holding the policy tree's projects.
type clusterRig struct {
	forge *forgetest.Forgejo
	kube  *kubetest.Server
	store *factoryd.PGStore
	reg   *factoryd.Registrar
	tree  policy.Tree
}

// clusterDemoFile is the fixture's demo-app file: full autonomy so its merge
// rule is auto, secrets as given, and extra lines after.
func clusterDemoFile(secrets, extra string) string {
	return `autonomy: autonomous
repository: demo-app/demo-app
merge_rule: auto
objects: factory
agents: coder
process: maintenance
namespaces: [demo-staging, demo-prod]
environments:
  - {namespace: demo-staging, path: deploy/staging, hostname: demo-staging.example.org}
  - {namespace: demo-prod, path: deploy/prod}
quota: {cpu: "2", memory: 4Gi, storage: 10Gi}
secrets: [` + secrets + `]
` + extra
}

// newCluster records the fixture tree with projects/demo-app.yaml set to
// file in force, and builds the Registrar over it. db is the test file's
// database.
func newCluster(t *testing.T, db, file string) *clusterRig {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	files["projects/demo-app.yaml"] = []byte(policy.Header("projects/demo-app.yaml") + "\n" + file)
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	store := pgStore(t, db, "TRUNCATE projects, policy_activations, policy_versions CASCADE")
	if _, _, err := store.RecordPolicy(t.Context(), "c1", tree); err != nil {
		t.Fatal(err)
	}
	forge, fj := newForge(t)
	forge.AddOrg("demo-app", projectsUser)
	forge.AddUser("sebastian", "admin-pw").Admin = true
	for _, bot := range []string{"factory-merge", "factory-gate", "factory-chat"} {
		forge.AddUser(bot, bot+"-pw")
	}
	kube, k := newKube(t)
	reg := &factoryd.Registrar{Forgejo: fj, Kube: k, Store: store, Policy: func() policy.Tree { return tree },
		OpenBao:    &clusterKV{data: map[string]string{"username": "sebastian", "password": "admin-pw"}},
		WebhookURL: "http://factoryd.factory.svc.cluster.local:8080/webhooks/forgejo", WebhookSecret: "hook-secret",
		FactoryNamespace: "factory", PullSecret: "forgejo-registry", GitURL: "https://git.example", RegistryHost: "git.example",
		ProjectsUser: projectsUser}
	log.SetOutput(&clusterLogs)
	t.Cleanup(func() { log.SetOutput(os.Stderr); clusterLogs.Reset() })
	return &clusterRig{forge: forge, kube: kube, store: store, reg: reg, tree: tree}
}

// register registers demo-app and returns its row.
func (r *clusterRig) register(t *testing.T) kernel.Project {
	t.Helper()
	p, err := r.reg.Register(t.Context(), "demo-app", false)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// spec is the spec of the cluster object at path.
func (r *clusterRig) spec(t *testing.T, path string) map[string]any {
	t.Helper()
	o, ok := r.kube.Object(path)
	if !ok {
		t.Fatalf("no object at %s", path)
	}
	s, _ := o["spec"].(map[string]any)
	return s
}

// clusterLogs is factoryd's log while a rig lives.
var clusterLogs clusterBuf

type clusterBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *clusterBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *clusterBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *clusterBuf) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

// secret is the data of the cluster's Secret ns/name, decoded.
func (r *clusterRig) secret(t *testing.T, ns, name string) map[string]string {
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

// clusterEventually waits, up to a minute, for ok to hold.
func clusterEventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s\n%s", what, clusterLogs.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// putSecret makes the cluster's Secret ns/name of type typ (empty: Opaque).
func (r *clusterRig) putSecret(ns, name, typ string, labels, data map[string]string) {
	enc := map[string]string{}
	for k, v := range data {
		enc[k] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	obj := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": name, "namespace": ns, "labels": labels}, "data": enc}
	if typ != "" {
		obj["type"] = typ
	}
	b, _ := json.Marshal(obj)
	r.kube.Put("/api/v1/namespaces/"+ns+"/secrets/"+name, string(b))
}

// specJSON is the spec of the object at path as sorted JSON.
func (r *clusterRig) specJSON(t *testing.T, path string) string {
	t.Helper()
	b, err := json.Marshal(r.spec(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// puts counts the Forgejo writes to the Actions secret name.
func (r *clusterRig) puts(name string) int {
	n := 0
	for _, q := range r.forge.Requests() {
		if q.Method == "PUT" && strings.HasSuffix(q.Path, "/actions/secrets/"+name) {
			n++
		}
	}
	return n
}

func clusterContains(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s lacks %s: %s", what, w, got)
		}
	}
}

// clusterProject is demo-app's row with its file.
func clusterProject(t *testing.T, r *clusterRig) kernel.Project {
	t.Helper()
	p, ok, err := r.store.Project(t.Context(), "demo-app")
	if err != nil || !ok {
		t.Fatalf("Project: %v %v", ok, err)
	}
	return p
}
