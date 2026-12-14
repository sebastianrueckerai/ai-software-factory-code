package chain_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// pinned is the node the runner pod of job id is pinned to.
func (r *ciRig) pinned(id int64) string {
	r.t.Helper()
	pod := r.pod(id)
	if pod == nil {
		r.t.Fatalf("job %d has no pod", id)
	}
	a, _ := spec(pod)["affinity"].(map[string]any)
	if a == nil {
		return ""
	}
	terms := a["nodeAffinity"].(map[string]any)["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)["nodeSelectorTerms"].([]any)
	return terms[0].(map[string]any)["matchFields"].([]any)[0].(map[string]any)["values"].([]any)[0].(string)
}

var codeSizes = &policy.CIConfig{Jobs: map[string]policy.CIJob{"test": {Memory: "4500Mi", CPU: "2"}}}

func codeCIRepo(cache int, sizes *policy.CIConfig) factoryd.CIRepo {
	r := factoryd.CIRepo{Repo: kernel.Repo{Owner: "sf", Name: "code"}, Token: ciCodeToken, CI: sizes}
	if cache > 0 {
		r.AgentCache, r.CacheGiB = "cache-agent-code", cache
	}
	return r
}

// A runner pod requests what its project's file sizes its job to, the
// default for a job the file does not name, 7 GiB of storage and the fixed
// limits, which are the namespace quota's and the LimitRange's; it carries
// its job's name as a label value, its priority class, and a command by
// absolute path. Its tmp holds a cold main checks run.
func TestARunnerPodIsSizedByItsJob(t *testing.T) {
	r := newCIRig(t)
	r.setRepos(codeCIRepo(0, codeSizes))
	r.cfg.PriorityClass = "factory-ci"
	r.job(1, "test", "pr-untrusted")
	r.job(2, "Smoke (staging)", "pr-untrusted")
	r.run(func() {
		for id, want := range map[int64]string{
			1: `{"requests":{"cpu":"2","memory":"4500Mi","ephemeral-storage":"7Gi"},"limits":{"cpu":"4","memory":"5Gi"}}`,
			2: `{"requests":{"cpu":"1","memory":"1Gi","ephemeral-storage":"7Gi"},"limits":{"cpu":"4","memory":"5Gi"}}`,
		} {
			sameJSON(t, fmt.Sprint("resources of job ", id), container(r.pod(id))["resources"], want)
		}
		sameJSON(t, "labels", r.pod(2)["metadata"].(map[string]any)["labels"], `{"app.kubernetes.io/name":"ci-runner","factory.ai/job":"Smoke--staging"}`)
		if spec(r.pod(1))["priorityClassName"] != "factory-ci" {
			t.Fatalf("priority class %v", spec(r.pod(1))["priorityClassName"])
		}
		quota := r.object("/api/v1/namespaces/" + ns(1) + "/resourcequotas/ci")["spec"]
		sameJSON(t, "quota", quota, `{"hard":{"pods":"1","requests.cpu":"4","requests.memory":"5Gi","limits.cpu":"4","limits.memory":"5Gi"}}`)
		lr := r.object("/api/v1/namespaces/" + ns(1) + "/limitranges/ci")["spec"]
		sameJSON(t, "limit range", lr, `{"limits":[{"type":"Container","default":{"cpu":"4","memory":"5Gi"},"defaultRequest":{"cpu":"1","memory":"1Gi"},"max":{"cpu":"4","memory":"5Gi"}}]}`)
		c := container(r.pod(1))
		sameJSON(t, "command", c["command"], `["/bin/sh","-c","umask 0000; exec \"$0\" \"$@\"","/usr/local/bin/forgejo-runner"]`)
		if env := envOf(c); env["GOMAXPROCS"] != "2" || !strings.HasPrefix(env["PATH"], "/cache/go/bin:") {
			t.Fatalf("env %v", env)
		}
	})
}

// The room holds a pod where its job's size fits a node: beside what the
// node's pods request and the cap of every cache the factory runs,
// counted once per cache; a node short of CPU or memory, or with a
// NoSchedule or NoExecute taint, holds none, and a taint that only prefers
// does not keep it off. The pod is pinned to the node the room chose.
func TestARunnerPodGoesWhereItsJobFits(t *testing.T) {
	for name, tc := range map[string]struct {
		nodes [][5]string // name, storage, cpu, memory, taints
		cache int
		want  string
	}{
		"no room beside the cache":  {[][5]string{{"n1", "16Gi", "8", "16Gi", "[]"}}, 10, ""},
		"room beside the cache":     {[][5]string{{"n1", "17Gi", "8", "16Gi", "[]"}}, 10, "n1"},
		"the node the cache leaves": {[][5]string{{"n1", "16Gi", "8", "16Gi", "[]"}, {"n2", "60Gi", "8", "8Gi", "[]"}}, 10, "n2"},
		"memory short":              {[][5]string{{"n1", "100Gi", "8", "4Gi", "[]"}}, 0, ""},
		"cpu short":                 {[][5]string{{"n1", "100Gi", "1500m", "16Gi", "[]"}}, 0, ""},
		"tainted":                   {[][5]string{{"n1", "100Gi", "8", "16Gi", `[{"key":"k","effect":"NoSchedule"}]`}, {"n3", "60Gi", "8", "8Gi", "[]"}}, 0, "n3"},
		"a NoExecute taint":         {[][5]string{{"n1", "100Gi", "8", "16Gi", `[{"key":"k","effect":"NoExecute"}]`}}, 0, ""},
		"a soft taint":              {[][5]string{{"n1", "100Gi", "8", "16Gi", `[{"key":"k","effect":"PreferNoSchedule"}]`}}, 0, "n1"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			for _, n := range tc.nodes {
				r.node(n[0], n[1], n[2], n[3], n[4])
			}
			r.setRepos(codeCIRepo(tc.cache, codeSizes))
			r.job(1, "test", "pr-untrusted")
			r.run(func() {
				if tc.want == "" {
					if r.pod(1) != nil {
						t.Fatalf("pod on %s, want none", r.pinned(1))
					}
					return
				}
				if got := r.pinned(1); got != tc.want {
					t.Fatalf("pinned to %q, want %q", got, tc.want)
				}
			})
		})
	}
}

// Two heavy jobs wait and each node has room for one: the poll promises
// what it places, so they go to two nodes, and a third stays queued while
// both pods hold their room.
func TestAPollPlacesNoTwoHeavyJobsOnANodeWithRoomForOne(t *testing.T) {
	r := newCIRig(t)
	r.node("n1", "80Gi", "8", "8Gi", "[]")
	r.node("n2", "80Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(0, codeSizes))
	r.job(1, "test", "pr-untrusted")
	r.job(2, "test", "pr-untrusted")
	r.run(func() {
		if a, b := r.pinned(1), r.pinned(2); a == b {
			t.Fatalf("both pinned to %s", a)
		}
		r.job(3, "test", "pr-untrusted")
		r.poll()
		if r.namespace(3) != nil {
			t.Fatal("a third heavy job was placed beside the two")
		}
		if !strings.Contains(r.logs.String(), "ci spawner: job 3 (pr-untrusted, test) stays queued: no node has") {
			t.Fatalf("log:\n%s", r.logs)
		}
	})
}

// Nodes that cannot be read admit nothing; with no job waiting a poll reads
// no node at all.
func TestUnreadableNodesAdmitNothingAndAnIdlePollReadsNone(t *testing.T) {
	r := newCIRig(t)
	r.run(func() {
		r.poll()
		for _, req := range r.api.Requests() {
			if req.Path == "/api/v1/nodes" {
				t.Fatal("an idle poll read the nodes")
			}
		}
		r.kubeOut.add("GET", "/api/v1/nodes", 500, kubeStatus(500, "InternalError", "etcd down"), -1)
		r.job(1, "check", "pr-untrusted")
		r.poll()
		if r.namespace(1) != nil || len(r.registered()) != 0 || !strings.Contains(r.logs.String(), "ci spawner: job 1 (pr-untrusted) stays queued: the nodes cannot be read") {
			t.Fatalf("namespace %v, registered %v; log:\n%s", r.namespace(1) != nil, r.registered(), r.logs)
		}
	})
}

// raises records what the spawner hands its raise, poll by poll.
type raises struct {
	mu  sync.Mutex
	got []raised
}

type raised struct {
	holds   []factoryd.RunnerHold
	started bool
	at      time.Time
}

func (x *raises) hook(r *ciRig) {
	r.before = append(r.before, func(s *factoryd.CISpawner) {
		s.RaiseStarts(func(_ context.Context, h []factoryd.RunnerHold, started bool, at time.Time) error {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.got = append(x.got, raised{h, started, at})
			return nil
		})
	})
}

func (x *raises) count() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.got)
}

func (x *raises) last() raised {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.got[len(x.got)-1]
}

// A job no node has room for gets no pod, so the spawner raises the cause
// itself once it has waited ten minutes; once a node has room the job gets
// its pod and the cause is gone.
func TestAJobNoNodeHasRoomForIsRaised(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.node("n1", "16Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(10, nil))
	r.job(1, "check", "pr-untrusted")
	r.run(func() {
		r.wait(9 * time.Minute)
		if h := x.last().holds; len(h) != 0 {
			t.Fatalf("after 9 minutes: %+v", h)
		}
		r.poll()
		want := []factoryd.RunnerHold{{Key: "no-room", Words: "no node has room for them", At: time.Date(2000, 1, 1, 0, 10, 0, 0, time.UTC),
			Lines: []string{"job 1 (pr-untrusted) gets no runner pod: no node has 7Gi of ephemeral storage free beside the caches' 10Gi"}}}
		if got := x.last(); fmtHolds(got.holds) != fmtHolds(want) || got.started || !got.at.Equal(time.Date(2000, 1, 1, 0, 10, 0, 0, time.UTC)) {
			t.Fatalf("after 10 minutes: %+v, want %+v", got, want)
		}
		r.node("n1", "17Gi", "8", "8Gi", "[]")
		r.poll()
		if r.pod(1) == nil || len(x.last().holds) != 0 {
			t.Fatalf("with room: pod %v, holds %+v", r.pod(1) != nil, x.last().holds)
		}
	})
}

// A runner pod Pending for ten minutes hands the cause it waits on to the
// raise: a volume claim not bound, with its newest event; else the
// scheduler's refusal or the container that waits, with the pod's newest
// event. Each cause is one hold, its pods one line each. A running pod
// says runners start; a poll that cannot read a pod raises nothing.
func TestWhatARunnerPodWaitsOnIsRaised(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	for _, id := range []int64{71, 72, 73} {
		r.job(id, "check", "pr-untrusted")
	}
	r.run(func() {
		since := `"lastTransitionTime":"2000-01-01T00:00:30Z"`
		r.setPod(71, `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"SchedulerError","message":"binding volumes",`+since+`}]}`)
		r.setPod(72, `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"0/3 nodes are available: 3 Insufficient cpu.",`+since+`}]}`)
		r.setPod(73, `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"True",`+since+`}],"containerStatuses":[{"name":"runner","state":{"waiting":{"reason":"ContainerCreating"}}}]}`)
		r.api.Put("/api/v1/namespaces/"+ns(71)+"/persistentvolumeclaims/cache-ci-demo", `{"status":{"phase":"Pending"}}`)
		r.api.Put("/api/v1/namespaces/"+ns(71)+"/events/e1", `{"kind":"Event","involvedObject":{"kind":"PersistentVolumeClaim","name":"cache-ci-demo"},"reason":"ProvisioningFailed","message":"the shared path needs its switch","lastTimestamp":"2000-01-01T00:01:00Z"}`)
		r.api.Put("/api/v1/namespaces/"+ns(72)+"/events/e2", `{"kind":"Event","involvedObject":{"kind":"Pod","name":"ci-runner"},"reason":"FailedScheduling","message":"0/3 nodes are available: 3 Insufficient cpu.","lastTimestamp":"2000-01-01T00:01:00Z"}`)
		r.wait(10 * time.Minute) // 10:00, 9:30 Pending
		if h := x.last().holds; len(h) != 0 {
			t.Fatalf("9:30 Pending: %+v", h)
		}
		r.poll() // 11:00
		at := time.Date(2000, 1, 1, 0, 10, 30, 0, time.UTC)
		got := x.last()
		if len(got.holds) != 3 || got.started {
			t.Fatalf("holds %+v, started %v", got.holds, got.started)
		}
		want := fmtHolds([]factoryd.RunnerHold{
			{Key: "claim", Words: "a volume claim is not bound", At: at, Lines: []string{"the volume claim cache-ci-demo in " + ns(71) + " is Pending: ProvisioningFailed: the shared path needs its switch"}},
			{Key: "unscheduled", Words: "no node takes them", At: at, Lines: []string{"the runner pod in " + ns(72) + " waits: Unschedulable: 0/3 nodes are available: 3 Insufficient cpu.; its newest event: FailedScheduling: 0/3 nodes are available: 3 Insufficient cpu."}},
		})
		if fmtHolds(got.holds[:2]) != want || got.holds[2].Key != "wait/ContainerCreating" || got.holds[2].Words != "a container waits with ContainerCreating" {
			t.Fatalf("holds\n%v\nwant\n%v and the wait of job 73", got.holds, want)
		}
		r.setPod(72, `{"phase":"Running"}`)
		r.poll()
		if got := x.last(); len(got.holds) != 2 || !got.started {
			t.Fatalf("job 72 runs: %+v", got)
		}
		n := x.count()
		r.kubeOut.add("GET", "/api/v1/namespaces/"+ns(71)+"/pods/ci-runner", 500, kubeStatus(500, "InternalError", "gone"), 1)
		r.poll()
		if x.count() != n {
			t.Fatalf("a poll that could not read a pod raised %+v", x.last())
		}
	})
}

// A raise that fails is logged.
func TestARaiseThatFailsIsLogged(t *testing.T) {
	r := newCIRig(t)
	r.before = append(r.before, func(s *factoryd.CISpawner) {
		s.RaiseStarts(func(context.Context, []factoryd.RunnerHold, bool, time.Time) error {
			return fmt.Errorf("the alerts are down")
		})
	})
	r.run(func() {
		if !strings.Contains(r.logs.String(), "ci spawner: the alerts of the runner pods' starts: the alerts are down") {
			t.Fatalf("log:\n%s", r.logs)
		}
	})
}

// Main CI's jobs on the trusted runner are timed from the poll that first
// saw them wait to the poll that sees them taken, never served.
func TestTrustedJobsAreTimedNotServed(t *testing.T) {
	r := newCIRig(t)
	q := factoryd.NewCIQueue(telemetry.Noop())
	r.cfg.Queue = q
	j := r.job(60, "check", "ubuntu-latest")
	r.run(func() {
		r.setJob(j, "running", 300)
		r.poll()
		if s, ok := q.Seconds(300); !ok || s != 60 || len(r.registered()) != 0 {
			t.Fatalf("task 300 queued %v %v, registered %v", s, ok, r.registered())
		}
	})
}

// The caches' reserve counts each cache once at its project's cap,
// however many repositories name it, and distinct caches add up.
func TestEachCacheIsReservedOnce(t *testing.T) {
	other := codeCIRepo(10, nil)
	other.Repo.Name, other.AgentCache = "other", "cache-agent-other"
	twin := codeCIRepo(10, nil)
	twin.Repo.Name = "twin"
	for name, tc := range map[string]struct {
		repos []factoryd.CIRepo
		want  bool
	}{
		"one cache named twice": {[]factoryd.CIRepo{codeCIRepo(10, nil), twin}, true},
		"two caches":            {[]factoryd.CIRepo{codeCIRepo(10, nil), other}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			r.node("n1", "17Gi", "8", "16Gi", "[]")
			r.setRepos(tc.repos...)
			r.job(1, "check", "pr-untrusted")
			r.run(func() {
				if (r.pod(1) != nil) != tc.want {
					t.Fatalf("pod %v, want %v: 7Gi beside 10Gi a cache", r.pod(1) != nil, tc.want)
				}
			})
		})
	}
}
