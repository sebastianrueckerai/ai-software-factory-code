package factoryd

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// checkCache asserts the pod mounts claim as volume cache at /cache and
// points Go's build cache, go install and npm's cache there, and Go's
// module cache at the pod's own volume modcache (its unpack
// relies on file locks gVisor keeps per sandbox).
func checkCache(t *testing.T, pod map[string]any, claim string) {
	t.Helper()
	spec := pod["spec"].(map[string]any)
	var vol any
	for _, v := range spec["volumes"].([]any) {
		if v.(map[string]any)["name"] == "cache" {
			vol = v
		}
	}
	want := map[string]any{"name": "cache", "persistentVolumeClaim": map[string]any{"claimName": claim}}
	if !reflect.DeepEqual(vol, want) {
		t.Errorf("volume cache = %v, want %v", vol, want)
	}
	var mod any
	for _, v := range spec["volumes"].([]any) {
		if v.(map[string]any)["name"] == "modcache" {
			mod = v
		}
	}
	if want := map[string]any{"name": "modcache", "emptyDir": map[string]any{"sizeLimit": "8Gi"}}; !reflect.DeepEqual(mod, want) {
		t.Errorf("volume modcache = %v, want %v", mod, want)
	}
	c := spec["containers"].([]any)[0].(map[string]any)
	for _, m := range []string{"map[mountPath:/cache name:cache]", "map[mountPath:/modcache name:modcache]"} {
		if !strings.Contains(fmt.Sprint(c["volumeMounts"]), m) {
			t.Errorf("volumeMounts = %v, want %s", c["volumeMounts"], m)
		}
	}
	env := map[string]string{}
	add := func(e map[string]any) {
		if v, ok := e["value"].(string); ok {
			env[e["name"].(string)] = v
		}
	}
	switch es := c["env"].(type) {
	case []map[string]any:
		for _, e := range es {
			add(e)
		}
	case []any:
		for _, e := range es {
			add(e.(map[string]any))
		}
	}
	for k, v := range map[string]string{"GOPATH": "/cache/go", "GOMODCACHE": "/modcache", "GOCACHE": "/cache/go-build", "npm_config_cache": "/cache/npm"} {
		if env[k] != v {
			t.Errorf("env %s = %q, want %q", k, env[k], v)
		}
	}
	if !strings.HasPrefix(env["PATH"], "/cache/go/bin:") {
		t.Errorf("env PATH = %q, want it to start with /cache/go/bin:", env["PATH"])
	}
}

// checkClaim asserts kube holds the claim name of class factory-cache in ns.
func checkClaim(t *testing.T, kube *fakeKube, ns, name string) {
	t.Helper()
	obj := kube.objects["/api/v1/namespaces/"+ns+"/persistentvolumeclaims"]
	if obj == nil {
		t.Fatalf("no claim in %s", ns)
	}
	if got := obj["metadata"].(map[string]any)["name"]; got != name {
		t.Errorf("claim in %s = %v, want %s", ns, got, name)
	}
	if got := obj["spec"].(map[string]any)["storageClassName"]; got != "factory-cache" {
		t.Errorf("claim class = %v, want factory-cache", got)
	}
}

func TestWorkerPodMountsProjectCache(t *testing.T) {
	kube := newFakeKube()
	kube.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": "{}"}
	store := newFakeStore()
	store.projects = []Project{{Name: "linkshort", Repository: "linkshort/linkshort"}}
	cfg := testRunnerConfig()
	cfg.Leases = &fakeLeases{byID: map[string][]string{}}
	r := assemble(&runnerBase{cfg: cfg, kube: kube, store: store, forgejo: &Forgejo{BotUser: "factory-agent"}})
	task := Task{ID: "t1", Repository: "linkshort/linkshort", Track: "direct"}
	store.CreateTask(context.Background(), task)
	cache, _, err := r.setupNamespace(context.Background(), &task, ForgejoToken{})
	if err != nil {
		t.Fatal(err)
	}
	checkClaim(t, kube, "factory-agents-t1", "cache-agent-linkshort")
	checkCache(t, r.workerPodSpec(task, sessionSpec{id: "s-1", cache: cache}), "cache-agent-linkshort")
}

// Both reproduction runs read nothing an agent left in the project's shared
// cache. Go's and npm's caches sit in the pod's own emptyDir, and no init
// container mounts a cache.
func TestReproPodHasNoSharedCache(t *testing.T) {
	r := assemble(&runnerBase{cfg: testRunnerConfig(), forgejo: &Forgejo{BotUser: "factory-agent"}})
	pod := r.reproPodSpec(Task{ID: "t1", Repository: "linkshort/linkshort"}, Repo{Owner: "linkshort", Name: "linkshort"}, pullRef(1), "c1", "b0")
	spec := pod["spec"].(map[string]any)
	var vols []string
	for _, v := range spec["volumes"].([]any) {
		vols = append(vols, string(mustJSON(v)))
	}
	if want := []string{`{"emptyDir":{"sizeLimit":"4Gi"},"name":"workspace"}`, `{"emptyDir":{"sizeLimit":"1Gi"},"name":"home"}`,
		`{"emptyDir":{"sizeLimit":"8Gi"},"name":"tmp"}`, `{"emptyDir":{"sizeLimit":"1Gi"},"name":"harness"}`,
		`{"emptyDir":{"sizeLimit":"8Gi"},"name":"build"}`}; !reflect.DeepEqual(vols, want) {
		t.Errorf("volumes = %v, want %v", vols, want)
	}
	wantMounts := `[{"mountPath":"/workspace","name":"workspace"},{"mountPath":"/home/worker","name":"home"},{"mountPath":"/tmp","name":"tmp"},` +
		`{"mountPath":"/factory","name":"harness","readOnly":true},{"mountPath":"/build","name":"build"}]`
	for name, c := range map[string]map[string]any{"fetch": initContainer(t, spec, "fetch"), "worker": spec["containers"].([]any)[0].(map[string]any)} {
		if got := string(mustJSON(c["volumeMounts"])); got != wantMounts {
			t.Errorf("%s mounts = %s, want %s", name, got, wantMounts)
		}
	}
	if got := string(mustJSON(initContainer(t, spec, "harness")["volumeMounts"])); got != `[{"mountPath":"/factory","name":"harness"}]` {
		t.Errorf("harness mounts = %s, want the harness alone", got)
	}
	env := map[string]string{}
	for _, e := range spec["containers"].([]any)[0].(map[string]any)["env"].([]map[string]any) {
		if v, ok := e["value"].(string); ok {
			env[e["name"].(string)] = v
		}
	}
	for k, v := range map[string]string{"MODE": "repro", "GOPATH": "/build/go", "GOMODCACHE": "/build/go/pkg/mod", "GOCACHE": "/build/go-build",
		"npm_config_cache": "/build/npm", "PATH": "/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"} {
		if env[k] != v {
			t.Errorf("env %s = %q, want %q", k, env[k], v)
		}
	}
	if b := string(mustJSON(pod)); strings.Contains(b, "/cache") || strings.Contains(b, "persistentVolumeClaim") {
		t.Errorf("the repro pod names the shared cache: %s", b)
	}
}

// A container's command names absolute paths. The cache volumes put
// /cache/go/bin, which agents write, first on PATH, so a bare name would run a
// planted binary.
func TestPodCommandsNameAbsolutePaths(t *testing.T) {
	commands := func(pod map[string]any) [][]any {
		spec := pod["spec"].(map[string]any)
		var out [][]any
		for _, key := range []string{"initContainers", "containers"} {
			list, _ := spec[key].([]any)
			for _, c := range list {
				out = append(out, c.(map[string]any)["command"].([]any))
			}
		}
		return out
	}
	runner := []any{"/bin/sh", "-c", cacheUmaskSh, "/usr/local/bin/forgejo-runner"}
	// the harness copy mounts no cache and sets no PATH: its cp is the image's
	harness := []any{"/bin/sh", "-c", "mkdir -p /factory/bin && cp /usr/local/bin/agent-worker /usr/local/bin/opencode /usr/local/bin/codemap /factory/bin/ && cp -a /opt/opencode-home /factory/"}
	worker := []any{"/bin/sh", "-c", cacheUmaskSh, "/factory/bin/agent-worker"}
	spawner := newTestCISpawner(t, newFakeKube(), &ciHub{})
	r := assemble(&runnerBase{cfg: testRunnerConfig(), forgejo: &Forgejo{BotUser: "factory-agent"}})
	task := Task{ID: "t1", Repository: "linkshort/linkshort"}
	ciRepo := CIRepo{}
	for name, c := range map[string]struct {
		pod  map[string]any
		want [][]any
	}{
		"ci runner": {spawner.runnerPodSpec(ciJobKind{label: "pr-untrusted"}, ciRepo, nil, false), [][]any{runner}},
		"ci build runner": {spawner.runnerPodSpec(ciJobKind{label: "pr-untrusted-build", build: true}, ciRepo, &BuildVM{IPv4: "10.0.0.5"}, false),
			[][]any{{"/bin/sh", "-c", buildReadyScript}, runner}},
		// the clone and the fetch init containers are copies of the worker's
		"worker": {r.workerPodSpec(task, sessionSpec{id: "s-1", cache: "cache-agent-linkshort"}), [][]any{harness, worker, worker}},
		"repro":  {r.reproPodSpec(task, Repo{Owner: "linkshort", Name: "linkshort"}, pullRef(1), "c1", ""), [][]any{harness, worker, worker}},
	} {
		if got := commands(c.pod); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s commands = %q, want %q", name, got, c.want)
		}
	}
}

func TestReleasedCachePVsDeleted(t *testing.T) {
	kube := newFakeKube()
	kube.pvs = []PersistentVolume{
		{Name: "pv-released-cache", StorageClass: "factory-cache", Phase: "Released"},
		{Name: "pv-bound-cache", StorageClass: "factory-cache", Phase: "Bound"},
		{Name: "pv-released-local", StorageClass: "local-path", Phase: "Released"},
		{Name: "pv-released-cache-2", StorageClass: "factory-cache", Phase: "Released"},
	}
	want := []string{"pv-released-cache", "pv-released-cache-2"}

	r := assemble(&runnerBase{cfg: testRunnerConfig(), kube: kube})
	r.forgetNamespace(context.Background(), "t1")
	if !reflect.DeepEqual(kube.deletedPVs, want) {
		t.Fatalf("forgetNamespace deleted %v, want %v", kube.deletedPVs, want)
	}

	kube.deletedPVs = nil
	spawner := newTestCISpawner(t, kube, &ciHub{})
	spawner.teardown(context.Background(), "factory-agents-ci-1", codeCIRepos)
	if !reflect.DeepEqual(kube.deletedPVs, want) {
		t.Fatalf("CI teardown deleted %v, want %v", kube.deletedPVs, want)
	}
	if slices.Contains(kube.deletedPVs, "pv-bound-cache") {
		t.Fatal("a bound cache volume was deleted")
	}
}

// A task whose repository is no project's has no cache to mount: the
// sandbox is not built.
func TestSetupNamespaceRefusesATaskWithoutProject(t *testing.T) {
	kube := newFakeKube()
	store := newFakeStore()
	store.projects = []Project{{Name: "linkshort", Repository: "linkshort/linkshort"}}
	r := assemble(&runnerBase{cfg: testRunnerConfig(), kube: kube, store: store})
	_, _, err := r.setupNamespace(context.Background(), &Task{ID: "t1", Repository: "someone/else"}, ForgejoToken{})
	if !isTerminal(err) || !strings.Contains(err.Error(), "repository someone/else is no project's") {
		t.Fatalf("err = %v, want a terminal error naming the repository", err)
	}
	if len(kube.createdNs) != 0 {
		t.Fatalf("namespaces created: %v", kube.createdNs)
	}
}
