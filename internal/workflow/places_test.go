package workflow_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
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
	node, release, _, err := p.Take(context.Background(), "factory-agents-ci-1/ci-runner", heavyCINeed)
	if err != nil || node != "sf-2" {
		t.Fatalf("first heavy CI job placed on %q, %v; want sf-2", node, err)
	}
	const why = "no node has 4500Mi of memory free"
	if _, second, got, err := p.Take(context.Background(), "factory-agents-ci-2/ci-runner", heavyCINeed); err != nil || second != nil || got != why {
		t.Fatalf("beside a promised one: placed %v, why %q, err %v; want %q", second != nil, got, err, why)
	}
	putPod(api, "factory-agents-ci-1", "ci-runner", "sf-2", "6Gi", "2", "4500Mi")
	if _, second, got, err := p.Take(context.Background(), "factory-agents-ci-2/ci-runner", heavyCINeed); err != nil || second != nil || got != why {
		t.Fatalf("beside a running one: placed %v, why %q, err %v; want %q", second != nil, got, err, why)
	}
	if _, small, _, _ := p.Take(context.Background(), "factory-agents-t1/worker-s-1", smallNeed); small == nil {
		t.Fatal("a small session was refused beside the heavy CI job: 3411.95Mi left")
	}
	release()

	p = placer(t, prodNodes(t))
	var releases []func()
	for range 3 {
		_, r, _, _ := p.Take(context.Background(), "ns/coding", codingNeed)
		releases = append(releases, r)
	}
	if _, r, _, _ := p.Take(context.Background(), "ns/coding", codingNeed); r != nil {
		t.Fatal("a fourth coding session placed")
	}
	releases[0]()
	if _, r, _, _ := p.Take(context.Background(), "ns/coding", codingNeed); r == nil {
		t.Fatal("a released promise left its room taken")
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
	if places != nil {
		w.Places = places.Read
	}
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

// A holder whose session pod runs, or is promised, is counted by its pod
// alone; a holder without one reserves its track's need. On one node with
// 7809.95Mi left beside h1's running session, a heavy card is refused
// beside h2 (3713.95Mi left) and admitted without it, and a plan card is
// admitted beside it.
func TestAHolderWithoutAPodReservesItsNeed(t *testing.T) {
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
		{[]string{"h1", "h2"}, "direct", false, false, "a heavy card beside a running session and a holder without a pod"},
		{[]string{"h1", "h2"}, "plan", true, false, "a plan card with 3713.95Mi left"},
		{[]string{"h1"}, "direct", true, false, "a heavy card beside one running session"},
		{[]string{"h1", "h2"}, "direct", false, true, "a heavy card beside a running session and a promised one"},
	} {
		s := factorydtest.Store(t, "workflow")
		p := placer(t, api)
		w, _ := bounded(s, p)
		if got := admit(t, s, w, "direct", c.holders...); got != len(c.holders) {
			t.Fatalf("%s: holders admitted = %d", c.description, got)
		}
		if c.promiseOfH2 {
			if _, release, why, err := p.Take(context.Background(), "ns-h2/worker-s-h2", codingNeed); release == nil {
				t.Fatalf("h2's session pod refused: %s %v", why, err)
			}
		}
		if got := admit(t, s, w, c.track, "new") == 1; got != c.admitted {
			t.Errorf("%s: admitted %v, want %v", c.description, got, c.admitted)
		}
	}
}

// The queue starts the oldest card first: beside h1's running session and
// h2, which reserves 4096Mi, 3713.95Mi are left, too little for an older
// direct card's 4096Mi. A newer plan card's 1024Mi would fit, but it
// waits for the older one, its reason naming it. Once h2 ends, the pull
// starts the direct card, which reserves 4096Mi, and the plan card after
// it in the 3713.95Mi left.
func TestANewerSmallCardWaitsForAnOlderOneTheNodesCannotTakeYet(t *testing.T) {
	ctx := context.Background()
	api := kubetest.New(t)
	putNode(api, "a", "89671164575", "7950m", "13240272Ki", "[]")
	putPod(api, "ns-h1", "worker-s-h1", "a", "7Gi", "500m", "5120Mi")
	s := factorydtest.Store(t, "workflow")
	w, rec := bounded(s, placer(t, api))
	if got := admit(t, s, w, "direct", "h1", "h2"); got != 2 {
		t.Fatalf("holders admitted = %d", got)
	}
	if admit(t, s, w, "direct", "old") != 0 {
		t.Fatal("the direct card was admitted with 3713.95Mi left")
	}
	if admit(t, s, w, "plan", "new") != 0 {
		t.Fatal("the newer plan card started ahead of the older direct card")
	}
	old, _, _ := s.Task(ctx, "old")
	newer, _, _ := s.Task(ctx, "new")
	if want := fmt.Sprintf("work bound 2 of 100, #%d first", old.IssueNumber); newer.QueueReason != want {
		t.Fatalf("the plan card's reason = %q, want %q", newer.QueueReason, want)
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE tasks SET status = CASE id WHEN 'h1' THEN 'running' ELSE 'done' END,
		finished_at = CASE id WHEN 'h2' THEN now() END WHERE id IN ('h1', 'h2')`); err != nil {
		t.Fatal(err)
	}
	rec.ids = nil
	factoryd.PullQueued(ctx, s, w, "o/app")
	if fmt.Sprint(rec.ids) != "[old new]" {
		t.Fatalf("the pull started %v, want [old new]", rec.ids)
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
