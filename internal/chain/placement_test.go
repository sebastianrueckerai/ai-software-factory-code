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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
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
	r := factoryd.CIRepo{Repo: kernel.Repo{Owner: "sf", Name: "code"}, CI: sizes}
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

func (x *raises) all() []raised {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.got)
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
			Lines: []string{"job 1 (pr-untrusted) gets no runner pod: no node has 7Gi of ephemeral storage free beside the caches' 10Gi; it has waited 10m; " +
				"by the placer's read the nodes have n1 8.0Gi of memory, 8000m of CPU and 6.0Gi of ephemeral storage free"}}}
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

// A job whose pod would take the room an earlier card waits for is in a
// queue: no cause is raised however long the card waits on the factory's
// own work. Node n1 has 8Gi with a session pod of 5Gi on it; card w,
// waiting since before the job, needs 6Gi, which n1 holds once the session
// ends; the job's 2560Mi fits the 3Gi free but would leave 5.5Gi. Once the
// session pod has ended and a platform pod of 6Gi took its place, no pod of
// the factory's holds the card's room: the card keeps the job no longer,
// the job fits no node, and its cause is raised ten minutes on.
func TestAJobBehindAnEarlierCardThatWaitsIsNotRaised(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.node("n1", "80Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(0, &policy.CIConfig{Jobs: map[string]policy.CIJob{"check": {Memory: "2560Mi", CPU: "1"}}}))
	session := "/api/v1/namespaces/factory-agents-t1/pods/worker-s1"
	r.api.Put(session, `{"metadata":{"namespace":"factory-agents-t1","name":"worker-s1"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"memory":"5Gi"}}}]},"status":{"phase":"Running"}}`)
	since := time.Date(1999, 12, 31, 23, 0, 0, 0, time.UTC)
	r.placer = func(p *factoryd.Placer) {
		p.Need = func(string) kube.PodNeed { return kube.PodNeed{Memory: 6 << 30} }
		p.Namespace = func(id string) string { return "factory-agents-" + id }
		p.Cards = func(context.Context) ([]kernel.Task, error) {
			return []kernel.Task{{ID: "w", Track: "direct", QueueSince: &since}}, nil
		}
	}
	r.job(1, "check", "pr-untrusted")
	r.run(func() {
		r.wait(30 * time.Minute)
		if got := x.last(); len(got.holds) != 0 || r.namespace(1) != nil {
			t.Fatalf("behind the waiting card for 30 minutes: holds %+v, pod %v", got.holds, r.namespace(1) != nil)
		}
		r.api.Put(session, `{"metadata":{"namespace":"factory-agents-t1","name":"worker-s1"},"spec":{"nodeName":"n1"},"status":{"phase":"Succeeded"}}`)
		r.api.Put("/api/v1/namespaces/other/pods/db", `{"metadata":{"namespace":"other","name":"db"},"spec":{"nodeName":"n1","containers":[{"resources":{"requests":{"memory":"6Gi"}}}]},"status":{"phase":"Running"}}`)
		r.wait(9 * time.Minute)
		if h := x.last().holds; len(h) != 0 {
			t.Fatalf("9 minutes after the card's room went to a platform pod: %+v", h)
		}
		r.wait(2 * time.Minute)
		if h := x.last().holds; len(h) != 1 || h[0].Key != "no-room" {
			t.Fatalf("11 minutes after the card's room went to a platform pod: %+v", h)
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

// putPod stores pod path, Running on nodeName, with spec's containers.
func (r *ciRig) putPod(path, nodeName, containers string) {
	r.api.Put(path, `{"spec":{"nodeName":"`+nodeName+`",`+containers+`},"status":{"phase":"Running"}}`)
}

func memory(q string) string { return `{"resources":{"requests":{"memory":"` + q + `"}}}` }

func sidecarMemory(q string) string {
	return `{"restartPolicy":"Always","resources":{"requests":{"memory":"` + q + `"}}}`
}

// The double booking measured on the live factory. sf-1 and sf-2 hold
// 18770320Ki of memory, 18330.39Mi. On sf-1 the Forgejo runner's pod (64Mi
// beside its sidecars of 7Gi and 384Mi), the database's (768Mi beside its
// sidecar of 64Mi) and the other platform pods request 7616Mi, 832Mi and
// 4954Mi as the scheduler counts them, which leaves 4928.39Mi; sf-2's
// platform pods request 13402Mi and a batch pod 1Gi, which leaves
// 3904.39Mi. Job 1, a check of 4400Mi, goes to sf-1, and 528.39Mi stay.
// The batch pod ends, so at the next poll job 2, another check, goes to
// sf-2, the only node with 4400Mi, and 528.39Mi stay there too: job 3, a
// job-env-audit of 1Gi, fits no node and stays queued. Counted without the
// sidecars, sf-1 kept 1040.39Mi, and job 3's pod went there to stay Pending.
func TestAPollPlacesNoJobOnANodeItsSidecarsFill(t *testing.T) {
	r := newCIRig(t)
	r.api.Delete("/api/v1/nodes/n1")
	for _, n := range []string{"sf-1", "sf-2"} {
		r.node(n, "136962439280", "7950m", "18770320Ki", "[]")
	}
	r.putPod("/api/v1/namespaces/forgejo/pods/forgejo-runner", "sf-1",
		`"initContainers":[`+memory("64Mi")+`,`+sidecarMemory("7Gi")+`,`+sidecarMemory("384Mi")+`],"containers":[`+memory("64Mi")+`]`)
	r.putPod("/api/v1/namespaces/platform/pods/sf-cluster-3", "sf-1",
		`"initContainers":[`+memory("768Mi")+`,`+sidecarMemory("64Mi")+`],"containers":[`+memory("768Mi")+`]`)
	r.putPod("/api/v1/namespaces/platform/pods/rest-1", "sf-1", `"containers":[`+memory("4954Mi")+`]`)
	r.putPod("/api/v1/namespaces/platform/pods/rest-2", "sf-2", `"containers":[`+memory("13402Mi")+`]`)
	r.putPod("/api/v1/namespaces/platform/pods/batch", "sf-2", `"containers":[`+memory("1Gi")+`]`)
	r.setRepos(codeCIRepo(0, &policy.CIConfig{Jobs: map[string]policy.CIJob{"check": {Memory: "4400Mi", CPU: "2"}}}))
	r.job(1, "check", "pr-untrusted")
	r.run(func() {
		if got := r.pinned(1); got != "sf-1" {
			t.Fatalf("job 1 pinned to %q, want sf-1", got)
		}
		r.api.Delete("/api/v1/namespaces/platform/pods/batch")
		r.job(2, "check", "pr-untrusted")
		r.job(3, "job-env-audit", "pr-untrusted")
		r.poll()
		if got := r.pinned(2); got != "sf-2" {
			t.Fatalf("job 2 pinned to %q, want sf-2", got)
		}
		if r.namespace(3) != nil {
			t.Fatalf("job 3 pinned to %q, where 528.39Mi are free", r.pinned(3))
		}
		if !strings.Contains(r.logs.String(), "ci spawner: job 3 (pr-untrusted, job-env-audit) stays queued: no node has 1Gi of memory free") {
			t.Fatalf("no shortfall logged for job 3:\n%s", r.logs)
		}
	})
}

// A pod the next poll's read does not hold yet keeps the room promised to
// it: n1 and n2 have room for one heavy job each, job 1 goes to n1, and
// when the next poll's read of the pods lists no pod, job 2 goes to n2.
func TestAPromiseOutlastsThePollUntilAReadHoldsItsPod(t *testing.T) {
	r := newCIRig(t)
	r.node("n1", "80Gi", "8", "8Gi", "[]")
	r.node("n2", "80Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(0, codeSizes))
	r.job(1, "test", "pr-untrusted")
	r.run(func() {
		if got := r.pinned(1); got != "n1" {
			t.Fatalf("job 1 pinned to %q, want n1", got)
		}
		r.kubeOut.add("GET", "/api/v1/pods", 200, `{"items":[]}`, 1)
		r.job(2, "test", "pr-untrusted")
		r.poll()
		if got := r.pinned(2); got != "n2" {
			t.Fatalf("job 2 pinned to %q, want n2", got)
		}
	})
}

// A pinned pod the scheduler refuses room on its node is placed again. Job
// 1 goes to n1, which has 9Gi to n2's 8Gi, and a pod of 4Gi the spawner
// did not see takes n1's room before the runner's pod is bound: the pod
// stays Pending, Unschedulable for want of memory, from 00:00:30. The poll
// at 00:01:00 finds it refused for 30 seconds, tears its namespace down and
// takes room again: n1 has 5Gi beside the new pod, n2 8Gi, so the job goes
// to n2. Its first pod counts as no failed start and raises no cause.
func TestAPinnedPodTheSchedulerRefusesRoomIsPlacedAgain(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.node("n1", "80Gi", "8", "9Gi", "[]")
	r.node("n2", "80Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(0, codeSizes))
	r.job(1, "test", "pr-untrusted")
	r.run(func() {
		if got := r.pinned(1); got != "n1" {
			t.Fatalf("job 1 pinned to %q, want n1", got)
		}
		r.putPod("/api/v1/namespaces/other/pods/db", "n1", `"containers":[`+memory("4Gi")+`]`)
		r.setPod(1, `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable",`+
			`"message":"0/2 nodes are available: 1 Insufficient memory, 1 node(s) didn't satisfy plugin(s) [NodeAffinity].","lastTransitionTime":"2000-01-01T00:00:30Z"}]}`)
		r.poll()
		if got := r.pinned(1); got != "n2" {
			t.Fatalf("job 1 pinned to %q after the refusal, want n2:\n%s", got, r.logs)
		}
		if got := r.registered(); len(got) != 2 {
			t.Fatalf("runners registered %v, want job 1's twice", got)
		}
		if !strings.Contains(r.logs.String(), "ci spawner: factory-agents-ci-1: the scheduler refuses the runner pod of job 1 room on its node (Unschedulable: 0/2 nodes are available: 1 Insufficient memory") {
			t.Fatalf("the refusal is not logged:\n%s", r.logs)
		}
		if h := x.last().holds; len(h) != 0 {
			t.Fatalf("causes raised: %+v", h)
		}
	})
}

// A refusal the read cannot explain: the scheduler refuses job 1's pod on
// n1 for memory though no pod there takes it, as a request the read does
// not count would. Read alone, n1 keeps 9Gi to n2's 8Gi, so the job would
// go back to n1 and be refused again; the refusal holds n1 short of the
// pod's 4500Mi, and the job goes to n2.
func TestARunnerPodRefusedOnANodeTheReadGaveRoomGoesElsewhere(t *testing.T) {
	r := newCIRig(t)
	r.node("n1", "80Gi", "8", "9Gi", "[]")
	r.node("n2", "80Gi", "8", "8Gi", "[]")
	r.setRepos(codeCIRepo(0, codeSizes))
	r.job(1, "test", "pr-untrusted")
	r.run(func() {
		if got := r.pinned(1); got != "n1" {
			t.Fatalf("job 1 pinned to %q, want n1", got)
		}
		r.setPod(1, `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable",`+
			`"message":"0/2 nodes are available: 1 Insufficient memory, 1 node(s) didn't satisfy plugin(s) [NodeAffinity].","lastTransitionTime":"2000-01-01T00:00:30Z"}]}`)
		r.poll()
		if got := r.pinned(1); got != "n2" {
			t.Fatalf("job 1 pinned to %q after the refusal, want n2:\n%s", got, r.logs)
		}
	})
}

// movePause is the pause of a part's move, none while its card is "".
type movePause struct {
	mu sync.Mutex
	p  factoryd.PartPause
}

func (m *movePause) Pause(context.Context) (factoryd.PartPause, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.p, nil
}

func (m *movePause) StartPause(context.Context, string, string, time.Time) (time.Time, error) {
	return time.Time{}, nil
}

func (m *movePause) EndPause(context.Context, string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.p = factoryd.PartPause{}
	return nil
}

// Under the pause of a part's move a CI job gets no runner pod and stays queued
// in Forgejo. Its wait raises no alert and is logged once, and it keeps no room
// from a session that began to wait after it. Once the pause ends it gets its
// pod, and its queue time counts from there.
func TestThePauseOfAPartsMoveHoldsTheCIJobs(t *testing.T) {
	r := newCIRig(t)
	var x raises
	x.hook(r)
	r.setRepos(codeCIRepo(0, nil))
	pause := &movePause{p: factoryd.PartPause{CardID: "t-part", Issue: 40, Part: "the nodes (talos)", Repository: "sf/infra"}}
	r.placer = func(p *factoryd.Placer) { p.Pauses = pause }
	r.cfg.Queue = factoryd.NewCIQueue(telemetry.Noop(), nil)
	job := r.job(1, "check", "pr-untrusted")
	r.run(func() {
		r.wait(30 * time.Minute)
		if r.namespace(1) != nil {
			t.Fatal("the job got a runner under the pause")
		}
		if h := x.last().holds; len(h) != 0 {
			t.Errorf("a held job raises %+v", h)
		}
		if w := r.cfg.Queue.RoomWaits(); len(w) != 0 {
			t.Errorf("the held job stands in line for a node: %+v", w)
		}
		if n := strings.Count(r.logs.String(), "job 1 (pr-untrusted, check) stays queued: waits for the update of the nodes (talos), card #40: no session, check or merge starts until it ends"); n != 1 {
			t.Errorf("the log names the pause %d times, want once:\n%s", n, r.logs)
		}
		_ = pause.EndPause(t.Context(), "t-part")
		r.poll()
		if r.pod(1) == nil {
			t.Error("the job got no runner after the pause")
		}
		r.setJob(job, "running", 7)
		r.poll()
		// the poll that held it last, the one that placed it, and this one
		if s, ok := r.cfg.Queue.Seconds(7); !ok || s != 120 {
			t.Errorf("the job's queue time is %v s, %v; want the 2 minutes since the pause", s, ok)
		}
	})
}
