package factoryd

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	r := &Runner{cfg: cfg, kube: kube, store: store, forgejo: &Forgejo{BotUser: "factory-agent"}}
	task := Task{ID: "t1", Repository: "linkshort/linkshort", Track: "direct"}
	store.CreateTask(context.Background(), task)
	cache, _, err := r.setupNamespace(context.Background(), &task, ForgejoToken{})
	if err != nil {
		t.Fatal(err)
	}
	checkClaim(t, kube, "factory-agents-t1", "cache-agent-linkshort")
	checkCache(t, r.workerPodSpec(task, sessionSpec{id: "s-1", cache: cache}), "cache-agent-linkshort")
}

// Both reproduction runs (base and head) read nothing an agent left in the
// project's shared cache: Go's and npm's caches sit in the
// pod's own emptyDir, PATH names no cache directory, and the fetch init
// container gets the same mounts and no cache either; the harness init
// container mounts the harness alone.
func TestReproPodHasNoSharedCache(t *testing.T) {
	r := &Runner{cfg: testRunnerConfig(), forgejo: &Forgejo{BotUser: "factory-agent"}}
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

// A container's command names absolute paths: the cache volumes put
// /cache/go/bin, which the project's agents write, first on the pod's
// PATH, so a bare sh or agent-worker would run a planted binary as the
// next pod's entrypoint.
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
	r := &Runner{cfg: testRunnerConfig(), forgejo: &Forgejo{BotUser: "factory-agent"}}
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

// A CI runner pod requests what its project's file sizes its job to, by
// the job's name, and 7Gi of ephemeral storage; a job the file does not
// name, or a project with no file sizes, requests 1Gi and 1 CPU. Its init
// container (a build job's) requests the same. Every runner is bound to
// its job's attempt and its pod carries the job's name. The limits stay 4
// CPUs and 5Gi.
func TestCIPodRequestsItsJobsSize(t *testing.T) {
	spawner := newTestCISpawner(t, newFakeKube(), &ciHub{})
	repo := CIRepo{CI: &policy.CIConfig{Jobs: map[string]policy.CIJob{
		"test": {Memory: "4400Mi", CPU: "2"}, "image-build": {Memory: "256Mi"}}}}
	for name, c := range map[string]struct {
		pod       map[string]any
		job, cpu  string
		mem       string
		inits     int
		smokeRole bool
	}{
		"test":        {spawner.runnerPodSpec(ciJobKind{label: "pr-untrusted", handle: "h-1", job: "test"}, repo, nil, false), "test", "2", "4400Mi", 0, false},
		"changes":     {spawner.runnerPodSpec(ciJobKind{label: "pr-untrusted", handle: "h-1", job: "changes"}, repo, nil, false), "changes", "1", "1Gi", 0, false},
		"image-build": {spawner.runnerPodSpec(ciJobKind{label: "pr-untrusted-build", build: true, handle: "h-1", job: "image-build"}, repo, &BuildVM{IPv4: "10.0.0.5"}, false), "image-build", "1", "256Mi", 1, false},
		"no sizes":    {spawner.runnerPodSpec(ciJobKind{label: "pr-untrusted", handle: "h-1", job: "test"}, CIRepo{}, nil, false), "test", "1", "1Gi", 0, false},
		"smoke":       {spawner.runnerPodSpec(ciJobKind{label: "demo-smoke", smoke: true, handle: "h-1", job: "Smoke (staging)"}, CIRepo{}, nil, false), "Smoke--staging", "1", "1Gi", 0, true},
	} {
		spec := c.pod["spec"].(map[string]any)
		want := map[string]any{"cpu": c.cpu, "memory": c.mem, "ephemeral-storage": "7Gi"}
		inits, _ := spec["initContainers"].([]any)
		if len(inits) != c.inits {
			t.Fatalf("%s has %d init containers, want %d", name, len(inits), c.inits)
		}
		for _, ct := range append(slices.Clone(inits), spec["containers"].([]any)...) {
			res := ct.(map[string]any)["resources"].(map[string]any)
			if !reflect.DeepEqual(res["requests"], want) {
				t.Errorf("%s: %s requests %v, want %v", name, ct.(map[string]any)["name"], res["requests"], want)
			}
			if !reflect.DeepEqual(res["limits"], map[string]any{"cpu": "4", "memory": "5Gi"}) {
				t.Errorf("%s: %s limits %v, want 4 CPUs and 5Gi", name, ct.(map[string]any)["name"], res["limits"])
			}
		}
		labels := c.pod["metadata"].(map[string]any)["labels"].(map[string]string)
		if labels[CIJobLabel] != c.job || (labels[CIRoleLabel] == ciRoleSmoke) != c.smokeRole {
			t.Errorf("%s: labels %v, want job %q", name, labels, c.job)
		}
		args := spec["containers"].([]any)[0].(map[string]any)["args"].([]any)
		if i := slices.Index(args, any("--handle")); i < 0 || args[i+1] != "h-1" {
			t.Errorf("%s: args %v, want the runner bound to attempt h-1", name, args)
		}
		if _, ok := spec["priorityClassName"]; ok {
			t.Errorf("%s: a priority class with none configured", name)
		}
	}
	spawner.cfg.PriorityClass = "factory-ci"
	if got := spawner.runnerPodSpec(ciJobKind{label: "pr-untrusted", handle: "h-1", job: "test"}, repo, nil, false)["spec"].(map[string]any)["priorityClassName"]; got != "factory-ci" {
		t.Errorf("priorityClassName %v, want factory-ci", got)
	}
}

// A pull request's job cannot write a cache another job reads: its pod
// mounts no claim, and factoryd creates none for it, so Go's build cache,
// go install's target and npm's cache are the pod's own emptyDir and die
// with the pod. A project's jobs share a node, and the job that gates a
// merge reads what it finds (fault 14); /cache/go/bin leads the pod's PATH.
func TestCIPodCannotWriteASharedCache(t *testing.T) {
	store := &memProjects{m: map[string]Project{
		"linkshort": {Name: "linkshort", Repository: "linkshort/linkshort", Objects: "factory", Agents: "coder", File: true, GitToken: "g"},
	}}
	repos, err := CIReposOf(&Forgejo{}, store)(context.Background())
	if err != nil || len(repos) != 1 || repos[0].AgentCache != "cache-agent-linkshort" {
		t.Fatalf("repos = %+v, %v; want one whose only claim is cache-agent-linkshort", repos, err)
	}
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 42, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.cfg.Repos = func(context.Context) ([]CIRepo, error) { return []CIRepo{codeCIRepos[0]}, nil }
	spawner.poll(context.Background())
	if obj := kube.objects["/api/v1/namespaces/factory-agents-ci-42/persistentvolumeclaims"]; obj != nil {
		t.Errorf("factoryd created the claim %v for a CI job", obj["metadata"])
	}
	pod, ok := kube.pods["factory-agents-ci-42/"+ciPodName]
	if !ok {
		t.Fatal("runner pod not created")
	}
	if b := string(mustJSON(pod.spec)); strings.Contains(b, "persistentVolumeClaim") {
		t.Errorf("the runner pod names a claim: %s", b)
	}
	spec := pod.spec["spec"].(map[string]any)
	var vols []string
	for _, v := range spec["volumes"].([]any) {
		if n := v.(map[string]any)["name"]; n == "cache" || n == "modcache" {
			vols = append(vols, string(mustJSON(v)))
		}
	}
	if want := []string{`{"emptyDir":{"sizeLimit":"8Gi"},"name":"cache"}`, `{"emptyDir":{"sizeLimit":"8Gi"},"name":"modcache"}`}; !slices.Equal(vols, want) {
		t.Errorf("the cache volumes = %v, want %v", vols, want)
	}
	c := spec["containers"].([]any)[0].(map[string]any)
	for _, m := range []string{"map[mountPath:/cache name:cache]", "map[mountPath:/modcache name:modcache]"} {
		if !strings.Contains(fmt.Sprint(c["volumeMounts"]), m) {
			t.Errorf("volumeMounts = %v, want %s", c["volumeMounts"], m)
		}
	}
	env := map[string]string{}
	for _, e := range c["env"].([]any) {
		if v, ok := e.(map[string]any)["value"].(string); ok {
			env[e.(map[string]any)["name"].(string)] = v
		}
	}
	for k, v := range map[string]string{"GOPATH": "/cache/go", "GOMODCACHE": "/modcache", "GOCACHE": "/cache/go-build", "npm_config_cache": "/cache/npm"} {
		if env[k] != v {
			t.Errorf("env %s = %q, want %q", k, env[k], v)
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

	r := &Runner{cfg: testRunnerConfig(), kube: kube}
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
	r := &Runner{cfg: testRunnerConfig(), kube: kube, store: store}
	_, _, err := r.setupNamespace(context.Background(), &Task{ID: "t1", Repository: "someone/else"}, ForgejoToken{})
	if !isTerminal(err) || !strings.Contains(err.Error(), "repository someone/else is no project's") {
		t.Fatalf("err = %v, want a terminal error naming the repository", err)
	}
	if len(kube.createdNs) != 0 {
		t.Fatalf("namespaces created: %v", kube.createdNs)
	}
}
