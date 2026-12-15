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
