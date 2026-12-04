package factoryd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	gi  = int64(1) << 30
	mib = int64(1) << 20
)

// codeSizes sizes the code repository's jobs as its project file does.
var codeSizes = &policy.CIConfig{Jobs: map[string]policy.CIJob{"test": {Memory: "4500Mi", CPU: "2"}, "changes": {Memory: "256Mi", CPU: "250m"}}}

// testJobs are two waiting jobs of the code repository, test and changes.
func testJobs() *ciHub {
	return &ciHub{jobs: []CIJob{
		{ID: 1, Name: "test", RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
		{ID: 2, Name: "changes", RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
	}}
}

// A runner pod requests its job's size and 6 GiB of storage: test 4500Mi
// and 2 CPUs, changes 256Mi and 250m. A node of 8 GiB holds both; the poll
// promises what it places, so a node of 4.5 GiB takes test and not changes
// beside it, though alone it fits either. A pod no node holds yet takes its
// room, and nodes that cannot be read take none.
func TestCISpawnerSpawnsOnlyWhatFitsTheNodes(t *testing.T) {
	node := func(mem int64) []NodeStorage {
		return []NodeStorage{{Name: "n1", Allocatable: 100 * gi, AllocatableCPU: 4000, AllocatableMemory: mem}}
	}
	for name, tc := range map[string]struct {
		nodes    []NodeStorage
		unplaced []UnplacedPod
		err      error
		want     []bool
	}{
		"room for both":        {nodes: node(8 * gi), want: []bool{true, true}},
		"room for test only":   {nodes: node(4500 * mib), want: []bool{true, false}},
		"room for changes":     {nodes: node(4 * gi), want: []bool{false, true}},
		"a pending pod's room": {nodes: node(8 * gi), unplaced: []UnplacedPod{{Pod: "factory-agents-ci-8/ci-runner", Need: PodNeed{Memory: 4 * gi}}}, want: []bool{false, true}},
		"two nodes, one each": {nodes: []NodeStorage{{Name: "n1", Allocatable: 6 * gi, AllocatableCPU: 2000, AllocatableMemory: 4500 * mib},
			{Name: "n2", Allocatable: 6 * gi, AllocatableCPU: 250, AllocatableMemory: 256 * mib}}, want: []bool{true, true}},
		"nodes unreadable": {nodes: node(8 * gi), err: fmt.Errorf("apiserver says no"), want: []bool{false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			kube := newFakeKube()
			kube.nodes, kube.unplaced, kube.nodesErr = tc.nodes, tc.unplaced, tc.err
			spawner := newTestCISpawner(t, kube, testJobs())
			sizedRepos(spawner, codeSizes)
			spawner.poll(context.Background())
			for i, want := range tc.want {
				ns := fmt.Sprintf("factory-agents-ci-%d", i+1)
				if _, ok := kube.namespaces[ns]; ok != want {
					t.Errorf("namespace %s present = %v, want %v", ns, ok, want)
				}
			}
		})
	}
}

// sizedRepos has the spawner's repositories sized by sizes.
func sizedRepos(spawner *CISpawner, sizes *policy.CIConfig) {
	repos := []CIRepo{{Repo: codeCIRepos[0].Repo, Token: "registrar-tok", CI: sizes}}
	spawner.cfg.Repos = func(context.Context) ([]CIRepo, error) { return repos, nil }
	spawner.cfg.Placer.Repos = spawner.cfg.Repos
}

// The room reserves the 10 GiB cap of every cache the factory runs (a
// project's CI cache and its agents' cache) on every node, once per cache,
// whether or not a pod mounts it: the directory outlives its pods. Two
// pods of 6 GiB with one project's two caches need 12 + 2 x 10 = 32 GiB.
func TestCISpawnerReservesEveryCachesCapOnEveryNode(t *testing.T) {
	demo := CIRepo{Repo: codeCIRepos[0].Repo, Token: "registrar-tok", Cache: "cache-ci-demo", AgentCache: "cache-agent-demo", CacheGiB: 10}
	for name, tc := range map[string]struct {
		repos []CIRepo
		node  int64 // allocatable, GiB
		want  []bool
	}{
		"no room for the caps": {[]CIRepo{demo}, 25, []bool{false, false}},
		"one pod, two caps":    {[]CIRepo{demo}, 31, []bool{true, false}},
		"both pods, caps once": {[]CIRepo{demo}, 32, []bool{true, true}},
	} {
		t.Run(name, func(t *testing.T) {
			kube := newFakeKube()
			kube.nodes = []NodeStorage{{Name: "n1", Allocatable: tc.node * gi, AllocatableCPU: 8000, AllocatableMemory: 16 * gi}}
			spawner := newTestCISpawner(t, kube, testJobs())
			spawner.cfg.Repos = func(context.Context) ([]CIRepo, error) { return tc.repos, nil }
			spawner.cfg.Placer.Repos = spawner.cfg.Repos
			spawner.poll(context.Background())
			for i, want := range tc.want {
				ns := fmt.Sprintf("factory-agents-ci-%d", i+1)
				if _, ok := kube.namespaces[ns]; ok != want {
					t.Errorf("namespace %s present = %v, want %v", ns, ok, want)
				}
			}
		})
	}
}

// The runner pod is pinned to the node the room chose, with a required
// node affinity on the node's name, so the scheduler cannot place it on
// a node whose room the reserve took: the 6 GiB pod fits n2 (60 - 20 = 40
// free) and not n1 (25 - 20 = 5).
func TestCISpawnerPinsThePodToTheNodeItChose(t *testing.T) {
	kube := newFakeKube()
	kube.nodes = []NodeStorage{{Name: "n1", Allocatable: 25 * gi, AllocatableCPU: 8000, AllocatableMemory: 16 * gi},
		{Name: "n2", Allocatable: 60 * gi, AllocatableCPU: 8000, AllocatableMemory: 8 * gi}}
	hub := &ciHub{jobs: []CIJob{{ID: 1, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.cfg.Repos = func(context.Context) ([]CIRepo, error) {
		return []CIRepo{{Repo: codeCIRepos[0].Repo, Token: "registrar-tok", Cache: "cache-ci-demo", AgentCache: "cache-agent-demo", CacheGiB: 10}}, nil
	}
	spawner.cfg.Placer.Repos = spawner.cfg.Repos
	spawner.poll(context.Background())
	pod := kube.pods["factory-agents-ci-1/"+ciPodName]
	if pod == nil {
		t.Fatalf("no pod was created: %v", kube.ops)
	}
	want := map[string]any{"nodeAffinity": map[string]any{
		"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{"nodeSelectorTerms": []any{map[string]any{
			"matchFields": []any{map[string]any{"key": "metadata.name", "operator": "In", "values": []any{"n2"}}}}}}}}
	if got := pod.spec["spec"].(map[string]any)["affinity"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("affinity = %v, want %v", got, want)
	}
}

// Two heavy jobs of 4500Mi wait and each node has room for one: the poll
// places one on each and none twice on a node, and a third heavy job, of
// another pull request, stays queued while both run.
func TestCISpawnerPutsNoTwoHeavyJobsOnANodeWithRoomForOne(t *testing.T) {
	kube := newFakeKube()
	for _, n := range []string{"n1", "n2"} {
		kube.nodes = append(kube.nodes, NodeStorage{Name: n, Allocatable: 80 * gi, AllocatableCPU: 8000, AllocatableMemory: 8 * gi})
	}
	hub := &ciHub{jobs: []CIJob{
		{ID: 1, Name: "test", RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
		{ID: 2, Name: "test", RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
	}}
	spawner := newTestCISpawner(t, kube, hub)
	sizedRepos(spawner, codeSizes)
	spawner.poll(context.Background())
	var nodes []any
	for _, id := range []int{1, 2} {
		pod := kube.pods[fmt.Sprintf("factory-agents-ci-%d/%s", id, ciPodName)]
		if pod == nil {
			t.Fatalf("job %d got no pod", id)
		}
		terms := pod.spec["spec"].(map[string]any)["affinity"].(map[string]any)["nodeAffinity"].(map[string]any)["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)
		nodes = append(nodes, terms[0].(map[string]any)["matchFields"].([]any)[0].(map[string]any)["values"].([]any)[0])
	}
	if nodes[0] == nodes[1] {
		t.Fatalf("both heavy jobs pinned to %v", nodes[0])
	}
	for i := range kube.nodes {
		kube.nodes[i].RequestedMemory = 4500 * mib
	}
	hub.mu.Lock()
	hub.jobs = append(hub.jobs, CIJob{ID: 3, Name: "test", RunsOn: []string{"pr-untrusted"}, Status: "waiting"})
	hub.mu.Unlock()
	spawner.poll(context.Background())
	if _, ok := kube.namespaces["factory-agents-ci-3"]; ok {
		t.Fatal("a third heavy job was placed beside the two running ones")
	}
}

// A job no node has room for gets no pod, so the spawner raises the cause
// itself once the job has waited 10 minutes: at 10:00 the node's 25 GiB
// leave no room beside the caches' 20, at 10:09 nothing is raised, at
// 10:10 the cause stands from 10:10, and once the node has 26 GiB the job
// gets its pod and the cause is gone.
func TestCISpawnerRaisesAJobNoNodeHasRoomFor(t *testing.T) {
	kube := newFakeKube()
	kube.nodes = []NodeStorage{{Name: "n1", Allocatable: 25 * gi, AllocatableCPU: 8000, AllocatableMemory: 8 * gi}}
	hub := &ciHub{jobs: []CIJob{{ID: 1, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.cfg.Repos = func(context.Context) ([]CIRepo, error) {
		return []CIRepo{{Repo: codeCIRepos[0].Repo, Token: "registrar-tok", Cache: "cache-ci-demo", AgentCache: "cache-agent-demo", CacheGiB: 10}}, nil
	}
	spawner.cfg.Placer.Repos = spawner.cfg.Repos
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	spawner.now = func() time.Time { return at }
	var holds []RunnerHold
	spawner.RaiseStarts(func(_ context.Context, h []RunnerHold, _ bool, _ time.Time) error {
		holds = h
		return nil
	})
	spawner.poll(context.Background())
	at = at.Add(9 * time.Minute)
	spawner.poll(context.Background())
	if len(holds) != 0 {
		t.Fatalf("after 9 minutes: holds %+v, want none", holds)
	}
	at = at.Add(time.Minute)
	spawner.poll(context.Background())
	want := []RunnerHold{{Key: "no-room", Words: "no node has room for them", At: time.Date(2026, 11, 19, 10, 10, 0, 0, time.UTC),
		Lines: []string{"job 1 (pr-untrusted) gets no runner pod: no node has 6Gi of ephemeral storage free beside the caches' 20Gi"}}}
	if !reflect.DeepEqual(holds, want) {
		t.Fatalf("after 10 minutes: holds %+v, want %+v", holds, want)
	}
	kube.nodes[0].Allocatable = 26 * gi
	at = at.Add(time.Minute)
	spawner.poll(context.Background())
	if _, ok := kube.namespaces["factory-agents-ci-1"]; !ok || len(holds) != 0 {
		t.Fatalf("with room: namespace present %v, holds %+v; want the pod and no cause", ok, holds)
	}
}

// A node with room for the pod's storage but not for its memory (1 GiB, with
// 2 GiB allocatable and 1.5 GiB requested), or its CPU (1 CPU, with 1.5 CPU
// allocatable and 1 CPU requested), takes no pod; a node with a NoSchedule or
// NoExecute taint, which a runner pod does not tolerate, takes none either,
// however much it has free: the pod goes to the untainted n3, and a taint
// that only prefers (PreferNoSchedule) does not keep it off.
func TestCISpawnerFitsCPUMemoryAndTaintsBesideStorage(t *testing.T) {
	big := 200 * gi
	for name, tc := range map[string]struct {
		nodes []NodeStorage
		want  string // the node the pod is pinned to, "" for none
	}{
		"memory short": {[]NodeStorage{{Name: "n1", Allocatable: big, AllocatableCPU: 4000, AllocatableMemory: 2 * gi, RequestedMemory: 3 * gi / 2}}, ""},
		"cpu short":    {[]NodeStorage{{Name: "n1", Allocatable: big, AllocatableCPU: 1500, RequestedCPU: 1000, AllocatableMemory: 8 * gi}}, ""},
		"all room":     {[]NodeStorage{{Name: "n1", Allocatable: big, AllocatableCPU: 4000, AllocatableMemory: 8 * gi}}, "n1"},
		"tainted roomier": {[]NodeStorage{
			{Name: "n1", Allocatable: big, AllocatableCPU: 4000, AllocatableMemory: 16 * gi, Taints: []NodeTaint{{Key: "dedicated", Effect: "NoSchedule"}}},
			{Name: "n3", Allocatable: 60 * gi, AllocatableCPU: 4000, AllocatableMemory: 8 * gi}}, "n3"},
		"a NoExecute taint": {[]NodeStorage{{Name: "n1", Allocatable: big, AllocatableCPU: 4000, AllocatableMemory: 8 * gi, Taints: []NodeTaint{{Key: "k", Effect: "NoExecute"}}}}, ""},
		"a soft taint":      {[]NodeStorage{{Name: "n1", Allocatable: big, AllocatableCPU: 4000, AllocatableMemory: 8 * gi, Taints: []NodeTaint{{Key: "k", Effect: "PreferNoSchedule"}}}}, "n1"},
	} {
		t.Run(name, func(t *testing.T) {
			kube := newFakeKube()
			kube.nodes = tc.nodes
			hub := &ciHub{jobs: []CIJob{{ID: 1, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
			spawner := newTestCISpawner(t, kube, hub)
			spawner.poll(context.Background())
			pod := kube.pods["factory-agents-ci-1/"+ciPodName]
			if (pod != nil) != (tc.want != "") {
				t.Fatalf("pod created = %v, want node %q", pod != nil, tc.want)
			}
			if pod != nil {
				terms := pod.spec["spec"].(map[string]any)["affinity"].(map[string]any)["nodeAffinity"].(map[string]any)["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)
				if got := terms[0].(map[string]any)["matchFields"].([]any)[0].(map[string]any)["values"]; !reflect.DeepEqual(got, []any{tc.want}) {
					t.Fatalf("pinned to %v, want %s", got, tc.want)
				}
			}
		})
	}
}

// Each cache counts once at its project's cap, whatever the number of
// repositories that name it.
func TestCacheReserveCountsEachCacheOnce(t *testing.T) {
	repos := []CIRepo{
		{Cache: "cache-ci-a", AgentCache: "cache-agent-a", CacheGiB: 10},
		{Cache: "cache-ci-a", AgentCache: "cache-agent-a", CacheGiB: 10},
		{Cache: "cache-ci-b", AgentCache: "cache-agent-b", CacheGiB: 2},
		{},
	}
	if got := cacheReserve(repos); got != 24*gi {
		t.Fatalf("reserve = %d GiB, want 2 caches x 10 GiB + 2 caches x 2 GiB", got/gi)
	}
}

// A cache's claim requests its project's cap, which infra's setup prunes
// the directory to.
func TestCacheClaimRequestsTheCap(t *testing.T) {
	got := cacheClaim("cache-ci-m", 2)["spec"].(map[string]any)["resources"].(map[string]any)["requests"].(map[string]any)["storage"]
	if got != "2Gi" {
		t.Fatalf("storage request = %v, want 2Gi", got)
	}
}

// The real client reads the schedulable nodes (a cordoned or NotReady one
// gives no room) and every live pod of the cluster, in every namespace,
// page by page, as the scheduler counts them: a pod's request is the larger
// of its containers' sum and its largest init container, plus its
// overhead; a pod with no node counts on the node a required node
// affinity on the node's name pins it to, else it is unplaced; a pod with
// a quantity it cannot read fills its node.
func TestNodeStorageReadsNodesAndPodRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			fmt.Fprint(w, `{"items":[
			 {"metadata":{"name":"n1"},"spec":{"taints":[{"key":"dedicated","value":"ci","effect":"NoSchedule"}]},"status":{"allocatable":{"ephemeral-storage":"96000000000","cpu":"4","memory":"16Gi"},"conditions":[{"type":"Ready","status":"True"}]}},
			 {"metadata":{"name":"n2"},"status":{"allocatable":{"ephemeral-storage":"80Gi"},"conditions":[{"type":"Ready","status":"True"}]}},
			 {"metadata":{"name":"n3"},"spec":{"unschedulable":true},"status":{"allocatable":{"ephemeral-storage":"90Gi"},"conditions":[{"type":"Ready","status":"True"}]}},
			 {"metadata":{"name":"n4"},"status":{"allocatable":{"ephemeral-storage":"90Gi"},"conditions":[{"type":"Ready","status":"False"}]}}]}`)
		case "/api/v1/pods":
			if got := r.URL.Query().Get("fieldSelector"); got != "status.phase!=Succeeded,status.phase!=Failed" {
				t.Errorf("fieldSelector = %q", got)
			}
			if r.URL.Query().Get("limit") != "200" {
				t.Errorf("limit = %q, want 200", r.URL.Query().Get("limit"))
			}
			switch r.URL.Query().Get("continue") {
			case "":
				fmt.Fprint(w, `{"metadata":{"continue":"page2"},"items":[
				 {"metadata":{"namespace":"factory-agents-1","name":"a"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"ephemeral-storage":"18Gi","cpu":"500m","memory":"1Gi"}}},{"resources":{"requests":{"ephemeral-storage":"2Gi","cpu":"1","memory":"2Gi"}}}],"initContainers":[{"resources":{"requests":{"ephemeral-storage":"18Gi","cpu":"2","memory":"1Gi"}}}]}},
				 {"metadata":{"namespace":"factory-agents-1","name":"b"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"cpu":"1"}}}]}}]}`)
			case "page2":
				fmt.Fprint(w, `{"metadata":{"continue":"page3"},"items":[
				 {"metadata":{"namespace":"factory-agents-1","name":"c"},"spec":{"nodeName":"n2","containers":[{"resources":{"requests":{"ephemeral-storage":"1Gi"}}}],"initContainers":[{"resources":{"requests":{"ephemeral-storage":"22Gi"}}}]}},
				 {"metadata":{"namespace":"factory-agents-1","name":"d"},"spec":{"containers":[{"resources":{"requests":{"ephemeral-storage":"22Gi"}}}]}},
				 {"metadata":{"namespace":"factory-agents-ci-7","name":"ci-runner"},"spec":{"affinity":{"nodeAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchFields":[{"key":"metadata.name","operator":"In","values":["n1"]}]}]}}},"containers":[{"resources":{"requests":{"ephemeral-storage":"6Gi","cpu":"1","memory":"1Gi"}}}]}},
				 {"metadata":{"namespace":"factory-agents-1","name":"cordoned"},"spec":{"nodeName":"n3","containers":[{"resources":{"requests":{"ephemeral-storage":"50Gi"}}}]}}]}`)
			case "page3":
				fmt.Fprint(w, `{"metadata":{},"items":[
				 {"metadata":{"namespace":"forgejo","name":"runner"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"ephemeral-storage":"50Gi"}}}]}},
				 {"metadata":{"namespace":"kube-system","name":"dns"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"cpu":"250m","memory":"512Mi"}}}],"overhead":{"cpu":"50m","memory":"64Mi"}}},
				 {"metadata":{"namespace":"factory-agents-1","name":"worker-s-x1"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"ephemeral-storage":"22Gi","cpu":"250m","memory":"4Gi"}}}]}},
				 {"metadata":{"namespace":"forgejo","name":"odd"},"spec":{"nodeName":"n2","containers":[{"resources":{"requests":{"ephemeral-storage":"banana"}}}]}}]}`)
			default:
				t.Errorf("unexpected page %s", r.URL)
			}
		default:
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := SaDirForTest(dir)
	t.Cleanup(func() { SaDirForTest(old) })
	nodes, unplaced, err := (&InClusterKube{Host: srv.URL, HTTP: srv.Client()}).NodeStorage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// n1: 20 GiB (a: max(18+2, 18)) + 50 GiB (runner); n2: 22 GiB (c: max(1, 22)),
	// then the unreadable pod fills it; n3 and n4 are no nodes. n1's CPU: pod a
	// max(500m + 1 CPU, 2 CPU init) = 2000m, pod b 1000m, kube-system's dns 250m
	// and its overhead 50m: 3300m; its memory: a max(1Gi + 2Gi, 1Gi) = 3Gi, dns
	// 512Mi and its overhead 64Mi: 3Gi + 576Mi. The session pod worker-s-x1 adds
	// 22 GiB, 250m and 4Gi. Every pod is listed in Pods. The runner pod pinned
	// to n1 adds 6 GiB, 1000m and 1Gi before it has a node: n1 holds 98 GiB,
	// 4550m and 8Gi + 576Mi. d, pinned nowhere, is unplaced.
	want := []NodeStorage{{Name: "n1", Allocatable: 96000000000, Requested: 98 * gi, AllocatableCPU: 4000, RequestedCPU: 4550,
		AllocatableMemory: 16 * gi, RequestedMemory: 8*gi + 576<<20, Pods: []string{"factory-agents-1/a", "factory-agents-1/b", "factory-agents-ci-7/ci-runner", "forgejo/runner", "kube-system/dns", "factory-agents-1/worker-s-x1"},
		Taints: []NodeTaint{{"dedicated", "ci", "NoSchedule"}}},
		{Name: "n2", Allocatable: 80 * gi, Requested: 80 * gi, Pods: []string{"factory-agents-1/c", "forgejo/odd"}}}
	if fmt.Sprint(nodes) != fmt.Sprint(want) || !reflect.DeepEqual(unplaced, []UnplacedPod{{Pod: "factory-agents-1/d", Need: PodNeed{Storage: 22 * gi}}}) {
		t.Fatalf("nodes %v, unplaced %v; want %v and d's 22 GiB", nodes, unplaced, want)
	}
}

// Every form of a Kubernetes quantity reads as bytes, rounded up.
func TestParseBytesReadsEveryQuantityForm(t *testing.T) {
	for q, want := range map[string]int64{
		"": 0, "0": 0, "123": 123, "96000000000": 96000000000, "18Gi": 18 << 30, "1536Mi": 1536 << 20, "1.5Gi": 3 << 29,
		"1k": 1000, "2M": 2e6, "3G": 3e9, "4T": 4e12, "1P": 1e15, "1Pi": 1 << 50, "1e9": 1e9, "129e6": 129e6, "12E3": 12000,
		"1E": 1e18, "500m": 1, "1500m": 2, "1u": 1, "1Ki": 1024,
	} {
		if got, err := parseBytes(q); err != nil || got != want {
			t.Errorf("parseBytes(%q) = %d, %v; want %d", q, got, err, want)
		}
	}
	for _, q := range []string{"banana", "-1Gi", "1Xi", "Gi", "1e30"} {
		if got, err := parseBytes(q); err == nil {
			t.Errorf("parseBytes(%q) = %d, want an error", q, got)
		}
	}
}

// With no job waiting, a poll reads no node.
func TestCISpawnerReadsNodesOnlyForAWaitingJob(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	if kube.nodeReads != 0 {
		t.Fatalf("node reads = %d with no job waiting, want 0", kube.nodeReads)
	}
	hub.jobs = []CIJob{{ID: 1, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}
	spawner.poll(context.Background())
	if kube.nodeReads != 1 {
		t.Fatalf("node reads = %d with a job waiting, want 1", kube.nodeReads)
	}
}

// A smoke runner requests 6 GiB as every runner does. The node keeps 10
// GiB for the project's cache (the smoke test's repository names one):
// with 10 + 6 = 16 GiB it takes the first waiting smoke job, and the
// second stays queued.
func TestCISpawnerFitsSmokeRunnersToo(t *testing.T) {
	kube := newFakeKube()
	kube.nodes = []NodeStorage{{Name: "n1", Allocatable: 16 * gi, AllocatableCPU: 8000, AllocatableMemory: 16 * gi}}
	hub := &smokeHub{jobs: []CIJob{smokeJob(11, "waiting", "h-11", 0), smokeJob(12, "waiting", "h-12", 0)},
		tasks: []ActionTask{{ID: 501, RunNumber: 7}}, runs: demoRuns}
	spawner, _ := hub.spawner(t, kube)
	spawner.poll(context.Background())
	for id, want := range map[string]bool{"factory-agents-ci-11": true, "factory-agents-ci-12": false} {
		if _, ok := kube.namespaces[id]; ok != want {
			t.Errorf("namespace %s present = %v, want %v", id, ok, want)
		}
	}
}

// A failed read of the pods fails the whole read, so the job stays queued
// instead of counting without them: a node can hold forgejo's runner of
// 50 GiB.
func TestNodeStorageFailsWhenThePodsCannotBeRead(t *testing.T) {
	pods := http.StatusForbidden
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"n1"},"status":{"allocatable":{"ephemeral-storage":"80Gi"},"conditions":[{"type":"Ready","status":"True"}]}}]}`)
		case "/api/v1/pods":
			if pods != http.StatusOK {
				http.Error(w, "forbidden", pods)
				return
			}
			fmt.Fprint(w, `{"metadata":{},"items":[{"metadata":{"namespace":"forgejo","name":"runner"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"ephemeral-storage":"50Gi"}}}]}}]}`)
		default:
			t.Errorf("unexpected call %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := SaDirForTest(dir)
	t.Cleanup(func() { SaDirForTest(old) })
	k := &InClusterKube{Host: srv.URL, HTTP: srv.Client()}
	if _, _, err := k.NodeStorage(context.Background()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden from the pods list", err)
	}
	pods = http.StatusOK
	nodes, _, err := k.NodeStorage(context.Background())
	if err != nil || len(nodes) != 1 || nodes[0].Requested != 50*gi {
		t.Fatalf("nodes %v, err %v; want n1 with the runner's 50 GiB", nodes, err)
	}
}

func TestParseMilliReadsCPUQuantities(t *testing.T) {
	for q, want := range map[string]int64{"": 0, "1": 1000, "0.5": 500, "500m": 500, "1500m": 1500, "2": 2000, "0.0005": 1} {
		if got, err := parseMilli(q); err != nil || got != want {
			t.Errorf("parseMilli(%q) = %d, %v; want %d", q, got, err, want)
		}
	}
	for _, q := range []string{"-1", "x", "1Gi"} {
		if got, err := parseMilli(q); err == nil {
			t.Errorf("parseMilli(%q) = %d, want an error", q, got)
		}
	}
}
