package chain_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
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

// Two heavy jobs wait and each node has room for one: the poll promises
// what it places, so they go to two nodes, and a third stays queued while
// both pods hold their room, logged once over three polls.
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
		r.poll()
		r.poll()
		if r.namespace(3) != nil {
			t.Fatal("a third heavy job was placed beside the two")
		}
		if n := strings.Count(r.logs.String(), "ci spawner: job 3 (pr-untrusted, test) stays queued: no node has"); n != 1 {
			t.Fatalf("the line of job 3 stands %d times, want once:\n%s", n, r.logs)
		}
	})
}

// raises records what the spawner hands its raise, poll by poll.
type raises struct {
	mu  sync.Mutex
	got []raised
}

type raised struct {
	holds   []chain.RunnerHold
	started bool
	at      time.Time
}

func (x *raises) hook(r *ciRig) {
	r.before = append(r.before, func(s *chain.CISpawner) {
		s.RaiseStarts(func(_ context.Context, h []chain.RunnerHold, started bool, at time.Time) error {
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
		want := []chain.RunnerHold{{Key: "no-room", Words: "no node has room for them", At: time.Date(2000, 1, 1, 0, 10, 0, 0, time.UTC),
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

// A job that waits for the room of a running runner pod is in a queue: no
// cause is raised however long that pod runs, and the ten minutes count
// from the poll after it ended.
func TestAJobBehindARunningRunnerPodIsNotRaised(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.node("n1", "80Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(0, codeSizes))
	r.job(1, "test", "pr-untrusted")
	r.run(func() {
		r.setPod(1, `{"phase":"Running"}`)
		r.job(2, "test", "pr-untrusted")
		r.wait(30 * time.Minute)
		if got := x.last(); len(got.holds) != 0 || !got.started {
			t.Fatalf("behind a running pod for 30 minutes: %+v", got)
		}
		r.setPod(1, `{"phase":"Pending"}`)
		r.wait(9 * time.Minute)
		if h := x.last().holds; len(h) != 0 {
			t.Fatalf("9 minutes after the pod stopped running: %+v", h)
		}
		r.wait(2 * time.Minute)
		if h := x.last().holds; len(h) != 1 || h[0].Key != "no-room" {
			t.Fatalf("11 minutes after the pod stopped running: %+v", h)
		}
	})
}

// A session pod holds a node's memory: a job that would fit the node but
// for that pod waits in a queue behind the factory's own work, so no cause
// is raised however long the pod runs, and the ten minutes count from the
// poll after it ended.
func TestAJobBehindARunningSessionPodIsNotRaised(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.node("n1", "80Gi", "8", "8Gi", "[]")
	r.node("n2", "80Gi", "8", "2Gi", "[]")
	r.setRepos(codeCIRepo(0, codeSizes))
	session := "/api/v1/namespaces/factory-agents-t1/pods/worker-s1"
	r.api.Put(session, `{"metadata":{"namespace":"factory-agents-t1","name":"worker-s1"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"memory":"4Gi"}}}]},"status":{"phase":"Running"}}`)
	r.job(1, "test", "pr-untrusted")
	r.run(func() {
		r.wait(30 * time.Minute)
		if got := x.last(); len(got.holds) != 0 {
			t.Fatalf("behind a session pod for 30 minutes: %+v", got)
		}
		r.api.Put(session, `{"metadata":{"namespace":"factory-agents-t1","name":"worker-s1"},"spec":{"nodeName":"n1"},"status":{"phase":"Succeeded"}}`)
		r.api.Put("/api/v1/namespaces/other/pods/db", `{"metadata":{"namespace":"other","name":"db"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"memory":"4Gi"}}}]},"status":{"phase":"Running"}}`)
		r.wait(9 * time.Minute)
		if h := x.last().holds; len(h) != 0 {
			t.Fatalf("9 minutes after the session pod made room for another pod: %+v", h)
		}
		r.wait(2 * time.Minute)
		if h := x.last().holds; len(h) != 1 || h[0].Key != "no-room" {
			t.Fatalf("11 minutes after the session pod made room for another pod: %+v", h)
		}
	})
}

// A job no node could hold even empty waits for nothing: a running session
// pod does not make its wait a queue.
func TestAJobNoNodeCouldHoldIsRaisedBesideASessionPod(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.node("n1", "16Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(10, nil))
	r.api.Put("/api/v1/namespaces/factory-agents-t1/pods/worker-s1", `{"metadata":{"namespace":"factory-agents-t1","name":"worker-s1"},"spec":{"nodeName":"n1"},"status":{"phase":"Running"}}`)
	r.job(1, "check", "pr-untrusted")
	r.run(func() {
		r.wait(10 * time.Minute)
		if h := x.last().holds; len(h) != 1 || h[0].Key != "no-room" {
			t.Fatalf("after 10 minutes: %+v", h)
		}
	})
}

// Three heavy jobs wait, the oldest a build job, Forgejo lists them newest
// first, and the one node has room for one: the job that has waited
// longest gets it, whatever its label.
func TestTheOldestWaitingJobGetsTheRoom(t *testing.T) {
	r := newCIRig(t)
	r.noMachines = true
	r.node("n1", "80Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(0, codeSizes))
	r.job(1, "test", "pr-untrusted-build")
	r.job(2, "test", "pr-untrusted")
	r.job(3, "test", "pr-untrusted")
	r.run(func() {
		if got := r.namespaces(); !slices.Equal(got, []string{ns(1)}) {
			t.Fatalf("namespaces %v, want only job 1's", got)
		}
	})
}
