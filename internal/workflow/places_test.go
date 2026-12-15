package workflow_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// takeAll promises need on p until no node has room for it, and says how
// many it placed on each node.
func takeAll(t *testing.T, p *factoryd.Placer, need kube.PodNeed) map[string]int {
	t.Helper()
	placed := map[string]int{}
	for i := range 100 {
		node, release, _, err := p.Take(context.Background(), fmt.Sprintf("ns/pod-%d", i), need)
		if err != nil {
			t.Fatal(err)
		}
		if release == nil {
			return placed
		}
		placed[node]++
	}
	t.Fatalf("100 pods of %+v placed", need)
	return nil
}

// Mixed, each pod goes to the node with the most memory free: coding
// sessions and heavy CI jobs placed first shrink what the small sessions
// and the next heavy pods fit.
func TestMixedEachPodGoesWhereTheMostMemoryIsFree(t *testing.T) {
	api := prodNodes(t)
	p := placer(t, api, codeCaches)
	if got := takeAll(t, p, codingNeed); !maps.Equal(got, map[string]int{"sf-0": 1, "sf-1": 1, "sf-2": 1}) {
		t.Fatalf("coding sessions placed %v", got)
	}
	if got := takeAll(t, p, heavyCINeed); len(got) != 0 {
		t.Errorf("heavy CI jobs beside 3 coding sessions placed %v, want none", got)
	}
	if got := takeAll(t, p, smallNeed); !maps.Equal(got, map[string]int{"sf-0": 2, "sf-1": 2, "sf-2": 3}) {
		t.Errorf("small sessions beside 3 coding sessions placed %v, want 2, 2 and 3", got)
	}
	p = placer(t, api, codeCaches)
	for i, want := range []string{"sf-2", "sf-1"} {
		if node, release, why, err := p.Take(context.Background(), fmt.Sprintf("factory-agents-ci-%d/ci-runner", i+1), heavyCINeed); err != nil || release == nil || node != want {
			t.Fatalf("a heavy CI job placed on %q (%s, %v), want %s", node, why, err, want)
		}
	}
	if got := takeAll(t, p, codingNeed); !maps.Equal(got, map[string]int{"sf-0": 1}) {
		t.Errorf("coding sessions beside 2 heavy CI jobs placed %v, want 1 on sf-0", got)
	}
	if got := takeAll(t, p, smallNeed); !maps.Equal(got, map[string]int{"sf-0": 2, "sf-1": 2, "sf-2": 3}) {
		t.Errorf("small sessions placed %v, want 2, 2 and 3", got)
	}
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

// A refusal names the first resource no node has free: memory, CPU, then
// storage beside the caches' reserve, else that no node has all three.
func TestARefusalNamesTheResourceNoNodeHas(t *testing.T) {
	for name, c := range map[string]struct {
		nodes [][3]string
		repos []factoryd.CIRepo
		want  string
	}{
		"memory":  {[][3]string{{"100Gi", "8", "1Gi"}}, nil, "no node has 4Gi of memory free"},
		"cpu":     {[][3]string{{"100Gi", "100m", "8Gi"}}, nil, "no node has 500m of CPU free"},
		"storage": {[][3]string{{"5Gi", "8", "8Gi"}}, nil, "no node has 7Gi of ephemeral storage free"},
		"reserve": {[][3]string{{"15Gi", "8", "8Gi"}}, []factoryd.CIRepo{codeCaches}, "no node has 7Gi of ephemeral storage free beside the caches' 10Gi"},
		"together": {[][3]string{{"100Gi", "100m", "8Gi"}, {"100Gi", "8", "1Gi"}}, nil,
			"no node has 4Gi of memory, 500m of CPU and 7Gi of ephemeral storage free together"},
	} {
		api := kubetest.New(t)
		for i, n := range c.nodes {
			putNode(api, fmt.Sprintf("n%d", i), n[0], n[1], n[2], "[]")
		}
		if _, release, why, err := placer(t, api, c.repos...).Take(context.Background(), "ns/worker-s", codingNeed); err != nil || release != nil || why != c.want {
			t.Errorf("%s: (%v, %q, %v), want %q", name, release != nil, why, err, c.want)
		}
	}
	api := kubetest.New(t)
	putNode(api, "n0", "100Gi", "8", "1536Mi", "[]")
	if _, _, why, _ := placer(t, api).Take(context.Background(), "ns/x", kube.PodNeed{Memory: 2 * gib}); why != "no node has 2Gi of memory free" {
		t.Errorf("why = %q", why)
	}
	if _, _, why, _ := placer(t, api).Take(context.Background(), "ns/x", kube.PodNeed{Memory: 1536*mib + 1}); why != "no node has 1536Mi of memory free" {
		t.Errorf("why = %q, want the need in whole Mi", why)
	}
}

// A placer whose nodes or repositories cannot be read refuses with the
// error, and logs the failure once until a read succeeds.
func TestAnUnreadableClusterRefusesAndLogsOnce(t *testing.T) {
	api := prodNodes(t)
	p := placer(t, api)
	if _, err := p.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	logs := captureLog(t)
	api.Fail(kubetest.Status(500, "api down"), kubetest.Status(500, "api down"))
	if _, err := p.Read(context.Background()); err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("Read = %v, want the API's refusal", err)
	}
	if _, _, _, err := p.Take(context.Background(), "ns/p", smallNeed); err == nil {
		t.Error("Take on unreadable nodes placed")
	}
	if n := strings.Count(logs.String(), "the nodes cannot be read"); n != 1 {
		t.Errorf("logged %d times, want once:\n%s", n, logs)
	}
	if _, err := p.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	api.Fail(kubetest.Status(500, "api down"))
	if _, err := p.Read(context.Background()); err == nil {
		t.Error("Read of a failed list")
	}
	if n := strings.Count(logs.String(), "the nodes cannot be read"); n != 2 {
		t.Errorf("logged %d times, want again after a good read:\n%s", n, logs)
	}
	p.Repos = func(context.Context) ([]factoryd.CIRepo, error) { return nil, errors.New("forgejo down") }
	if _, err := p.Read(context.Background()); err == nil || err.Error() != "forgejo down" {
		t.Errorf("Read with unreadable repositories = %v", err)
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

func (s *starts) Signal(_ context.Context, id, name string, _ factoryd.TaskSignal) error {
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

func cards(prefix string, n int) []string {
	var ids []string
	for i := range n {
		ids = append(ids, fmt.Sprintf("%s%d", prefix, i))
	}
	return ids
}

func queueReason(t *testing.T, s *factoryd.PGStore, id string) string {
	t.Helper()
	c, _, err := s.Task(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c.QueueReason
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
		s := newWorldStore(t)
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

// A node with a NoSchedule or NoExecute taint holds no card; a
// PreferNoSchedule taint keeps none off.
func TestATaintedNodeHoldsNoCard(t *testing.T) {
	api := prodNodes(t)
	putNode(api, "sf-0", "89671164575", "7950m", "13240272Ki", `[{"key":"k","value":"v","effect":"NoSchedule"}]`)
	putNode(api, "sf-1", "89671164575", "7950m", "13240272Ki", `[{"key":"k","value":"v","effect":"NoExecute"}]`)
	s := newWorldStore(t)
	w, _ := bounded(s, placer(t, api))
	if got := admit(t, s, w, "direct", cards("a", 2)...); got != 1 {
		t.Errorf("heavy cards with two tainted nodes = %d, want 1", got)
	}
	putNode(api, "sf-1", "89671164575", "7950m", "13240272Ki", `[{"key":"k","value":"v","effect":"PreferNoSchedule"}]`)
	s = newWorldStore(t)
	w, _ = bounded(s, placer(t, api))
	if got := admit(t, s, w, "direct", cards("b", 3)...); got != 2 {
		t.Errorf("heavy cards with a PreferNoSchedule taint = %d, want 2", got)
	}
}

// Nodes that cannot be read admit nothing new, and the card waits with
// that named; once they can be read it starts. With no nodes bound at all
// the project's own bound alone admits.
func TestUnreadableNodesAdmitNothing(t *testing.T) {
	api := prodNodes(t)
	s := newWorldStore(t)
	w, rec := bounded(s, placer(t, api))
	api.Fail(kubetest.Status(500, "api down"))
	if got := admit(t, s, w, "direct", "q1"); got != 0 {
		t.Fatalf("admitted %d on unreadable nodes", got)
	}
	if r := queueReason(t, s, "q1"); r != factoryd.WorkBoundReason+"nodes unreadable" {
		t.Fatalf("reason = %q", r)
	}
	if err := w.Start(context.Background(), "q1"); err != nil || len(rec.ids) != 1 {
		t.Fatalf("starts %v, %v; want q1 once the nodes can be read", rec.ids, err)
	}
	s = newWorldStore(t)
	w, _ = bounded(s, nil)
	if got := admit(t, s, w, "direct", cards("n", 5)...); got != 5 {
		t.Errorf("admitted %d with no nodes bound, want 5", got)
	}
}

// captureLog sends the standard logger's lines to the returned buffer
// until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	out := log.Writer()
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(out) })
	return &b
}
