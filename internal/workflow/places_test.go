package workflow_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

const (
	gib = int64(1) << 30
	mib = int64(1) << 20
)

// The needs of a small session (a planner step), a coding session and a
// heavy CI job (the code repository's test job, as its project file sizes
// it).
var (
	smallNeed   = kube.PodNeed{Storage: 2 * gib, CPU: 250, Memory: gib}
	codingNeed  = kube.PodNeed{Storage: 7 * gib, CPU: 500, Memory: 4 * gib}
	heavyCINeed = kube.PodNeed{Storage: 6 * gib, CPU: 2000, Memory: 4500 * mib}
	hugeNeed    = kube.PodNeed{Storage: 7 * gib, CPU: 500, Memory: 16 * gib}
)

var codeCaches = factoryd.CIRepo{AgentCache: "cache-agent-code", CacheGiB: 10}

// kubeClient is the pod's client as NewInClusterKube builds it, pointed at the
// fake server by the service address and the service-account mount.
func kubeClient(t *testing.T, s *kubetest.Server) *kube.InClusterKube {
	t.Helper()
	old := kube.SaDirForTest(s.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", s.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", s.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// putNode stores a Ready node with the allocatable quantities, its taints a
// JSON list.
func putNode(api *kubetest.Server, name, storage, cpu, memory, taints string) {
	api.Put("/api/v1/nodes/"+name, `{"spec":{"taints":`+taints+`},"status":{"allocatable":{"ephemeral-storage":"`+storage+`","cpu":"`+cpu+`","memory":"`+memory+`"},
		"conditions":[{"type":"Ready","status":"True"}]}}`)
}

// putPod stores a pod on nodeName ("" for none yet) requesting the quantities.
func putPod(api *kubetest.Server, ns, name, nodeName, storage, cpu, memory string) {
	api.Put("/api/v1/namespaces/"+ns+"/pods/"+name, `{"spec":{"nodeName":"`+nodeName+`","containers":[{"resources":{"requests":
		{"ephemeral-storage":"`+storage+`","cpu":"`+cpu+`","memory":"`+memory+`"}}}]}}`)
}

// prodNodes are the three production nodes, sf-0 to sf-2: 12929.95Mi of
// memory, 83.51 GiB of storage and 7950m each, and platform pods that
// request 6451Mi, 5837Mi and 5018Mi of memory, leaving 6478.95Mi,
// 7092.95Mi and 7911.95Mi. The code repository's two caches of 10 GiB
// leave 63.51 GiB of storage on each.
func prodNodes(t *testing.T) *kubetest.Server {
	api := kubetest.New(t)
	for i, mem := range []int{6451, 5837, 5018} {
		name := fmt.Sprintf("sf-%d", i)
		putNode(api, name, "89671164575", "7950m", "13240272Ki", "[]")
		putPod(api, "platform", "platform-"+name, name, "", "", fmt.Sprintf("%dMi", mem))
	}
	return api
}

// placer places on api's nodes beside the repositories' caches. A card on
// track "plan" runs small sessions, any other track coding sessions; card
// id's session pods run in namespace ns-<id>.
func placer(t *testing.T, api *kubetest.Server, repos ...factoryd.CIRepo) *factoryd.Placer {
	return &factoryd.Placer{Kube: kubeClient(t, api),
		Repos: func(context.Context) ([]factoryd.CIRepo, error) { return repos, nil },
		Need: func(track string) kube.PodNeed {
			if track == "plan" {
				return smallNeed
			}
			return codingNeed
		},
		Namespace: func(id string) string { return "ns-" + id }}
}

// A node with room for one heavy CI job takes one. The second is refused
// while the first is promised, and the pod counts once when a read holds
// it; a small session still fits beside it. A released promise frees its
// room.
func TestAPromiseHoldsItsRoomUntilItsPodIsRead(t *testing.T) {
	api := prodNodes(t)
	for _, n := range []string{"sf-0", "sf-1"} {
		putNode(api, n, "89671164575", "7950m", "13240272Ki", `[{"key":"k","value":"v","effect":"NoSchedule"}]`)
	}
	p := placer(t, api, codeCaches)
	node, release, _, _, err := p.Take(context.Background(), "factory-agents-ci-1/ci-runner", heavyCINeed, time.Time{})
	if err != nil || node != "sf-2" {
		t.Fatalf("first heavy CI job placed on %q, %v; want sf-2", node, err)
	}
	const why = "no node has 4500Mi of memory free"
	if _, second, got, _, err := p.Take(context.Background(), "factory-agents-ci-2/ci-runner", heavyCINeed, time.Time{}); err != nil || second != nil || got != why {
		t.Fatalf("beside a promised one: placed %v, why %q, err %v; want %q", second != nil, got, err, why)
	}
	putPod(api, "factory-agents-ci-1", "ci-runner", "sf-2", "6Gi", "2", "4500Mi")
	if _, second, got, _, err := p.Take(context.Background(), "factory-agents-ci-2/ci-runner", heavyCINeed, time.Time{}); err != nil || second != nil || got != why {
		t.Fatalf("beside a running one: placed %v, why %q, err %v; want %q", second != nil, got, err, why)
	}
	if _, small, _, _, _ := p.Take(context.Background(), "factory-agents-t1/worker-s-1", smallNeed, time.Time{}); small == nil {
		t.Fatal("a small session was refused beside the heavy CI job: 3411.95Mi left")
	}
	release()

	p = placer(t, prodNodes(t))
	var releases []func()
	for i := range 3 {
		_, r, _, _, _ := p.Take(context.Background(), fmt.Sprintf("ns-%d/coding", i), codingNeed, time.Time{})
		releases = append(releases, r)
	}
	if _, r, _, _, _ := p.Take(context.Background(), "ns-3/coding", codingNeed, time.Time{}); r != nil {
		t.Fatal("a fourth coding session placed")
	}
	releases[0]()
	if _, r, _, _, _ := p.Take(context.Background(), "ns-3/coding", codingNeed, time.Time{}); r == nil {
		t.Fatal("a released promise left its room taken")
	}
}

// clockedNode is a placer on one node with 6Gi of memory free, and the
// clock of its promises.
func clockedNode(t *testing.T) (*factoryd.Placer, *time.Time) {
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "6Gi", "[]")
	p := placer(t, api)
	now := time.Date(2026, 12, 22, 18, 42, 0, 0, time.UTC)
	p.Now = func() time.Time { return now }
	return p, &now
}

// A pod has one promise, and a promise ends by itself 3 minutes after it
// was made. On 6Gi a retried Take of a coding pod's 4Gi replaces its own
// promise, so it is placed again; the 2Gi left refuse a second coding
// pod, and the replaced promise's release ends nothing. The promise
// refuses it 2m59s on and lets it in at 3m.
func TestAPodHasOnePromiseThatEndsAtItsBound(t *testing.T) {
	p, now := clockedNode(t)
	ctx := context.Background()
	_, first, _, _, _ := p.Take(ctx, "ns-x/worker-s-room-x", codingNeed, time.Time{})
	if _, again, why, _, err := p.Take(ctx, "ns-x/worker-s-room-x", codingNeed, time.Time{}); again == nil {
		t.Fatalf("a retried Take of one pod refused beside its own promise: %s %v", why, err)
	}
	const why = "a session needs 4Gi of memory, and no node has it free. 1 session holds the nodes."
	if _, r, got, _, _ := p.Take(ctx, "ns-y/worker-s-room-y", codingNeed, time.Time{}); r != nil || got != why {
		t.Fatalf("a second pod beside the promise: placed %v, why %q; want %q", r != nil, got, why)
	}
	first()
	if _, r, _, _, _ := p.Take(ctx, "ns-y/worker-s-room-y", codingNeed, time.Time{}); r != nil {
		t.Fatal("the replaced promise's release ended the promise that replaced it")
	}
	*now = now.Add(2*time.Minute + 59*time.Second)
	if _, r, _, _, _ := p.Take(ctx, "ns-y/worker-s-room-y", codingNeed, time.Time{}); r != nil {
		t.Fatal("a promise 2m59s old no longer counted")
	}
	*now = now.Add(time.Second)
	if _, r, why, _, err := p.Take(ctx, "ns-y/worker-s-room-y", codingNeed, time.Time{}); r == nil {
		t.Fatalf("a promise whose pod never appeared still took its room at 3m: %s %v", why, err)
	}
}

// A promise holds room on the node its pod is pinned to. On a (6Gi) and b
// (5Gi) a coding pod's 4Gi is promised on a, the node with the most memory
// free. A platform pod of 1536Mi then lands on a, which has 512Mi left
// beside the promise; b keeps its 5Gi, where a second coding pod goes.
func TestAPromiseHoldsRoomOnItsOwnNode(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "6Gi", "[]")
	putNode(api, "b", "89671164575", "7950m", "5Gi", "[]")
	p := placer(t, api)
	if node, r, why, _, err := p.Take(ctx, "ns-x/worker-s-room-x", codingNeed, time.Time{}); r == nil || node != "a" {
		t.Fatalf("the first coding pod: node %q, %s %v; want a", node, why, err)
	}
	putPod(api, "platform", "db", "a", "", "", "1536Mi")
	if node, r, why, _, err := p.Take(ctx, "ns-y/worker-s-room-y", codingNeed, time.Time{}); r == nil || node != "b" {
		t.Fatalf("the second coding pod: node %q, %s %v; want b", node, why, err)
	}
}

// A card's own promise is the room its wait took, not room another card
// holds: on 6Gi with card c's 4Gi promised, c is admitted, and card d,
// which has none, is refused in the 2Gi left.
func TestACardsOwnPromiseIsItsRoom(t *testing.T) {
	p, _ := clockedNode(t)
	if _, r, why, _, err := p.Take(context.Background(), "ns-c/worker-s-room-c", codingNeed, time.Time{}); r == nil {
		t.Fatalf("c's room refused: %s %v", why, err)
	}
	s := factorydtest.Store(t, "workflow")
	w, _ := bounded(s, p)
	if admit(t, s, w, "direct", "c") != 1 {
		t.Fatal("card c was refused beside its own promise")
	}
	if admit(t, s, w, "direct", "d") != 0 {
		t.Fatal("card d was admitted with 2Gi left")
	}
}

// A promise whose pod never appears holds a card's room for 3 minutes, no
// longer: on 6Gi a leaked 4Gi promise refuses a coding card, which is
// admitted on its next start 3 minutes on.
func TestAWaitingCardIsAdmittedOnceALeakedPromiseEnded(t *testing.T) {
	p, now := clockedNode(t)
	p.Take(context.Background(), "ns-gone/worker-s-room-gone", codingNeed, time.Time{})
	s := factorydtest.Store(t, "workflow")
	w, rec := bounded(s, p)
	if admit(t, s, w, "direct", "c") != 0 {
		t.Fatal("the card was admitted beside the leaked promise, 2Gi left")
	}
	*now = now.Add(3 * time.Minute)
	if err := w.Start(context.Background(), "c"); err != nil || fmt.Sprint(rec.ids) != "[c]" {
		t.Fatalf("after the promise's bound the start let %v through, %v; want [c]", rec.ids, err)
	}
}

// starts is the workflows a bounded start lets through.
type starts struct {
	factoryd.Workflows
	ids []string
}

func (s *starts) Start(_ context.Context, id string) error {
	s.ids = append(s.ids, id)
	return nil
}

func (s *starts) Signal(_ context.Context, id, name string, _ activityio.TaskSignal) error {
	s.ids = append(s.ids, name+" "+id)
	return nil
}

// bounded admits cards of project o/app, whose work_in_progress no test
// reaches, on the room places reads.
func bounded(s *factoryd.PGStore, places *factoryd.Placer) (factoryd.BoundedWorkflows, *starts) {
	rec := &starts{}
	w := factoryd.BoundedWorkflows{Workflows: rec, Store: s,
		Policy: func() policy.Tree {
			return policy.Tree{Projects: map[string]policy.ProjectConfig{"app": {Repository: "o/app", WorkInProgress: 100}}}
		}}
	w.Placer = places
	return w, rec
}

var issues int64

// admit files queued cards of track under ids and starts each through w;
// it answers how many started, in a row from the first.
func admit(t *testing.T, s *factoryd.PGStore, w factoryd.BoundedWorkflows, track string, ids ...string) int {
	t.Helper()
	n := 0
	for _, id := range ids {
		issues++
		if err := s.CreateTask(context.Background(), kernel.Task{ID: id, Kind: "agent", Track: track, Status: "queued", Repository: "o/app", IssueNumber: issues, BudgetEUR: 5}); err != nil {
			t.Fatal(err)
		}
		rec := w.Workflows.(*starts)
		before := len(rec.ids)
		if err := w.Start(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		if len(rec.ids) == before {
			return n
		}
		n++
	}
	return n
}

// A holder is counted by its session pod or its promise alone. On one node
// with 7809.95Mi left beside h1's running session, h2's admission promises
// it 4Gi: a heavy card is refused beside that promise (3713.95Mi left), as
// it is once h2's session pod took the promise over, and admitted beside
// h1 alone, and a plan card is admitted beside both.
func TestAHolderIsCountedByItsPodOrPromise(t *testing.T) {
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "13240272Ki", "[]")
	putPod(api, "ns-h1", "worker-s-h1", "a", "7Gi", "500m", "5120Mi")
	for _, c := range []struct {
		holders     []string
		track       string
		admitted    bool
		promiseOfH2 bool
		description string
	}{
		{[]string{"h1", "h2"}, "direct", false, false, "a heavy card beside a running session and an admission's promise"},
		{[]string{"h1", "h2"}, "plan", true, false, "a plan card with 3713.95Mi left"},
		{[]string{"h1"}, "direct", true, false, "a heavy card beside one running session"},
		{[]string{"h1", "h2"}, "direct", false, true, "a heavy card beside a running session and a session pod's promise"},
	} {
		s := factorydtest.Store(t, "workflow")
		p := placer(t, api)
		w, _ := bounded(s, p)
		if got := admit(t, s, w, "direct", c.holders...); got != len(c.holders) {
			t.Fatalf("%s: holders admitted = %d", c.description, got)
		}
		if c.promiseOfH2 {
			if _, release, why, _, err := p.Take(context.Background(), "ns-h2/worker-s-h2", codingNeed, time.Time{}); release == nil {
				t.Fatalf("h2's session pod refused: %s %v", why, err)
			}
		}
		if got := admit(t, s, w, c.track, "new") == 1; got != c.admitted {
			t.Errorf("%s: admitted %v, want %v", c.description, got, c.admitted)
		}
	}
}

// twoNodes are node a, 5Gi of memory with a CI runner's pod on it that
// requests 2Gi, and node b, 512Mi, which holds no work pod: 3Gi and 512Mi
// free now, 5Gi and 512Mi once the factory's work pods have ended.
func twoNodes(t *testing.T) *kubetest.Server {
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "5Gi", "[]")
	putNode(api, "b", "89671164575", "7950m", "512Mi", "[]")
	putPod(api, "factory-agents-ci-1", "ci-runner", "a", "6Gi", "1", "2Gi")
	return api
}

// setStatus moves the cards ids to status, finished now when it is done.
func setStatus(t *testing.T, s *factoryd.PGStore, status string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := s.DB().ExecContext(context.Background(), `UPDATE tasks SET status = $2, finished_at = CASE WHEN $2 = 'done' THEN now() END WHERE id = $1`, id, status); err != nil {
			t.Fatal(err)
		}
	}
}

// reason is card id's queue reason.
func reason(t *testing.T, s *factoryd.PGStore, id string) string {
	t.Helper()
	c, _, err := s.Task(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c.QueueReason
}

// A small card starts ahead of a waiting card the nodes cannot take now
// only in room that card does not need. On twoNodes the direct card's 4Gi
// fits no node. The first plan card's 1Gi goes to a, the node with the
// most memory free, and leaves a 4Gi once the CI pod has ended (5Gi less
// 1Gi), so it starts. The second fits only a too (2Gi free) and would
// leave 3Gi, so it waits behind the direct card, its reason naming it,
// while the direct card's reason still says it waits for room. A resumed
// direct card is passed the same way, and the second plan card's reason
// counts it. Once the CI pod has ended the direct card fits and is started
// first: a's 5Gi hold its 4Gi and the running plan card's 1Gi, and no node
// is left for the second plan card.
func TestASmallCardPassesAWaitingOneOnlyInRoomItDoesNotNeed(t *testing.T) {
	ctx := context.Background()
	for _, resumed := range []bool{false, true} {
		api := twoNodes(t)
		s := factorydtest.Store(t, "workflow")
		w, rec := bounded(s, placer(t, api))
		if admit(t, s, w, "direct", "old") != 0 {
			t.Fatal("the direct card was admitted with 3Gi and 1536Mi free")
		}
		old, _, _ := s.Task(ctx, "old")
		ahead := fmt.Sprintf("#%d first", old.IssueNumber)
		if resumed {
			if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET resumed_at = now(), queue_since = now(), queue_reason = 'resumed: work bound 0 live, 0 ahead' WHERE id = 'old'`); err != nil {
				t.Fatal(err)
			}
			ahead = "1 resumed first"
		}
		if admit(t, s, w, "plan", "p1") != 1 {
			t.Fatalf("resumed %v: the first plan card waits: %q", resumed, reason(t, s, "p1"))
		}
		setStatus(t, s, "running", "p1")
		if admit(t, s, w, "plan", "p2") != 0 {
			t.Fatalf("resumed %v: the second plan card took the direct card's room", resumed)
		}
		if got, want := reason(t, s, "p2"), "work bound 1 of 100, "+ahead; got != want {
			t.Errorf("resumed %v: the second plan card's reason = %q, want %q", resumed, got, want)
		}
		words := fmt.Sprintf("waits for #%d to start first", old.IssueNumber)
		if resumed {
			words = "waits for its turn to start"
		}
		if got := cardfaces.SlotWaitWords(reason(t, s, "p2")); got != words {
			t.Errorf("resumed %v: the second plan card %s, want %s", resumed, got, words)
		}
		if !resumed {
			if got, want := reason(t, s, "old"), "waits for a node: a session needs 4Gi of memory, and no node has it free. 1 check holds the nodes."; got != want {
				t.Errorf("the passed card's reason = %q, want %q", got, want)
			}
		}
		api.Delete("/api/v1/namespaces/factory-agents-ci-1/pods/ci-runner")
		rec.ids = nil
		factoryd.PullQueued(ctx, s, w)
		want := "[old]"
		if resumed {
			want = "[slot_free old]"
		}
		if fmt.Sprint(rec.ids) != want {
			t.Errorf("resumed %v: the pull started %v, want %s", resumed, rec.ids, want)
		}
	}
}

// sessions runs and ends card id's session: run puts its pod of need on
// node and moves the card to running, end deletes the pod and moves the
// card to done.
func sessions(t *testing.T, api *kubetest.Server, s *factoryd.PGStore) (run func(id, node string, need kube.PodNeed), end func(id string)) {
	run = func(id, node string, need kube.PodNeed) {
		putPod(api, "ns-"+id, "worker-s-"+id, node, fmt.Sprintf("%dMi", need.Storage/mib), fmt.Sprintf("%dm", need.CPU), fmt.Sprintf("%dMi", need.Memory/mib))
		setStatus(t, s, "running", id)
	}
	end = func(id string) {
		api.Delete("/api/v1/namespaces/ns-" + id + "/pods/worker-s-" + id)
		setStatus(t, s, "done", id)
	}
	return run, end
}

// No stream of small cards keeps a waiting card out of the room it needs.
// Node a holds one 4Gi pod or four 1Gi pods, node b two 1Gi pods; h's 4Gi
// session runs on a, and two direct cards wait behind it, each for room.
// Plan cards keep coming: each runs on b while b has room, a later one
// waits for room, and one starts on b once an earlier one ended. When h's
// pod ends, a's 4Gi go to the first direct card: the plan card that comes
// then waits behind it, the pull starts the direct card alone, and the
// second direct card and the plan cards wait for room.
func TestNoStreamOfSmallCardsKeepsAWaitingCardOutOfItsRoom(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "4Gi", "[]")
	putNode(api, "b", "89671164575", "7950m", "2Gi", "[]")
	s := factorydtest.Store(t, "workflow")
	w, rec := bounded(s, placer(t, api))
	run, end := sessions(t, api, s)
	if admit(t, s, w, "direct", "h") != 1 {
		t.Fatal("h was refused on an empty node")
	}
	run("h", "a", codingNeed)
	for _, id := range []string{"w1", "w2"} {
		if admit(t, s, w, "direct", id) != 0 {
			t.Fatalf("%s was admitted beside h's 4Gi", id)
		}
		if got := reason(t, s, id); got != "waits for a node: a session needs 4Gi of memory, and no node has it free. 1 session holds the nodes." {
			t.Fatalf("%s's reason = %q, want it waits for room", id, got)
		}
	}
	for _, id := range []string{"s1", "s2"} {
		if admit(t, s, w, "plan", id) != 1 {
			t.Fatalf("%s waits with room on b: %q", id, reason(t, s, id))
		}
		run(id, "b", smallNeed)
	}
	if admit(t, s, w, "plan", "s3") != 0 {
		t.Fatal("s3 was admitted with no room on a node")
	}
	if got := reason(t, s, "s3"); got != "waits for a node: a session needs 1Gi of memory, and no node has it free. 3 sessions hold the nodes." {
		t.Fatalf("s3's reason = %q, want it waits for room", got)
	}
	end("s1")
	rec.ids = nil
	factoryd.PullQueued(ctx, s, w)
	if fmt.Sprint(rec.ids) != "[s3]" {
		t.Fatalf("with 1Gi free on b the pull started %v, want [s3]", rec.ids)
	}
	run("s3", "b", smallNeed)
	end("h")
	if admit(t, s, w, "plan", "s4") != 0 {
		t.Fatal("s4 took a's room ahead of the direct card that waits for it")
	}
	w1, _, _ := s.Task(ctx, "w1")
	if got, want := reason(t, s, "s4"), fmt.Sprintf("work bound 2 of 100, #%d first", w1.IssueNumber); got != want {
		t.Fatalf("s4's reason = %q, want %q", got, want)
	}
	rec.ids = nil
	factoryd.PullQueued(ctx, s, w)
	if fmt.Sprint(rec.ids) != "[w1]" {
		t.Fatalf("with a's 4Gi free the pull started %v, want [w1]", rec.ids)
	}
	for id, mem := range map[string]string{"w2": "4Gi", "s4": "1Gi"} {
		if got := reason(t, s, id); got != "waits for a node: a session needs "+mem+" of memory, and no node has it free. 3 sessions hold the nodes." {
			t.Errorf("%s's reason = %q, want it waits for room", id, got)
		}
	}
}

// A card the nodes cannot take waits with the measured cause as its reason.
// Each of three nodes holds 8Gi, a platform pod of 1Gi and a check of
// 4500Mi, two CI jobs' and one gate's, and a and b a session of 1Gi, so a
// and b have 1644Mi free and c 2668Mi: no node has a coding session's 4Gi.
// Once c's check ended, c has 7Gi free and the card starts.
func TestACardWithNoRoomNamesTheChecksAndSessionsThatHoldTheNodes(t *testing.T) {
	api := kubetest.New(t)
	for node, check := range map[string][2]string{"a": {"ci-1", "ci-runner"}, "b": {"ci-2", "ci-runner"}, "c": {"ns-g", "repro-1"}} {
		putNode(api, node, "89671164575", "7950m", "8Gi", "[]")
		putPod(api, "platform", "platform-"+node, node, "", "", "1Gi")
		putPod(api, check[0], check[1], node, "6Gi", "2", "4500Mi")
	}
	putPod(api, "ns-s1", "worker-s-1", "a", "2Gi", "250m", "1Gi")
	putPod(api, "ns-s2", "worker-s-2", "b", "2Gi", "250m", "1Gi")
	s := factorydtest.Store(t, "workflow")
	w, _ := bounded(s, placer(t, api))
	if admit(t, s, w, "direct", "w1") != 0 {
		t.Fatal("w1 was admitted with 2668Mi free at most")
	}
	if got, want := reason(t, s, "w1"), "waits for a node: a session needs 4Gi of memory, and no node has it free. 3 checks and 2 sessions hold the nodes."; got != want {
		t.Errorf("w1's reason = %q, want %q", got, want)
	}
	api.Delete("/api/v1/namespaces/ns-g/pods/repro-1")
	if err := w.Start(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.Task(context.Background(), "w1"); err != nil || got.AdmittedAt == nil || got.QueueReason != "" {
		t.Errorf("w1 with 7Gi free on c = admitted %v, reason %q, %v; want it started", got.AdmittedAt, got.QueueReason, err)
	}
}

// A wait that the end of the factory's work does not end says so: a node of
// 8Gi holds other pods of 5Gi and a session of 1Gi, so 3Gi are free at most
// once the session ended, and a coding session needs 4Gi.
func TestAWaitThatOtherPodsHoldSaysItDoesNotEndByItself(t *testing.T) {
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "8Gi", "[]")
	putPod(api, "platform", "platform-a", "a", "", "", "5Gi")
	putPod(api, "ns-s1", "worker-s-1", "a", "2Gi", "250m", "1Gi")
	s := factorydtest.Store(t, "workflow")
	w, _ := bounded(s, placer(t, api))
	if admit(t, s, w, "direct", "w1") != 0 {
		t.Fatal("w1 was admitted with 2Gi free")
	}
	got := reason(t, s, "w1")
	if want := "waits for a node: a session needs 4Gi of memory, and no node has it free. Other pods hold the nodes, so this wait does not end when a session or a check ends."; got != want {
		t.Errorf("w1's reason = %q, want %q", got, want)
	}
	if sessionfacts.RoomWaitEnds(got) {
		t.Error("the wait counts as one that ends by itself")
	}
}

// Small sessions that run on the node a waiting card needs stay in its
// way: no new small card refills the room they leave, while one goes to a
// node the waiting card could never take. Node a has 6Gi and three planner
// sessions on it, 3Gi free; node b 2Gi, which no 4Gi pod fits. The direct
// card waits for room. On a, with the three sessions staying, a plan card
// would leave 2Gi, so the first two go to b, though a has more memory
// free. The third finds b full and waits behind the direct card. Once one
// of the three has ended, a's 4Gi go to the direct card, and none is left
// for the third.
func TestSmallSessionsOnTheNodeAWaitingCardNeedsStayInItsWay(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "6Gi", "[]")
	putNode(api, "b", "89671164575", "7950m", "2Gi", "[]")
	s := factorydtest.Store(t, "workflow")
	w, rec := bounded(s, placer(t, api))
	run, end := sessions(t, api, s)
	for _, id := range []string{"r1", "r2", "r3"} {
		if admit(t, s, w, "plan", id) != 1 {
			t.Fatalf("%s was refused on empty nodes", id)
		}
		run(id, "a", smallNeed)
	}
	if admit(t, s, w, "direct", "big") != 0 {
		t.Fatal("the direct card was admitted with 3Gi free on a")
	}
	for _, id := range []string{"s1", "s2"} {
		if admit(t, s, w, "plan", id) != 1 {
			t.Fatalf("%s waits though b has room for it: %q", id, reason(t, s, id))
		}
		run(id, "b", smallNeed)
	}
	if admit(t, s, w, "plan", "s3") != 0 {
		t.Fatal("s3 took room on a that the direct card waits for")
	}
	big, _, _ := s.Task(ctx, "big")
	if got, want := reason(t, s, "s3"), fmt.Sprintf("work bound 5 of 100, #%d first", big.IssueNumber); got != want {
		t.Fatalf("s3's reason = %q, want %q", got, want)
	}
	end("r1")
	rec.ids = nil
	factoryd.PullQueued(ctx, s, w)
	if fmt.Sprint(rec.ids) != "[big]" {
		t.Fatalf("with 4Gi free on a the pull started %v, want [big]", rec.ids)
	}
}

// A session waiting for its room takes it ahead of one before it in line
// only in room that one does not need. On twoNodes a planner session's 1Gi
// goes to a and leaves it 4Gi for a coding session ahead once the CI pod
// has ended. A second planner session, beside the first's promise, would
// leave 3Gi, so it waits, as it does behind a planner session that fits
// now; alone in line it takes the room.
func TestASessionTakesRoomAheadOfOneInLineOnlyWhereThatOneDoesNotNeedIt(t *testing.T) {
	ctx := context.Background()
	p := placer(t, twoNodes(t))
	if _, r, why, _, err := p.Take(ctx, "ns-p1/worker-s-p1", smallNeed, time.Time{}, codingNeed); r == nil {
		t.Fatalf("the first planner session waits: %s %v", why, err)
	}
	const kept = "1 ahead in line for a node"
	if _, r, why, _, _ := p.Take(ctx, "ns-p2/worker-s-p2", smallNeed, time.Time{}, codingNeed); r != nil || why != kept {
		t.Fatalf("the second planner session: placed %v, why %q; want %q", r != nil, why, kept)
	}
	if _, r, why, _, _ := p.Take(ctx, "ns-p2/worker-s-p2", smallNeed, time.Time{}, smallNeed); r != nil || why != kept {
		t.Fatalf("behind a planner session that fits: placed %v, why %q; want %q", r != nil, why, kept)
	}
	if _, r, why, _, err := p.Take(ctx, "ns-p2/worker-s-p2", smallNeed, time.Time{}); r == nil {
		t.Fatalf("alone in line the second planner session waits: %s %v", why, err)
	}
}

// An earlier pod that fits a node now keeps the room for its own start.
// Nodes a, b and c have 6Gi, 2Gi and 1Gi free and hold nothing; a coding
// session that waits first fits a, so a planner session behind it waits
// its turn. The coding session then takes a, and the planner session goes
// to a too, its 2Gi left the most memory free beside b's 2Gi, as the node
// listed first.
func TestAPodBehindOneThatFitsNowWaitsForItsStart(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	for name, mem := range map[string]string{"a": "6Gi", "b": "2Gi", "c": "1Gi"} {
		putNode(api, name, "89671164575", "7950m", mem, "[]")
	}
	p := placer(t, api)
	if _, r, why, _, _ := p.Take(ctx, "ns-p/worker-room-p", smallNeed, time.Time{}, codingNeed); r != nil || why != "1 ahead in line for a node" {
		t.Fatalf("the planner session behind a coding one that fits: placed %v, why %q", r != nil, why)
	}
	if node, r, why, _, err := p.Take(ctx, "ns-w/worker-room-w", codingNeed, time.Time{}); r == nil || node != "a" {
		t.Fatalf("the coding session: node %q, %s %v; want a", node, why, err)
	}
	if node, r, why, _, err := p.Take(ctx, "ns-p/worker-room-p", smallNeed, time.Time{}); r == nil || node != "a" {
		t.Fatalf("the planner session: node %q, %s %v; want a", node, why, err)
	}
}

// The line weighs every resource, not memory alone. Node a has 4 CPUs, 3
// of them a runner pod's, and 16Gi; node b 1500m and 8Gi. A pod waiting
// for 3500m fits neither now, and a once the runner pod has ended. A pod
// of 1000m fits both: on a, the node with the most memory free, it would
// leave the waiting pod 3000m there, so it goes to b, which could never
// hold the waiting pod. A second finds b with 500m and would take a's CPU:
// it waits.
func TestAPodPassesAWaitingOneOnlyWhereItTakesNoneOfItsCPU(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "4", "16Gi", "[]")
	putNode(api, "b", "89671164575", "1500m", "8Gi", "[]")
	putPod(api, "factory-agents-ci-1", "ci-runner", "a", "1Gi", "3", "1Gi")
	p := placer(t, api)
	waiting := kube.PodNeed{Storage: gib, CPU: 3500, Memory: gib}
	small := kube.PodNeed{Storage: gib, CPU: 1000, Memory: gib}
	if node, r, why, _, err := p.Take(ctx, "ns-p1/worker-room-p1", small, time.Time{}, waiting); r == nil || node != "b" {
		t.Fatalf("the first pod: node %q, %s %v; want b", node, why, err)
	}
	if _, r, why, _, _ := p.Take(ctx, "ns-p2/worker-room-p2", small, time.Time{}, waiting); r != nil || why != "1 ahead in line for a node" {
		t.Fatalf("the second pod: placed %v, why %q; want it waits", r != nil, why)
	}
}

// The needs of a CI job as large as a coding session and of a small one.
var (
	bigJobNeed   = kube.PodNeed{Storage: 6 * gib, CPU: 1000, Memory: 4 * gib}
	smallJobNeed = kube.PodNeed{Storage: 6 * gib, CPU: 1000, Memory: gib}
)

// waitsSince sets card id's queue_since to at.
func waitsSince(t *testing.T, s *factoryd.PGStore, id string, at time.Time) {
	t.Helper()
	if _, err := s.DB().ExecContext(context.Background(), `UPDATE tasks SET queue_since = $2 WHERE id = $1`, id, at); err != nil {
		t.Fatal(err)
	}
}

var t0 = time.Date(2026, 12, 23, 2, 44, 0, 0, time.UTC)

// CI jobs and cards stand in one line by when each began to wait for
// room. Node a holds one 4Gi pod, a runner pod's. A direct card waits for
// room, and a CI job of 4Gi too. When the runner pod ends, whoever began
// to wait first gets a: the card waiting since t0 before the job waiting
// since a minute later, whose runner pod waits behind it, in a queue; and
// with the times reversed the job, the card's reason naming it.
func TestARunnerPodsFreedRoomGoesToWhoeverWaitedFirst(t *testing.T) {
	ctx := context.Background()
	for _, cardFirst := range []bool{true, false} {
		api := kubetest.New(t)
		putNode(api, "a", "89671164575", "7950m", "4Gi", "[]")
		putPod(api, "factory-agents-ci-1", "ci-runner", "a", "6Gi", "1", "4Gi")
		s := factorydtest.Store(t, "workflow")
		p := placer(t, api)
		cardSince, jobSince := t0, t0.Add(time.Minute)
		if !cardFirst {
			cardSince, jobSince = jobSince, cardSince
		}
		p.Cards = s.RoomWaiters
		p.Jobs = func() []factoryd.RoomWait { return []factoryd.RoomWait{{Need: bigJobNeed, Since: jobSince}} }
		w, rec := bounded(s, p)
		if admit(t, s, w, "direct", "c") != 0 {
			t.Fatal("the card was admitted beside the runner pod")
		}
		waitsSince(t, s, "c", cardSince)
		api.Delete("/api/v1/namespaces/factory-agents-ci-1/pods/ci-runner")
		rec.ids = nil
		if cardFirst {
			if _, r, why, queued, err := p.Take(ctx, "factory-agents-ci-2/ci-runner", bigJobNeed, jobSince); r != nil || why != "1 ahead in line for a node" || queued != factoryd.Queued || err != nil {
				t.Fatalf("the later job: placed %v, why %q, queued %v, %v; want it waits behind the card, in a queue", r != nil, why, queued, err)
			}
			if err := w.Start(ctx, "c"); err != nil || fmt.Sprint(rec.ids) != "[c]" {
				t.Fatalf("the card that waited first: started %v, %v; want [c]", rec.ids, err)
			}
			continue
		}
		if err := w.Start(ctx, "c"); err != nil || len(rec.ids) != 0 {
			t.Fatalf("the later card started %v, %v; want it waits for the job", rec.ids, err)
		}
		if got, want := reason(t, s, "c"), "work bound 0 of 100, 1 CI jobs first"; got != want {
			t.Errorf("the later card's reason = %q, want %q", got, want)
		}
		if _, r, why, _, err := p.Take(ctx, "factory-agents-ci-2/ci-runner", bigJobNeed, jobSince); r == nil {
			t.Fatalf("the job that waited first waits: %s %v", why, err)
		}
	}
}

// The repair card of a red main stands first in the line for room, however
// late it began to wait. Node a has 8Gi with a running session of 4Gi and a
// runner pod of 4Gi. Card c waits since t0, the repair card since a minute
// later. When the runner pod ends, a has 4Gi free, room for one of the two:
// a CI job that began to wait at t0 and card c leave it to the repair card,
// whose pod takes it. Once node b has 4Gi too, c starts. The running
// session's pod stays.
func TestTheRepairCardOfARedMainTakesRoomBeforeACardThatWaitedLonger(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "8Gi", "[]")
	putPod(api, "ns-h", "worker-s-h", "a", "7Gi", "500m", "4Gi")
	putPod(api, "factory-agents-ci-1", "ci-runner", "a", "6Gi", "1", "4Gi")
	s := factorydtest.Store(t, "workflow")
	p := placer(t, api)
	p.Cards = s.RoomWaiters
	w, rec := bounded(s, p)
	if admit(t, s, w, "direct", "c") != 0 {
		t.Fatal("the card was admitted on a full node")
	}
	waitsSince(t, s, "c", t0)
	if err := s.CreateTask(ctx, kernel.Task{ID: "fix", Kind: "agent", Track: "direct", Status: "running", Source: kernel.SourceMainFix, Repository: "o/app", IssueNumber: 9000, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	if parked, err := s.SetResumeWait(ctx, "fix", sessionfacts.NodeWaitReason+"a session needs 4Gi of memory", true, t0.Add(time.Minute)); !parked || err != nil {
		t.Fatalf("the repair card was not parked: %v", err)
	}
	waiting, err := s.RoomWaiters(ctx)
	if err != nil || len(waiting) != 2 || waiting[0].ID != "fix" || !waiting[0].QueueSince.IsZero() || !waiting[1].QueueSince.Equal(t0) {
		t.Fatalf("the line = %+v, %v; want the repair card first at the zero time, then c since t0", waiting, err)
	}
	api.Delete("/api/v1/namespaces/factory-agents-ci-1/pods/ci-runner")
	rec.ids = nil
	if _, r, why, _, err := p.Take(ctx, "factory-agents-ci-2/ci-runner", bigJobNeed, t0); r != nil || why != "1 ahead in line for a node" || err != nil {
		t.Fatalf("the CI job: placed %v, why %q, %v; want it waits behind the repair card", r != nil, why, err)
	}
	if err := w.Start(ctx, "c"); err != nil || len(rec.ids) != 0 {
		t.Fatalf("c started %v, %v; want it waits behind the repair card", rec.ids, err)
	}
	if got, want := reason(t, s, "c"), "work bound 0 of 100, 1 resumed first"; got != want {
		t.Errorf("c's reason = %q, want %q", got, want)
	}
	if node, r, why, _, err := p.Take(ctx, "ns-fix/worker-s-fix", codingNeed, time.Time{}); r == nil || node != "a" {
		t.Fatalf("the repair card's pod: node %q, %s %v; want a", node, why, err)
	}
	setStatus(t, s, "running", "fix")
	putNode(api, "b", "89671164575", "7950m", "4Gi", "[]")
	if err := w.Start(ctx, "c"); err != nil || fmt.Sprint(rec.ids) != "[c]" {
		t.Fatalf("with room on b c started %v, %v; want [c]", rec.ids, err)
	}
	if _, ok := api.Object("/api/v1/namespaces/ns-h/pods/worker-s-h"); !ok {
		t.Fatal("the running session's pod is gone")
	}
}

// A gate's runner pod stands in the same line as a CI job: node a's 4Gi
// are free once its runner pod ended, a direct card waits for room since
// t0, and a reproduction pod that began to wait a minute later waits
// behind it; one that began before the card takes a. A CI job that began
// to wait before it is ahead of it too.
func TestAGateRunnerPodWaitsBehindWhoeverWaitedFirst(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "4Gi", "[]")
	putPod(api, "factory-agents-ci-1", "ci-runner", "a", "6Gi", "1", "4Gi")
	s := factorydtest.Store(t, "workflow")
	p := placer(t, api)
	p.Cards = s.RoomWaiters
	w, _ := bounded(s, p)
	if admit(t, s, w, "direct", "c") != 0 {
		t.Fatal("the card was admitted beside the runner pod")
	}
	waitsSince(t, s, "c", t0)
	api.Delete("/api/v1/namespaces/factory-agents-ci-1/pods/ci-runner")
	if _, r, why, _, err := p.Take(ctx, "ns-g/repro-1", bigJobNeed, t0.Add(time.Minute)); r != nil || why != "1 ahead in line for a node" || err != nil {
		t.Fatalf("the later reproduction pod: placed %v, why %q, %v; want it waits behind the card", r != nil, why, err)
	}
	p.Jobs = func() []factoryd.RoomWait {
		return []factoryd.RoomWait{{Need: bigJobNeed, Since: t0.Add(-2 * time.Minute)}}
	}
	if _, r, why, _, err := p.Take(ctx, "ns-g/repro-1", bigJobNeed, t0.Add(-time.Minute)); r != nil || why != "1 ahead in line for a node" || err != nil {
		t.Fatalf("the reproduction pod behind a job: placed %v, why %q, %v; want it waits behind the job", r != nil, why, err)
	}
	p.Jobs = nil
	if _, r, why, _, err := p.Take(ctx, "ns-g/repro-1", bigJobNeed, t0.Add(-time.Minute)); r == nil {
		t.Fatalf("the reproduction pod that waited first waits: %s %v", why, err)
	}
}

// The room an admission found for a card stays the card's until its
// session's pod takes it. Node a holds a runner pod of 4Gi; a direct card
// waits for room since t0 and a 4Gi job since a minute later. When the
// runner pod ends the card is admitted; the job, polled before the card's
// workflow reaches its wait for room, finds a promised to the card, and
// the card's wait then takes a, though the job waited before that wait
// began.
func TestAnAdmittedCardKeepsItsRoomUntilItsPodTakesIt(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "4Gi", "[]")
	putPod(api, "factory-agents-ci-1", "ci-runner", "a", "6Gi", "1", "4Gi")
	s := factorydtest.Store(t, "workflow")
	p := placer(t, api)
	jobSince := t0.Add(time.Minute)
	p.Cards = s.RoomWaiters
	p.Jobs = func() []factoryd.RoomWait { return []factoryd.RoomWait{{Need: bigJobNeed, Since: jobSince}} }
	w, rec := bounded(s, p)
	if admit(t, s, w, "direct", "c") != 0 {
		t.Fatal("the card was admitted beside the runner pod")
	}
	waitsSince(t, s, "c", t0)
	api.Delete("/api/v1/namespaces/factory-agents-ci-1/pods/ci-runner")
	rec.ids = nil
	if err := w.Start(ctx, "c"); err != nil || fmt.Sprint(rec.ids) != "[c]" {
		t.Fatalf("the card that waited first: started %v, %v; want [c]", rec.ids, err)
	}
	if _, r, why, _, _ := p.Take(ctx, "factory-agents-ci-2/ci-runner", bigJobNeed, jobSince); r != nil {
		t.Fatal("the job took the room of the admitted card")
	} else if want := "no node has 4Gi of memory free"; why != want {
		t.Errorf("the job waits because %q, want %q", why, want)
	}
	if node, r, why, _, err := p.Take(ctx, "ns-c/worker-room-c", codingNeed, t0.Add(2*time.Minute)); r == nil || node != "a" {
		t.Fatalf("the admitted card's wait for room: node %q, %s %v; want a", node, why, err)
	}
}

// A small CI job passes a waiting card only in room the card does not
// need, so no stream of jobs keeps the card out. On twoNodes the direct
// card waits for room since t0. A 1Gi job goes to a and leaves it 4Gi
// once the running runner pod has ended (3Gi free less 1Gi, plus its
// 2Gi), so it is placed. The next, beside the first's promise, would
// leave 3Gi: it waits behind the card, in a queue. Once the running
// runner pod ends the card fits beside the first job's promise and starts.
func TestASmallJobPassesAWaitingCardOnlyInRoomItDoesNotNeed(t *testing.T) {
	ctx := context.Background()
	api := twoNodes(t)
	s := factorydtest.Store(t, "workflow")
	p := placer(t, api)
	p.Cards = s.RoomWaiters
	w, rec := bounded(s, p)
	if admit(t, s, w, "direct", "big") != 0 {
		t.Fatal("the direct card was admitted with 3Gi and 1536Mi free")
	}
	waitsSince(t, s, "big", t0)
	if _, r, why, _, err := p.Take(ctx, "factory-agents-ci-2/ci-runner", smallJobNeed, t0.Add(time.Minute)); r == nil {
		t.Fatalf("the first small job waits: %s %v", why, err)
	}
	if _, r, why, queued, _ := p.Take(ctx, "factory-agents-ci-3/ci-runner", smallJobNeed, t0.Add(2*time.Minute)); r != nil || why != "1 ahead in line for a node" || queued != factoryd.Queued {
		t.Fatalf("the second small job: placed %v, why %q, queued %v; want it waits behind the card, in a queue", r != nil, why, queued)
	}
	api.Delete("/api/v1/namespaces/factory-agents-ci-1/pods/ci-runner")
	rec.ids = nil
	if err := w.Start(ctx, "big"); err != nil || fmt.Sprint(rec.ids) != "[big]" {
		t.Fatalf("the card started %v, %v; want [big]", rec.ids, err)
	}
}

// A small card passes a CI job that waits for room only in room the job
// does not need, so no stream of cards keeps the job out. On twoNodes a
// 4Gi job waits since t0. The first plan card goes to a and leaves it 4Gi
// once the running runner pod has ended, so it starts; the second would
// leave 3Gi and waits behind the job, its reason saying so, also once the
// runner pod ended and the job fits. The job then takes a: no card waited
// for room before it.
func TestASmallCardPassesAWaitingJobOnlyInRoomItDoesNotNeed(t *testing.T) {
	ctx := context.Background()
	api := twoNodes(t)
	s := factorydtest.Store(t, "workflow")
	p := placer(t, api)
	p.Cards = s.RoomWaiters
	p.Jobs = func() []factoryd.RoomWait { return []factoryd.RoomWait{{Need: bigJobNeed, Since: t0}} }
	w, rec := bounded(s, p)
	if admit(t, s, w, "plan", "p1") != 1 {
		t.Fatalf("the first plan card waits: %q", reason(t, s, "p1"))
	}
	setStatus(t, s, "running", "p1")
	if admit(t, s, w, "plan", "p2") != 0 {
		t.Fatal("the second plan card took the job's room")
	}
	const want = "work bound 1 of 100, 1 CI jobs first"
	if got := reason(t, s, "p2"); got != want {
		t.Errorf("the second plan card's reason = %q, want %q", got, want)
	}
	if got := cardfaces.SlotWaitWords(want); got != "waits for 1 CI job to start first" {
		t.Errorf("the second plan card %s", got)
	}
	api.Delete("/api/v1/namespaces/factory-agents-ci-1/pods/ci-runner")
	rec.ids = nil
	if err := w.Start(ctx, "p2"); err != nil || len(rec.ids) != 0 || reason(t, s, "p2") != want {
		t.Fatalf("once the job fits the second plan card started %v, %v, reason %q; want it waits behind the job", rec.ids, err, reason(t, s, "p2"))
	}
	if _, r, why, _, err := p.Take(ctx, "factory-agents-ci-2/ci-runner", bigJobNeed, t0); r == nil {
		t.Fatalf("the job waits: %s %v", why, err)
	}
}

// A session's pod passes a CI job that began to wait for room before it
// only in room the job does not need. On twoNodes a 4Gi job waits since
// t0. A planner session that began to wait a minute later goes to a and
// leaves it 4Gi once the running runner pod has ended; a second, beside
// the first's promise, would leave 3Gi and waits behind the job. One that
// began to wait before the job is not behind it.
func TestASessionPassesAJobThatWaitedLongerOnlyInRoomItDoesNotNeed(t *testing.T) {
	ctx := context.Background()
	p := placer(t, twoNodes(t))
	p.Jobs = func() []factoryd.RoomWait { return []factoryd.RoomWait{{Need: bigJobNeed, Since: t0}} }
	later := t0.Add(time.Minute)
	if _, r, why, _, err := p.Take(ctx, "ns-p1/worker-s-p1", smallNeed, later); r == nil {
		t.Fatalf("the first planner session waits: %s %v", why, err)
	}
	if _, r, why, _, _ := p.Take(ctx, "ns-p2/worker-s-p2", smallNeed, later); r != nil || why != "1 ahead in line for a node" {
		t.Fatalf("the second planner session: placed %v, why %q; want it waits behind the job", r != nil, why)
	}
	if _, r, why, _, err := p.Take(ctx, "ns-p2/worker-s-p2", smallNeed, t0.Add(-time.Minute)); r == nil {
		t.Fatalf("a session that waited before the job waits behind it: %s %v", why, err)
	}
}

// The queue of CI jobs hands the placer the jobs the spawner's last poll
// found no room for, each with its need and the time the first poll saw it
// waiting, or the earliest time there is for a job that stands first; a job
// the next poll found room for, or one no longer waiting, waits for room no
// longer.
func TestTheCIQueueHandsThePlacerTheJobsThatWaitForRoom(t *testing.T) {
	ctx := context.Background()
	q := factoryd.NewCIQueue(telemetry.Noop(), nil)
	q.Observe(ctx, "pr-untrusted", []forge.CIJob{{ID: 7, Name: "check", Status: "waiting"}, {ID: 8, Name: "lint", Status: "waiting"}})
	since := q.Since(7)
	q.SetRoomless(map[int64]kube.PodNeed{7: bigJobNeed})
	if got := q.RoomWaits(); len(got) != 1 || got[0].Need != bigJobNeed || !got[0].Since.Equal(since) {
		t.Fatalf("room waits = %+v, want job 7's need since %v", got, since)
	}
	if at := q.First(7); !at.IsZero() || !q.Since(7).Equal(since) {
		t.Fatalf("job 7 put first: line time %v, waiting since %v; want the zero time and %v", at, q.Since(7), since)
	}
	if got := q.RoomWaits(); len(got) != 1 || !got[0].Since.IsZero() {
		t.Fatalf("room waits = %+v, want job 7 first in the line", got)
	}
	q.SetRoomless(nil)
	if got := q.RoomWaits(); len(got) != 0 {
		t.Fatalf("after a poll that found room: %+v, want none", got)
	}
	q.SetRoomless(map[int64]kube.PodNeed{7: bigJobNeed})
	q.Observe(ctx, "pr-untrusted", []forge.CIJob{{ID: 8, Name: "lint", Status: "waiting"}})
	if got := q.RoomWaits(); len(got) != 0 {
		t.Fatalf("after job 7 left the list: %+v, want none", got)
	}
}

// A CI job keeps its place in the line across a restart of factoryd:
// Forgejo's list carries no time, so the time the first poll saw the job
// waiting is the store's, and the restarted queue's first poll reads it
// back. A job that left the list leaves the store too: listed again, it
// waits from the poll that sees it again.
func TestACIJobKeepsItsPlaceInTheLineAcrossARestart(t *testing.T) {
	ctx := context.Background()
	s := factorydtest.Store(t, "workflow")
	both := []forge.CIJob{{ID: 7, Name: "check", Status: "waiting"}, {ID: 8, Name: "lint", Status: "waiting"}}
	first := factoryd.NewCIQueue(telemetry.Noop(), s)
	first.Observe(ctx, "pr-untrusted", both)
	since := first.Since(7)
	restarted := factoryd.NewCIQueue(telemetry.Noop(), s)
	restarted.Observe(ctx, "pr-untrusted", both)
	if got := restarted.Since(7); !got.Equal(since) {
		t.Fatalf("after the restart job 7 waits since %v, want %v", got, since)
	}
	restarted.Observe(ctx, "pr-untrusted", both[1:])
	time.Sleep(time.Millisecond)
	again := factoryd.NewCIQueue(telemetry.Noop(), s)
	again.Observe(ctx, "pr-untrusted", both)
	if got := again.Since(7); !got.After(since) {
		t.Fatalf("job 7, listed again after it left, waits since %v, want after %v", got, since)
	}
	if got := again.Since(8); !got.Equal(restarted.Since(8)) {
		t.Fatalf("job 8, listed throughout, waits since %v, want %v", got, restarted.Since(8))
	}
	// no job waits any more: the times go, so a re-run of job 8 starts anew
	old := again.Since(8)
	again.Observe(ctx, "pr-untrusted", nil)
	time.Sleep(time.Millisecond)
	rerun := factoryd.NewCIQueue(telemetry.Noop(), s)
	rerun.Observe(ctx, "pr-untrusted", both[1:])
	if got := rerun.Since(8); !got.After(old) {
		t.Fatalf("job 8, listed again after no job waited, waits since %v, want after %v", got, old)
	}
	// a re-run under the same job id that no poll saw leave the list: its
	// second take ends its wait as the first did
	taken := []forge.CIJob{{ID: 8, Name: "lint", Status: "running"}}
	rerun.Observe(ctx, "pr-untrusted", taken)
	rerun.Observe(ctx, "pr-untrusted", both[1:])
	second := rerun.Since(8)
	rerun.Observe(ctx, "pr-untrusted", taken)
	time.Sleep(time.Millisecond)
	third := factoryd.NewCIQueue(telemetry.Noop(), s)
	third.Observe(ctx, "pr-untrusted", both[1:])
	if got := third.Since(8); !got.After(second) {
		t.Fatalf("job 8, waiting a third time, waits since %v, want after %v", got, second)
	}
}

// A copy of main's inputs starts as main's first job does. Node a has 1000m of CPU,
// which the job wants whole. The job gets no room while the copy only began, nor
// while its pod runs, so the scheduler never refuses it. Another node with room
// takes it. A copy that no node has room for starts without a node.
func TestACopyTakesRoomBeforeItsPodStands(t *testing.T) {
	const pod = "factory-agents-upstream-1/upstream-copy"
	ctx := context.Background()
	need, job := kube.PodNeed{Storage: 3 * gib, CPU: 250, Memory: gib / 2}, kube.PodNeed{CPU: 1000, Memory: gib}
	api := kubetest.New(t)
	putNode(api, "a", "50Gi", "1", "8Gi", "[]")
	p := placer(t, api)
	place := func() string {
		t.Helper()
		node, release, _, _, err := p.TakeJob(ctx, "sf/code", "factory-agents-ci-7/ci-runner", job, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if release != nil {
			release()
		}
		return node
	}
	node, release, why, err := p.Begin(ctx, pod, need)
	if node != "a" || release == nil || why != "" || err != nil {
		t.Fatalf("the copy got node %q, %q, %v; want a", node, why, err)
	}
	if got := place(); got != "" {
		t.Errorf("while the copy begins the job goes to %q, want no node", got)
	}
	putPod(api, "factory-agents-upstream-1", "upstream-copy", "a", "3Gi", "250m", "512Mi")
	if got := place(); got != "" {
		t.Errorf("while the copy runs the job goes to %q, want no node", got)
	}
	putNode(api, "b", "50Gi", "1", "4Gi", "[]")
	if got := place(); got != "b" {
		t.Errorf("with a second node the job goes to %q, want b", got)
	}
	if _, err := p.Kube.(*kube.InClusterKube).Delete(ctx, "/api/v1/namespaces/factory-agents-upstream-1/pods/upstream-copy"); err != nil {
		t.Fatal(err)
	}
	if got := place(); got != "a" {
		t.Errorf("after the copy the job goes to %q, want a", got)
	}
	if node, release, _, err := p.Begin(ctx, "factory-agents-upstream-2/upstream-copy", kube.PodNeed{CPU: 2000}); node != "" || release == nil || err != nil {
		t.Errorf("a pod no node has room for got node %q, %v; want none and its start", node, err)
	}
}

// A plan card whose sessions need 16 GiB, more than the one node holds with no
// pod on it (12929.95Mi), waits for nothing: it is admitted, its session's
// pod goes Pending and its card asks a human (pod_never_started). Its pod
// takes no room, so a newer direct card's 4096Mi still fits in the
// 7809.95Mi beside h1's running session, though the huge card holds a slot
// with no pod on a node. Never says so of 16 GiB, not of 4096Mi.
func TestACardNoNodeCouldHoldBlocksNoNewerCard(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "13240272Ki", "[]")
	putPod(api, "ns-h1", "worker-s-h1", "a", "7Gi", "500m", "5120Mi")
	s := factorydtest.Store(t, "workflow")
	p := placer(t, api)
	p.Need = func(track string) kube.PodNeed {
		if track == "plan" {
			return hugeNeed
		}
		return codingNeed
	}
	w, _ := bounded(s, p)
	if admit(t, s, w, "direct", "h1") != 1 {
		t.Fatal("h1 was not admitted")
	}
	if admit(t, s, w, "plan", "huge") != 1 {
		huge, _, _ := s.Task(ctx, "huge")
		t.Fatalf("the card no node could hold waits: %q", huge.QueueReason)
	}
	if admit(t, s, w, "direct", "new") != 1 {
		newer, _, _ := s.Task(ctx, "new")
		t.Fatalf("the newer direct card waits behind the huge one: %q", newer.QueueReason)
	}
	if !p.Never(ctx, hugeNeed) || p.Never(ctx, codingNeed) {
		t.Fatalf("Never(16 GiB) = %v, Never(4096Mi) = %v; want true and false", p.Never(ctx, hugeNeed), p.Never(ctx, codingNeed))
	}
}

// twoProjects admits cards of o/app, whose work_in_progress is appBound,
// and of o/web, which no test reaches, on the room places reads.
func twoProjects(s *factoryd.PGStore, places *factoryd.Placer, appBound int) (factoryd.BoundedWorkflows, *starts) {
	w, rec := bounded(s, places)
	w.Policy = func() policy.Tree {
		return policy.Tree{Projects: map[string]policy.ProjectConfig{
			"app": {Repository: "o/app", WorkInProgress: appBound},
			"web": {Repository: "o/web", WorkInProgress: 100}}}
	}
	return w, rec
}

// file files queued direct card id of repo with issue and starts it
// through w, and answers whether it started.
func file(t *testing.T, s *factoryd.PGStore, w factoryd.BoundedWorkflows, repo, id string, issue int64) bool {
	t.Helper()
	if err := s.CreateTask(context.Background(), kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "queued", Repository: repo, IssueNumber: issue, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	rec := w.Workflows.(*starts)
	before := len(rec.ids)
	if err := w.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	return len(rec.ids) > before
}

// The cards of every project wait for the nodes' room in one line, by when
// each began to wait. Node a holds one 4Gi pod, h's of o/app. Card a16 of
// o/app and card w84 of o/web wait for room, one since t0 and the other
// since 6h31m later. Once h ended, a start of the later card is refused
// first, its reason naming the earlier card with its project and its face
// waiting for that card, and the pull then starts the earlier card alone,
// which leaves the later one waiting for room.
func TestTheRoomGoesToTheCardThatWaitedLongestOfAnyProject(t *testing.T) {
	ctx := context.Background()
	for _, appFirst := range []bool{true, false} {
		api := kubetest.New(t)
		putNode(api, "a", "89671164575", "7950m", "4Gi", "[]")
		s := factorydtest.Store(t, "workflow")
		w, rec := twoProjects(s, placer(t, api), 100)
		run, end := sessions(t, api, s)
		if !file(t, s, w, "o/app", "h", 1) {
			t.Fatal("h was refused on an empty node")
		}
		run("h", "a", codingNeed)
		for _, id := range []string{"a16", "w84"} {
			repo := map[string]string{"a16": "o/app", "w84": "o/web"}[id]
			if file(t, s, w, repo, id, map[string]int64{"a16": 16, "w84": 84}[id]) {
				t.Fatalf("%s was admitted beside h's 4Gi", id)
			}
			if got := reason(t, s, id); got != "waits for a node: a session needs 4Gi of memory, and no node has it free. 1 session holds the nodes." {
				t.Fatalf("%s's reason = %q, want it waits for room", id, got)
			}
		}
		earlier, later, ref := "a16", "w84", "o/app#16"
		if !appFirst {
			earlier, later, ref = "w84", "a16", "o/web#84"
		}
		waitsSince(t, s, earlier, t0)
		waitsSince(t, s, later, t0.Add(6*time.Hour+31*time.Minute))
		end("h")
		rec.ids = nil
		if err := w.Start(ctx, later); err != nil || len(rec.ids) != 0 {
			t.Fatalf("app first %v: the later card started %v, %v; want it waits for %s", appFirst, rec.ids, err, earlier)
		}
		if got, want := reason(t, s, later), "work bound 0 of 100, "+ref+" first"; got != want {
			t.Errorf("app first %v: the later card's reason = %q, want %q", appFirst, got, want)
		}
		if got, want := cardfaces.SlotWaitWords(reason(t, s, later)), "waits for "+ref+" to start first"; got != want {
			t.Errorf("app first %v: the later card %s, want %s", appFirst, got, want)
		}
		factoryd.PullQueued(ctx, s, w)
		if fmt.Sprint(rec.ids) != "["+earlier+"]" {
			t.Fatalf("app first %v: the pull started %v, want [%s]", appFirst, rec.ids, earlier)
		}
		if got := reason(t, s, later); got != "waits for a node: a session needs 4Gi of memory, and no node has it free. 1 session holds the nodes." {
			t.Errorf("app first %v: the later card's reason = %q, want it waits for room", appFirst, got)
		}
	}
}

// A card of a project at its work_in_progress keeps no card of another
// project from the room. Node a holds two 4Gi pods, h's of o/app runs on
// it, and o/app's bound is 1: a16 of o/app waits for its project's slot
// since t0, and w84 of o/web, filed after it, starts in the 4Gi left.
func TestACardAtItsProjectsBoundKeepsNoOtherProjectWaiting(t *testing.T) {
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "8Gi", "[]")
	s := factorydtest.Store(t, "workflow")
	w, rec := twoProjects(s, placer(t, api), 1)
	run, _ := sessions(t, api, s)
	if !file(t, s, w, "o/app", "h", 1) {
		t.Fatal("h was refused on an empty node")
	}
	run("h", "a", codingNeed)
	if file(t, s, w, "o/app", "a16", 16) {
		t.Fatal("a16 was admitted over its project's bound of 1")
	}
	if got := reason(t, s, "a16"); got != "work bound 1 of 1" {
		t.Fatalf("a16's reason = %q, want its project's bound", got)
	}
	waitsSince(t, s, "a16", t0)
	rec.ids = nil
	if !file(t, s, w, "o/web", "w84", 84) {
		t.Fatalf("w84 waits behind a card at its project's bound: %q", reason(t, s, "w84"))
	}
}

// A card at its project's work_in_progress waits for its count alone: its
// reason names no card of another project, though one waits ahead of it in
// the line and fits now. Node a holds h's 4Gi pod of o/app, whose bound is
// 1, and w84 of o/web waits for room since t0; then a grows to 8Gi, which
// holds w84 too before the pull starts it, and a16 of o/app, filed then,
// waits for its project's slot.
func TestACardAtItsProjectsBoundNamesNoOtherProjectsCard(t *testing.T) {
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "4Gi", "[]")
	s := factorydtest.Store(t, "workflow")
	w, _ := twoProjects(s, placer(t, api), 1)
	run, _ := sessions(t, api, s)
	if !file(t, s, w, "o/app", "h", 1) {
		t.Fatal("h was refused on an empty node")
	}
	run("h", "a", codingNeed)
	if file(t, s, w, "o/web", "w84", 84) {
		t.Fatal("w84 was admitted beside h's 4Gi")
	}
	waitsSince(t, s, "w84", t0)
	putNode(api, "a", "89671164575", "7950m", "8Gi", "[]")
	if file(t, s, w, "o/app", "a16", 16) {
		t.Fatal("a16 was admitted over its project's bound of 1")
	}
	if got := reason(t, s, "a16"); got != "work bound 1 of 1" {
		t.Errorf("a16's reason = %q, want its project's bound alone", got)
	}
}

// A card holds room on the nodes only while its session pod runs or is
// promised: an admitted card that stands on a case, its admission's
// promise ended and no pod of its own on a node, holds none, though it
// keeps its work slot. Node a holds one 4Gi pod. h1 is admitted at t0 and
// its promise ends at promiseBound, 3 minutes; h2, admitted 4 minutes
// later, takes the room, and so does c 4 minutes after that, while both
// stand queued and admitted with no pod.
func TestAnAdmittedCardWithNoPodHoldsNoRoom(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "4Gi", "[]")
	s := factorydtest.Store(t, "workflow")
	p := placer(t, api)
	clock := t0
	p.Now = func() time.Time { return clock }
	w, _ := bounded(s, p)
	for _, id := range []string{"h1", "h2", "c"} {
		if admit(t, s, w, "direct", id) != 1 {
			t.Fatalf("%s waits beside admitted cards with no pod: %q", id, reason(t, s, id))
		}
		clock = clock.Add(4 * time.Minute)
	}
	if n, err := s.CountAdmitted(ctx, "o/app"); err != nil || n != 3 {
		t.Fatalf("work slots held = %d, %v; want 3: a card with no pod keeps its slot", n, err)
	}
}

// The scheduler's refusal of a pod pinned to a node, for want of memory,
// is a read of that node: for 10 minutes it has less memory free than the
// refused pod requests, whatever its pods' requests say. a has 9Gi and b
// 5Gi: a coding pod (4Gi) goes to a, where the scheduler refuses it. The
// next coding pod goes to b, and a small session (1Gi) still goes to a,
// which keeps 4Gi less a byte to b's 1Gi. 10 minutes on, the promises
// long ended, a coding pod goes to a again.
func TestTheSchedulersRefusalHoldsItsNodeShortOfThePodsRoom(t *testing.T) {
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "9Gi", "[]")
	putNode(api, "b", "89671164575", "7950m", "5Gi", "[]")
	p := placer(t, api)
	now := time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)
	p.Now = func() time.Time { return now }
	ctx := context.Background()
	node, release, _, _, _ := p.Take(ctx, "ns-1/worker-s-1", codingNeed, time.Time{})
	if node != "a" {
		t.Fatalf("the first coding pod went to %q, want a", node)
	}
	release()
	p.Refused("a", codingNeed, "Unschedulable: 0/2 nodes are available: 1 Insufficient memory, 1 node(s) didn't satisfy plugin(s) [NodeAffinity].")
	if node, _, why, _, _ := p.Take(ctx, "ns-2/worker-s-2", codingNeed, time.Time{}); node != "b" {
		t.Fatalf("the coding pod after the refusal went to %q (%s), want b", node, why)
	}
	if node, _, why, _, _ := p.Take(ctx, "ns-3/worker-s-3", smallNeed, time.Time{}); node != "a" {
		t.Fatalf("a small session went to %q (%s), want a", node, why)
	}
	now = now.Add(10 * time.Minute)
	if node, _, why, _, _ := p.Take(ctx, "ns-4/worker-s-4", codingNeed, time.Time{}); node != "a" {
		t.Fatalf("a coding pod 10 minutes after the refusal went to %q (%s), want a", node, why)
	}
}

// The room a pod factoryd creates takes is its spec's request as the node
// read counts it: a sidecar of 512Mi, an init container of 1Gi after it
// and a container of 256Mi beside the sidecar request 1024+512 = 1536Mi.
func TestThePlacedNeedOfASpecIsTheReadsCount(t *testing.T) {
	spec := map[string]any{"spec": map[string]any{
		"initContainers": []any{
			map[string]any{"name": "proxy", "restartPolicy": "Always", "resources": map[string]any{"requests": map[string]any{"memory": "512Mi"}}},
			map[string]any{"name": "clone", "resources": map[string]any{"requests": map[string]any{"memory": "1Gi"}}}},
		"containers": []any{map[string]any{"name": "worker", "resources": map[string]any{"requests": map[string]any{"memory": "256Mi"}}}}}}
	if got := factoryd.PodNeedOf(spec); got != (kube.PodNeed{Memory: 1536 * mib}) {
		t.Fatalf("PodNeedOf = %+v, want 1536Mi of memory", got)
	}
}
