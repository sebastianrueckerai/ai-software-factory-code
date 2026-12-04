package factoryd

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"gopkg.in/yaml.v3"
)

// ciHub scripts the Forgejo Actions runner-registrar API (task 41): the
// repo-scoped jobs search, ephemeral registration, listing, and deletion
// endpoints, authenticated by the registrar's own bearer-style token
// header, never the bot user's basic auth.
type ciHub struct {
	mu         sync.Mutex
	jobs       []CIJob
	runners    map[int64]string // id → name, currently registered
	registered []string         // registration name, in call order
	deleted    []int64
	nextID     int64
	wantToken  string
	failJobs   bool // the job list answers 500
}

func (h *ciHub) srv(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.wantToken != "" && r.Header.Get("Authorization") != "token "+h.wantToken {
			t.Errorf("ci call %s %s: auth = %q, want the registrar token", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/runners/jobs"):
			if h.failJobs {
				http.Error(w, "the job list is down", http.StatusInternalServerError)
				return
			}
			label := r.URL.Query().Get("labels")
			matched := make([]CIJob, 0, len(h.jobs))
			for _, j := range h.jobs {
				if label == "" || slices.Contains(j.RunsOn, label) {
					// Forgejo names each job's attempt
					j.Handle = cmp.Or(j.Handle, fmt.Sprintf("attempt-%d", j.ID))
					matched = append(matched, j)
				}
			}
			body, _ := json.Marshal(matched)
			w.Write(body)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/runners"):
			refs := make([]CIRunnerRef, 0, len(h.runners))
			for id, name := range h.runners {
				refs = append(refs, CIRunnerRef{ID: id, Name: name})
			}
			sort.Slice(refs, func(i, j int) bool { return refs[i].ID < refs[j].ID })
			body, _ := json.Marshal(refs)
			w.Write(body)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/runners"):
			var in struct {
				Name      string `json:"name"`
				Ephemeral bool   `json:"ephemeral"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			if !in.Ephemeral {
				t.Errorf("runner %q registered without ephemeral: true", in.Name)
			}
			h.nextID++
			h.registered = append(h.registered, in.Name)
			if h.runners == nil {
				h.runners = map[int64]string{}
			}
			h.runners[h.nextID] = in.Name
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d,"uuid":"uuid-%d","token":"tok-%d"}`, h.nextID, h.nextID, h.nextID)
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/actions/runners/"):
			var id int64
			fmt.Sscanf(r.URL.Path, "/api/v1/repos/sf/ai-software-factory-code/actions/runners/%d", &id)
			if _, ok := h.runners[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(h.runners, id)
			h.deleted = append(h.deleted, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected ci call %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

var codeCIRepos = []CIRepo{{Repo: Repo{Owner: "sf", Name: "ai-software-factory-code"}, Token: "registrar-tok"}}

func testCIConfig() CIConfig {
	return CIConfig{
		FactoryNamespace: "factory",
		Repos:            func(context.Context) ([]CIRepo, error) { return codeCIRepos, nil },
		Label:            "pr-untrusted",
		RunnerImage:      "reg/runner@sha256:abc",
		PullSecret:       "forgejo-registry",
		GitBaseURL:       "http://forgejo-http.forgejo.svc.cluster.local:3000",
		PollInterval:     time.Millisecond,
		JobTimeout:       60 * time.Minute,
	}
}

// The default job deadline leaves a cold three-image compile its room:
// run 2376 outran the old 45-minute activeDeadlineSeconds at 44m26s
// while each buildctl still had its own 2700-second budget (roadmap
// 203, step 3).
func TestCIConfigDefaultJobTimeoutIsAnHour(t *testing.T) {
	var c CIConfig
	c.setDefaults()
	if c.JobTimeout != 60*time.Minute {
		t.Errorf("JobTimeout = %v, want 60m", c.JobTimeout)
	}
}

// pr.yml's job check ends itself before its pod's deadline, so the runner
// fails it with a log that says so, rather than the kubelet killing the
// pod: its timeout-minutes leaves the pod 5 minutes of its deadline to
// start, to check out and to report.
func TestPullRequestCheckEndsBeforeItsPod(t *testing.T) {
	data, err := os.ReadFile("../../.forgejo/workflows/pr.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			TimeoutMinutes int `yaml:"timeout-minutes"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	var c CIConfig
	c.setDefaults()
	got := time.Duration(wf.Jobs["check"].TimeoutMinutes) * time.Minute
	if got <= 0 || got+5*time.Minute > c.JobTimeout {
		t.Fatalf("job check's timeout-minutes = %v, want set and at most the pod's %v deadline less 5 minutes", got, c.JobTimeout)
	}
}

// newTestCISpawner wires a spawner against a scripted registrar and a fake
// cluster carrying the same source pull secret the agent-sandbox tests seed.
func newTestCISpawner(t *testing.T, kube *fakeKube, hub *ciHub) *CISpawner {
	t.Helper()
	hub.wantToken = "registrar-tok"
	srv := hub.srv(t)
	forgejo := &Forgejo{BaseURL: srv.URL, Seeded: testSeeded}
	kube.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": "{}"}
	builds, _, _ := newTestBuildVMs(t, 2)
	builds.collector.OwnerDone = CIOwnerDone(kube)
	builds.collector.ReleaseAttempts = 1 // as cmd/factoryd wires it
	builds.collector.RetryWait = time.Hour
	cfg := testCIConfig()
	cfg.Placer = &Placer{Kube: kube, Repos: cfg.Repos}
	spawner, err := NewCISpawner(cfg, forgejo, kube, builds)
	if err != nil {
		t.Fatal(err)
	}
	return spawner
}

func TestNewCISpawnerRequiresConfig(t *testing.T) {
	kube := newFakeKube()
	forgejo := &Forgejo{BaseURL: "http://x"}
	cfg := testCIConfig()
	cfg.Repos = nil
	builds, _, _ := newTestBuildVMs(t, 2)
	if _, err := NewCISpawner(cfg, forgejo, kube, builds); err == nil {
		t.Fatal("want an error for missing Repos")
	}
	cfg = testCIConfig()
	cfg.Placer = &Placer{Kube: kube, Repos: cfg.Repos}
	if _, err := NewCISpawner(cfg, forgejo, kube, nil); err == nil {
		t.Fatal("want an error for missing build VMs")
	}
	if _, err := NewCISpawner(testCIConfig(), forgejo, kube, builds); err == nil {
		t.Fatal("want an error for a missing placer")
	}
}

func TestCISpawnerSpawnsRunnerForWaitingJob(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 42, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)

	spawner.poll(context.Background())

	ns := "factory-agents-ci-42"
	labels, ok := kube.namespaces[ns]
	if !ok {
		t.Fatalf("namespace %s not created", ns)
	}
	// factory.ai/ci is what the build cache's network policy admits for reads
	if labels["factory.ai/task"] != "ci-42" || labels["pod-security.kubernetes.io/enforce"] != "restricted" || labels["factory.ai/ci"] != "true" {
		t.Fatalf("namespace labels = %v", labels)
	}
	if len(hub.registered) != 1 {
		t.Fatalf("registered = %v, want one runner", hub.registered)
	}
	pod, ok := kube.pods[ns+"/"+ciPodName]
	if !ok {
		t.Fatal("runner pod not created")
	}
	spec := pod.spec["spec"].(map[string]any)
	if spec["runtimeClassName"] != "gvisor" || spec["automountServiceAccountToken"] != false {
		t.Fatalf("pod hardening: runtimeClassName=%v automount=%v", spec["runtimeClassName"], spec["automountServiceAccountToken"])
	}
	if spec["restartPolicy"] != "Never" {
		t.Fatalf("restartPolicy = %v, want Never", spec["restartPolicy"])
	}
	if secs, ok := spec["activeDeadlineSeconds"].(int64); !ok || secs != 60*60 {
		t.Fatalf("activeDeadlineSeconds = %v, want 3600", spec["activeDeadlineSeconds"])
	}
	container := spec["containers"].([]any)[0].(map[string]any)
	args := fmt.Sprint(container["args"])
	for _, want := range []string{"one-job", "--url", "http://forgejo-http.forgejo.svc.cluster.local:3000", "$(RUNNER_UUID)", "file:/var/run/secrets/ci/token", "pr-untrusted:host", "--wait"} {
		if !strings.Contains(args, want) {
			t.Fatalf("runner args = %s, missing %q", args, want)
		}
	}
	sc := container["securityContext"].(map[string]any)
	if sc["readOnlyRootFilesystem"] != true || sc["runAsNonRoot"] != true || sc["allowPrivilegeEscalation"] != false {
		t.Fatalf("container securityContext = %v", sc)
	}
	if caps := fmt.Sprint(sc["capabilities"]); caps != "map[drop:[ALL]]" {
		t.Fatalf("capabilities = %s, want drop ALL", caps)
	}
	mounts := fmt.Sprint(container["volumeMounts"])
	for _, path := range []string{"/workspace", "/home/runner", "/tmp", "/var/run/secrets/ci"} {
		if !strings.Contains(mounts, path) {
			t.Fatalf("volumeMounts = %s, missing %s", mounts, path)
		}
	}
	reg := kube.secrets[ns+"/"+ciSecretName]
	if reg["token"] == "" || reg["uuid"] == "" || reg["runner_id"] == "" || reg["repo"] != "sf/ai-software-factory-code" {
		t.Fatalf("registration secret = %v", reg)
	}
	if typ := kube.secretTypes[ns+"/"+ciSecretName]; typ != "Opaque" {
		t.Fatalf("registration secret type = %q, want Opaque", typ)
	}
}

func TestCISpawnerIgnoresNonWaitingJobs(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 1, Status: "running"}, {ID: 2, Status: "success"}}}
	spawner := newTestCISpawner(t, kube, hub)

	spawner.poll(context.Background())

	if len(hub.registered) != 0 {
		t.Fatalf("registered = %v, want none: no job was waiting", hub.registered)
	}
}

func TestCISpawnerIdempotentAcrossPolls(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 7, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)

	spawner.poll(context.Background())
	spawner.poll(context.Background())

	if len(hub.registered) != 1 {
		t.Fatalf("registered = %v, want exactly one runner across two polls", hub.registered)
	}
	if n := len(kube.namespaces); n != 1 {
		t.Fatalf("namespaces = %d, want 1", n)
	}
}

func TestCISpawnerIdempotentAcrossRestart(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 9, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	hub.wantToken = "registrar-tok"
	srv := hub.srv(t)
	forgejo := &Forgejo{BaseURL: srv.URL, Seeded: testSeeded}
	kube.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": "{}"}
	cfg := testCIConfig()
	cfg.Placer = &Placer{Kube: kube, Repos: cfg.Repos}
	builds, _, _ := newTestBuildVMs(t, 2)

	first, err := NewCISpawner(cfg, forgejo, kube, builds)
	if err != nil {
		t.Fatal(err)
	}
	first.poll(context.Background())

	// A restarted factoryd builds a brand new CISpawner against the same
	// cluster and registrar state; the namespace label, not process memory,
	// is what must stop a second registration.
	restarted, err := NewCISpawner(cfg, forgejo, kube, builds)
	if err != nil {
		t.Fatal(err)
	}
	restarted.poll(context.Background())

	if len(hub.registered) != 1 {
		t.Fatalf("registered = %v across a simulated restart, want exactly one", hub.registered)
	}
}

// At most MaxConcurrent runner namespaces live at once; further waiting
// jobs stay queued in Forgejo until a slot frees.
func TestCISpawnerCapsConcurrentRunners(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{
		{ID: 1, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
		{ID: 2, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
		{ID: 3, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
	}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.cfg.MaxConcurrent = 2
	ctx := context.Background()
	spawner.poll(ctx)
	spawner.poll(ctx)
	for id, want := range map[string]bool{"factory-agents-ci-1": true, "factory-agents-ci-2": true, "factory-agents-ci-3": false} {
		if _, ok := kube.namespaces[id]; ok != want {
			t.Fatalf("namespace %s present = %v, want %v with a cap of 2", id, ok, want)
		}
	}
	kube.pods["factory-agents-ci-1/"+ciPodName].phase = "Succeeded"
	hub.jobs[0].Status = "success"
	spawner.poll(ctx)
	if _, ok := kube.namespaces["factory-agents-ci-1"]; ok {
		t.Fatal("finished namespace survived the poll")
	}
	if _, ok := kube.namespaces["factory-agents-ci-3"]; !ok {
		t.Fatal("job 3 not spawned once a slot freed")
	}
}

// A namespace whose pod status cannot be read counts as live: the cap
// fails closed, not open.
func TestCISpawnerCapCountsUnreadableNamespacesAsLive(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{
		{ID: 1, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
		{ID: 2, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
	}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.cfg.MaxConcurrent = 1
	ctx := context.Background()
	spawner.poll(ctx)
	kube.statusErr = map[string]error{"factory-agents-ci-1/" + ciPodName: fmt.Errorf("apiserver says no")}
	spawner.poll(ctx)
	if _, ok := kube.namespaces["factory-agents-ci-2"]; ok {
		t.Fatal("job 2 spawned past the cap while namespace 1's status was unreadable")
	}
	if _, ok := kube.namespaces["factory-agents-ci-1"]; !ok {
		t.Fatal("namespace 1 torn down on an unreadable status")
	}
}

func TestCISpawnerReconcileTearsDownSucceededPod(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 5, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	ns := "factory-agents-ci-5"
	kube.pods[ns+"/"+ciPodName].phase = "Succeeded"

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if _, ok := kube.namespaces[ns]; ok {
		t.Fatal("finished namespace survived reconcile")
	}
	if len(hub.deleted) != 1 {
		t.Fatalf("deleted registrations = %v, want the runner removed", hub.deleted)
	}
}

// A pod that hit activeDeadlineSeconds reads as Failed with no special
// casing: the same teardown path as a normal failure applies.
func TestCISpawnerReconcileTearsDownFailedPod(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 15, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	ns := "factory-agents-ci-15"
	kube.pods[ns+"/"+ciPodName].phase = "Failed"

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if _, ok := kube.namespaces[ns]; ok {
		t.Fatal("deadline-exceeded namespace survived reconcile")
	}
	if len(hub.deleted) != 1 {
		t.Fatalf("deleted registrations = %v, want the runner removed", hub.deleted)
	}
}

// nsWatch is a cluster store that notes, at each death it stores, whether
// namespace ns still exists.
type nsWatch struct {
	*fakeClusterStore
	kube  *fakeKube
	ns    string
	alive []bool
}

func (w *nsWatch) PutPodDeath(ctx context.Context, d PodDeath) error {
	w.kube.mu.Lock()
	_, ok := w.kube.namespaces[w.ns]
	w.kube.mu.Unlock()
	w.alive = append(w.alive, ok)
	return w.fakeClusterStore.PutPodDeath(ctx, d)
}

// A runner pod's end is a death record under its runner's registration
// UUID, stored before its namespace goes: a pod that ended Failed, one
// that ended Succeeded while the kernel's lines name a kill of its UID,
// and one deleted outside the factory, whose events show it existed. A
// pod that ended Succeeded with no kill gets none, and nor does one the
// namespace never held.
func TestCISpawnerRecordsAPlatformEnd(t *testing.T) {
	const uid = "0b6f2f6e-7c1a-4a43-9a51-2f2d2b4e8c11"
	started := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	for name, tc := range map[string]struct {
		phase string // "" leaves no pod
		kill  bool
		rule  DeathRule // "" stores no record
	}{
		"failed with a guard kill":    {"Failed", true, RuleGuardKill},
		"succeeded with a guard kill": {"Succeeded", true, RuleGuardKill},
		"deleted":                     {"", false, RuleDeleted},
		"never created":               {"", false, ""},
		"succeeded":                   {"Succeeded", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			kube := newFakeKube()
			kube.nodeStates = map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1", Ready: true}}
			hub := &ciHub{jobs: []CIJob{{ID: 15, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
			spawner := newTestCISpawner(t, kube, hub)
			spawner.poll(context.Background())
			ns := "factory-agents-ci-15"
			runner := kube.secrets[ns+"/"+ciSecretName]["uuid"]
			watch := &nsWatch{fakeClusterStore: newFakeClusterStore(), kube: kube, ns: ns}
			kernel := &scriptedKernel{}
			if tc.kill {
				kernel.kills = func(int) []KernelKill {
					return []KernelKill{{Node: "sf-1", PodUID: uid, Source: "guard", At: time.Now().Add(-time.Minute)}}
				}
			}
			spawner.deaths.cluster, spawner.deaths.kernel = watch, kernel
			switch {
			case tc.phase != "":
				p := kube.pods[ns+"/"+ciPodName]
				p.phase, p.uid, p.node, p.started = tc.phase, uid, "sf-1", started
				p.containers = []ContainerState{{Name: "runner", State: "terminated", Reason: "Error", ExitCode: 137}}
			case tc.rule != "":
				delete(kube.pods, ns+"/"+ciPodName)
				kube.podEvents = map[string][]PodEvent{ns + "/" + ciPodName: {{Reason: "Started", Type: "Normal", At: started}}}
			default:
				delete(kube.pods, ns+"/"+ciPodName)
			}

			spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

			if _, ok := kube.namespaces[ns]; ok {
				t.Fatal("the ended runner's namespace survived reconcile")
			}
			rec, ok, _ := watch.CIDeath(context.Background(), runner)
			if tc.rule == "" {
				if len(watch.deaths) != 0 || len(watch.alive) != 0 {
					t.Fatalf("stored %+v; want no record", watch.deaths)
				}
				return
			}
			if runner == "" || !ok || rec.Class != DeathPlatform || rec.Rule != tc.rule || watch.deaths["ci/"+runner].Kind != "ci" || rec.Lines != nil {
				t.Fatalf("record of runner %q = %+v, %v; want a ci record of class platform, rule %s, under the runner's UUID, with no lines for a next session", runner, rec, ok, tc.rule)
			}
			if !slices.Equal(watch.alive, []bool{true}) {
				t.Fatalf("namespace alive at each store = %v, want [true]: the record comes before the teardown", watch.alive)
			}
			if tc.phase != "" && (rec.PodUID != uid || !rec.Started.Equal(started) || len(kernel.uids) == 0 || slices.ContainsFunc(kernel.uids, func(u string) bool { return u != uid })) {
				t.Fatalf("record = %+v, kernel asked for %q; want the pod's UID %s and its start %s", rec, kernel.uids, uid, started)
			}
		})
	}
}

// A runner pod's death whose write fails logs the store's error through
// the spawner's scrubber: it can quote a secret the factory holds.
func TestCISpawnerLogsItsStoreErrorScrubbed(t *testing.T) {
	const secret = "pg-password-4f9e2a7c"
	kube := newFakeKube()
	kube.nodeStates = map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1", Ready: true}}
	hub := &ciHub{jobs: []CIJob{{ID: 15, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	ns := "factory-agents-ci-15"
	p := kube.pods[ns+"/"+ciPodName]
	p.phase, p.uid, p.node, p.started = "Failed", "0b6f2f6e-7c1a-4a43-9a51-2f2d2b4e8c11", "sf-1", time.Now().Add(-time.Minute)
	p.containers = []ContainerState{{Name: "runner", State: "terminated", Reason: "Error", ExitCode: 137}}
	spawner.deaths.cluster = failingCluster{fakeClusterStore: newFakeClusterStore(), err: errors.New("connect as factoryd with " + secret + ": refused")}
	spawner.deaths.scrub = redact.New(secret)
	logged := captureLog(t)
	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})
	if out := logged.String(); strings.Contains(out, secret) || !strings.Contains(out, "store the death of runner") {
		t.Fatalf("log:\n%s\nwant the store's error without the secret", out)
	}
}

// ctxEvents is a kube whose events read fails once its context ended, as
// the API server's does.
type ctxEvents struct{ *fakeKube }

func (k ctxEvents) PodEvents(ctx context.Context, namespace, pod string) ([]PodEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return k.fakeKube.PodEvents(ctx, namespace, pod)
}

// A kernel source that never answers holds no teardown: its read of an
// ended pod ends ciDeathMargin before the pod's bound, the pod's events are
// still read in that margin, and the record keeps what the pod shows.
func TestCISpawnerBoundsTheDeathRead(t *testing.T) {
	kube := newFakeKube()
	kube.nodeStates = map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1", Ready: true}}
	hub := &ciHub{jobs: []CIJob{{ID: 15, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	ns := "factory-agents-ci-15"
	cluster := newFakeClusterStore()
	spawner.kube, spawner.deaths.kube = ctxEvents{kube}, ctxEvents{kube}
	spawner.deaths.cluster, spawner.deaths.kernel = cluster, &scriptedKernel{block: func(int) bool { return true }}
	spawner.deathBound = 2500 * time.Millisecond
	p := kube.pods[ns+"/"+ciPodName]
	p.phase, p.uid, p.node, p.started = "Failed", "0b6f2f6e-7c1a-4a43-9a51-2f2d2b4e8c11", "sf-1", time.Now().Add(-time.Minute)
	p.containers = []ContainerState{{Name: "runner", State: "terminated", Reason: "Error", ExitCode: 137}}
	kube.podEvents = map[string][]PodEvent{ns + "/" + ciPodName: {{Reason: "Killing", Type: "Normal"}}}

	began := time.Now()
	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})
	took := time.Since(began)

	rec, ok, _ := cluster.CIDeath(context.Background(), kube.secrets[ns+"/"+ciSecretName]["uuid"])
	if _, alive := kube.namespaces[ns]; alive || !ok || rec.Class != DeathUnknown || rec.ExitCode != 137 || len(rec.Events) != 1 {
		t.Fatalf("namespace alive %v, record %+v, %v; want the teardown and the pod's own facts stored with its event", alive, rec, ok)
	}
	if want := spawner.deathBound - ciDeathMargin; took < want-200*time.Millisecond || took > want+time.Second {
		t.Fatalf("the death read took %s, want about %s: the bound less the margin", took, want)
	}
}

func TestCISpawnerReconcileLeavesRunningPodAlone(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 6, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	ns := "factory-agents-ci-6" // fakeKube.CreatePod defaults phase to "Running"

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if _, ok := kube.namespaces[ns]; !ok {
		t.Fatal("running namespace was torn down")
	}
	if len(hub.deleted) != 0 {
		t.Fatalf("deleted = %v, want none while the pod runs", hub.deleted)
	}
}

// reconcile must not touch agent-task namespaces: they carry the same
// pod-security label but a different name prefix and no ci-runner pod.
func TestCISpawnerReconcileIgnoresAgentNamespaces(t *testing.T) {
	kube := newFakeKube()
	kube.namespaces["factory-agents-t1"] = map[string]string{
		"factory.ai/task": "t1", "pod-security.kubernetes.io/enforce": "restricted",
	}
	hub := &ciHub{}
	spawner := newTestCISpawner(t, kube, hub)

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if _, ok := kube.namespaces["factory-agents-t1"]; !ok {
		t.Fatal("agent task namespace was swept by the CI reconciler")
	}
}

// Roadmap 143: teardown deletes the job's namespace asynchronously, so it
// stays Terminating while its RoleBinding factoryd needs is already gone.
// reconcile must not read such a namespace's pod status (a 403), must not
// log it, and must not count it as live against MaxConcurrent. A Forbidden
// on a namespace that is not being deleted still logs and fails closed.
func TestCISpawnerReconcileSkipsTerminatingNamespaces(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{
		{ID: 1, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
		{ID: 2, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
	}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.cfg.MaxConcurrent = 1
	ctx := context.Background()
	spawner.poll(ctx) // spawns factory-agents-ci-1

	ns := "factory-agents-ci-1"
	kube.terminating[ns] = true // DeleteNamespace returned; the GC is running
	delete(kube.pods, ns+"/"+ciPodName)
	kube.statusErr = map[string]error{ns + "/" + ciPodName: fmt.Errorf("%w: cannot get pods", ErrForbidden)}

	logs := captureLog(t)
	live := spawner.reconcile(ctx, codeCIRepos, &runnerStarts{})
	if out := logs.String(); out != "" {
		t.Fatalf("reconcile of a Terminating namespace logged:\n%s", out)
	}
	if live != 0 {
		t.Fatalf("live = %d, want 0: a Terminating namespace counts as gone", live)
	}
	spawner.poll(ctx)
	if _, ok := kube.namespaces["factory-agents-ci-2"]; !ok {
		t.Fatalf("job 2 stayed queued behind a Terminating namespace:\n%s", logs.String())
	}

	// a live namespace whose pod read is forbidden still logs and holds its
	// slot: the cap fails closed, as before
	delete(kube.terminating, ns)
	kube.namespaces[ns] = map[string]string{
		"factory.ai/task": "ci-1", "pod-security.kubernetes.io/enforce": "restricted",
	}
	delete(kube.statusErr, "factory-agents-ci-2/"+ciPodName) // its pod is gone: reads as not found
	// the fake's DeleteNamespace is synchronous: ci-2 left the list when
	// teardown took it. It comes back without the label reconcile lists by,
	// so only the forbidden namespace 1 is read.
	kube.namespaces["factory-agents-ci-2"]["pod-security.kubernetes.io/enforce"] = ""
	logs.Reset()
	live = spawner.reconcile(ctx, codeCIRepos, &runnerStarts{})
	if live != 1 {
		t.Fatalf("live = %d, want 1: an unreadable namespace still counts as live", live)
	}
	if out := logs.String(); !strings.Contains(out, "ci spawner: reconcile "+ns+" status:") || !strings.Contains(out, "forbidden") {
		t.Fatalf("a Forbidden read of a live namespace was not logged:\n%s", out)
	}
	if _, ok := kube.namespaces[ns]; !ok {
		t.Fatal("the forbidden namespace was torn down despite the failed read")
	}
}

// A setup failure after the namespace is created must still give back the
// runner registration; the half-built namespace itself is left for the next
// reconcile tick, which sees no pod and tears it down.
func TestCISpawnerRollsBackRunnerOnSetupFailure(t *testing.T) {
	kube := newFakeKube()
	kube.saErr = fmt.Errorf("apiserver says no")
	hub := &ciHub{jobs: []CIJob{{ID: 11, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)

	spawner.poll(context.Background())

	if len(hub.registered) != 1 || len(hub.deleted) != 1 {
		t.Fatalf("registered = %v, deleted = %v: a setup failure must roll back the registration", hub.registered, hub.deleted)
	}
	ns := "factory-agents-ci-11"
	if _, ok := kube.namespaces[ns]; !ok {
		t.Fatal("half-built namespace should still exist until the next reconcile")
	}

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if _, ok := kube.namespaces[ns]; ok {
		t.Fatal("half-built namespace survived a reconcile tick")
	}
	if len(hub.deleted) != 1 {
		t.Fatalf("deleted = %v, want no second delete for a registration secret that was never written", hub.deleted)
	}
}

func TestCIEgressSpecAllowlist(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 21, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)

	spawner.poll(context.Background())

	ns := "factory-agents-ci-21"
	cnp := kube.cnps[ns+"/ci-egress"]
	if cnp == nil {
		t.Fatal("ci egress CNP missing")
	}
	cnpStr := fmt.Sprint(cnp)
	if !strings.Contains(cnpStr, "169.254.169.254/32") {
		t.Fatal("egress missing the metadata-address deny")
	}
	for _, host := range []string{"data.forgejo.org", "registry.npmjs.org"} {
		if !strings.Contains(cnpStr, host) {
			t.Fatalf("egress allowlist missing %s: %s", host, cnpStr)
		}
	}
	// go modules come from the factory's proxy: none of the public hosts
	for _, gone := range []string{"proxy.golang.org", "sum.golang.org", "storage.googleapis.com"} {
		if strings.Contains(cnpStr, gone) {
			t.Fatalf("egress allowlist still holds %s: %s", gone, cnpStr)
		}
	}

	var fqdnRule, dnsRule map[string]any
	for _, rule := range cnp["egress"].([]any) {
		r := rule.(map[string]any)
		switch {
		case r["toFQDNs"] != nil:
			fqdnRule = r
		case strings.Contains(fmt.Sprint(r["toEndpoints"]), "kube-dns"):
			dnsRule = r
		}
	}
	if !strings.Contains(cnpStr, "k8s:app.kubernetes.io/name:athens") {
		t.Fatalf("egress missing the module proxy's allow: %s", cnpStr)
	}
	if dnsRule == nil || !strings.Contains(fmt.Sprint(dnsRule), "matchName:"+athensHost) {
		t.Fatalf("DNS rule missing the module proxy: %v", dnsRule)
	}
	if !strings.Contains(fmt.Sprint(fqdnRule["toFQDNs"]), "matchName:registry.npmjs.org") || !strings.Contains(fmt.Sprint(dnsRule), "matchName:registry.npmjs.org") {
		t.Fatalf("the npm registry is not on 443 by name: %v, DNS %v", fqdnRule, dnsRule)
	}
	// an ordinary job drives no build: no Docker Hub host at all
	if strings.Contains(cnpStr, "docker.io") || strings.Contains(cnpStr, "docker.com") {
		t.Fatalf("ordinary runner egress reaches Docker Hub: %s", cnpStr)
	}
	if !strings.Contains(cnpStr, "k8s:app.kubernetes.io/name:forgejo") || !strings.Contains(cnpStr, "port:3000") {
		t.Fatal("egress missing the in-cluster forgejo allow")
	}
	// only image-build reads the build cache
	if strings.Contains(cnpStr, "build-cache") {
		t.Fatalf("ordinary runner egress reaches the build cache: %s", cnpStr)
	}
	if strings.Contains(cnpStr, "kubernetes.default") || strings.Contains(cnpStr, "443 protocol:TCP] map[port:6443") {
		t.Fatal("egress must not reach the Kubernetes API")
	}
}

// A project's runner reaches its staging namespace's pods on 80, 443 and
// 8080 and resolves the Services there only when it is granted staging (a
// smoke runner whose run is a push to main); every other runner of a
// project with staging keeps exactly the project policy.
func TestCIEgressReachesStagingOnlyWhenGranted(t *testing.T) {
	s := &CISpawner{cfg: testCIConfig()}
	const before = `{"egress":[{"toEndpoints":[{"matchLabels":{"k8s:app.kubernetes.io/name":"forgejo","k8s:io.kubernetes.pod.namespace":"forgejo"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},{"toEndpoints":[{"matchLabels":{"k8s:app.kubernetes.io/name":"athens","k8s:io.kubernetes.pod.namespace":"platform"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},{"toFQDNs":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"},{"matchName":"forgejo-http.forgejo.svc.cluster.local"},{"matchName":"athens.platform.svc.cluster.local"},{"matchName":"factoryd.factory.svc.cluster.local"},{"matchName":"forgejo-ssh.forgejo.svc.cluster.local"}]}}]},{"toEndpoints":[{"matchLabels":{"k8s:app.kubernetes.io/name":"forgejo","k8s:io.kubernetes.pod.namespace":"forgejo"}}],"toPorts":[{"ports":[{"port":"2222","protocol":"TCP"}]}]},{"toEndpoints":[{"matchLabels":{"k8s:app":"factoryd","k8s:io.kubernetes.pod.namespace":"factory"}}],"toPorts":[{"ports":[{"port":"8080","protocol":"TCP"}]}]}],"egressDeny":[{"toCIDR":["169.254.169.254/32"]}],"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"ci-runner"}}}`
	repo := CIRepo{Project: "uptime", Staging: "uptime-staging"}
	if got := string(mustJSON(s.ciEgressSpec(nil, repo, ""))); got != before {
		t.Fatalf("without staging:\n%s\nwant\n%s", got, before)
	}
	want := strings.Replace(before, `{"matchName":"forgejo-ssh.forgejo.svc.cluster.local"}`,
		`{"matchName":"forgejo-ssh.forgejo.svc.cluster.local"},{"matchPattern":"*.uptime-staging.svc.cluster.local"}`, 1)
	want = strings.Replace(want, `"k8s:io.kubernetes.pod.namespace":"factory"}}],"toPorts":[{"ports":[{"port":"8080","protocol":"TCP"}]}]}`,
		`"k8s:io.kubernetes.pod.namespace":"factory"}}],"toPorts":[{"ports":[{"port":"8080","protocol":"TCP"}]}]},`+
			`{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"uptime-staging"}}],"toPorts":[{"ports":[{"port":"80","protocol":"TCP"},{"port":"443","protocol":"TCP"},{"port":"8080","protocol":"TCP"}]}]}`, 1)
	if got := string(mustJSON(s.ciEgressSpec(nil, repo, "uptime-staging"))); got != want {
		t.Fatalf("with staging uptime-staging:\n%s\nwant\n%s", got, want)
	}
}

func TestCISpawnerPullSecretCopiedNoOtherCredentials(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 30, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)

	spawner.poll(context.Background())

	ns := "factory-agents-ci-30"
	if typ := kube.secretTypes[ns+"/forgejo-registry"]; typ != "kubernetes.io/dockerconfigjson" {
		t.Fatalf("pull secret type = %q", typ)
	}
	wantSecrets := map[string]bool{ns + "/" + ciSecretName: true, ns + "/forgejo-registry": true}
	for key := range kube.secrets {
		if strings.HasPrefix(key, ns+"/") && !wantSecrets[key] {
			t.Fatalf("unexpected secret %s in the CI namespace: only the runner registration and the pull secret belong there", key)
		}
	}
}

// The factoryd-task ClusterRole grants only create, not get, on secrets:
// a Forbidden read of the registration secret
// must not be mistaken for "no secret was ever written" — the namespace
// must survive so the next reconcile tick retries the read, instead of
// silently losing the deregistration forever.
func TestCISpawnerReconcileRetriesForbiddenRegistrationRead(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 8, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	ns := "factory-agents-ci-8"
	kube.pods[ns+"/"+ciPodName].phase = "Succeeded"
	kube.getErr = map[string]error{ns + "/" + ciSecretName: ErrForbidden}

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if _, ok := kube.namespaces[ns]; !ok {
		t.Fatal("namespace was torn down despite a Forbidden registration read")
	}
	if len(hub.deleted) != 0 {
		t.Fatalf("deleted = %v, want no deregistration while the read is Forbidden", hub.deleted)
	}

	delete(kube.getErr, ns+"/"+ciSecretName)
	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if _, ok := kube.namespaces[ns]; ok {
		t.Fatal("namespace survived once the registration read succeeded")
	}
	if len(hub.deleted) != 1 {
		t.Fatalf("deleted = %v, want the runner deregistered once the read succeeds", hub.deleted)
	}
}

// A crash between RegisterCIRunner succeeding and any local write (the
// namespace, the registration secret) leaves an orphaned Forgejo
// registration with nothing local to recover it from. Forgejo's own runner list is the only record that survives that
// crash: reconcile must find and deregister a runner named for a job that
// has no namespace.
func TestCISpawnerReconcileSweepsOrphanRunnerRegistration(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{}
	spawner := newTestCISpawner(t, kube, hub)
	// a runner registered under spawn's naming convention, but the process
	// crashed before CreateNamespace ever ran for job 99
	hub.runners = map[int64]string{99: "ci-job-99"}

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if len(hub.deleted) != 1 || hub.deleted[0] != 99 {
		t.Fatalf("deleted = %v, want the orphan runner 99 deregistered", hub.deleted)
	}
}

// A runner whose job's namespace exists — spawning or already running —
// must survive sweep: only a registration with no namespace to show for it
// is an orphan.
func TestCISpawnerReconcileLeavesActiveRunnerRegistrationAlone(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 6, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background()) // registers ci-job-6 and creates its namespace

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if len(hub.deleted) != 0 {
		t.Fatalf("deleted = %v, want the active job's runner registration left alone", hub.deleted)
	}
}

// A registration whose name doesn't match spawn's ci-job-<id> convention —
// one a human or another process registered — must never be swept.
func TestCISpawnerReconcileIgnoresForeignRunnerNames(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{}
	spawner := newTestCISpawner(t, kube, hub)
	hub.runners = map[int64]string{5: "some-other-runner"}

	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})

	if len(hub.deleted) != 0 {
		t.Fatalf("deleted = %v, want a non-spawner runner name left alone", hub.deleted)
	}
}

func ciBuildFakes(s *CISpawner) (*fakeHetzner, *cloudres.Memory) {
	return s.builds.provider.(*fakeHetzner), s.builds.registry.(*cloudres.Memory)
}

func podContainer(t *testing.T, kube *fakeKube, ns string) (spec, container map[string]any) {
	t.Helper()
	pod, ok := kube.pods[ns+"/"+ciPodName]
	if !ok {
		t.Fatalf("runner pod in %s not created", ns)
	}
	spec = pod.spec["spec"].(map[string]any)
	return spec, spec["containers"].([]any)[0].(map[string]any)
}

// A pr-untrusted-build job gets a throwaway VM: the runner
// pod, in a restricted namespace like every CI job, carries the VM's
// address and a mounted client pair, and its egress admits exactly that
// VM on the buildkitd port.
func TestCISpawnerBuildJobGetsBuildVM(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 50, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	hz, reg := ciBuildFakes(spawner)

	spawner.poll(context.Background())

	ns := "factory-agents-ci-50"
	if enforce := kube.namespaces[ns]["pod-security.kubernetes.io/enforce"]; enforce != "restricted" {
		t.Fatalf("enforce = %q, want restricted", enforce)
	}
	if strings.Join(hz.calls, ",") != "create firewall/101,create server/102" {
		t.Fatalf("hetzner calls = %v", hz.calls)
	}
	rows, _ := reg.OpenByOwner(context.Background(), "ci", "50")
	if len(rows) != 2 {
		t.Fatalf("registry rows for job 50 = %+v", rows)
	}
	const ip = "203.0.113.102"

	spec, container := podContainer(t, kube, ns)
	if len(spec["containers"].([]any)) != 1 || len(kube.pods) != 1 {
		t.Fatalf("pods = %v, want the runner pod only", kube.pods)
	}
	env := map[string]string{}
	for _, e := range container["env"].([]any) {
		m := e.(map[string]any)
		if v, ok := m["value"].(string); ok {
			env[m["name"].(string)] = v
		}
	}
	if env["BUILDKIT_HOST"] != "tcp://"+ip+":1234" || env["BUILDKIT_TLS_DIR"] != "/var/run/secrets/buildkit" || env["BUILDKIT_TLS_SERVERNAME"] != "buildkitd" {
		t.Fatalf("runner env = %v", env)
	}
	mounted := false
	for _, m := range container["volumeMounts"].([]any) {
		mm := m.(map[string]any)
		if mm["mountPath"] == "/var/run/secrets/buildkit" {
			mounted = mm["readOnly"] == true && mm["name"] == "buildkit-client"
		}
	}
	if !mounted {
		t.Fatalf("volumeMounts = %v, want buildkit-client read-only at /var/run/secrets/buildkit", container["volumeMounts"])
	}
	if !strings.Contains(fmt.Sprint(spec["volumes"]), "map[name:buildkit-client secret:map[secretName:buildkit-client]]") {
		t.Fatalf("volumes = %v", spec["volumes"])
	}

	tlsData := kube.secrets[ns+"/buildkit-client"]
	if len(tlsData) != 3 || tlsData["ca.pem"] == "" || tlsData["cert.pem"] == "" || tlsData["key.pem"] == "" {
		t.Fatalf("buildkit-client secret keys = %v", slices.Sorted(maps.Keys(tlsData)))
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(tlsData["ca.pem"]))
	pair, err := tls.X509KeyPair([]byte(tlsData["cert.pem"]), []byte(tlsData["key.pem"]))
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(pair.Certificate[0])
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: buildVMNow, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatalf("client cert does not chain to the secret's CA: %v", err)
	}
	if !strings.Contains(hz.serverReqs[0].UserData, strings.TrimSpace(tlsData["ca.pem"])) {
		t.Fatal("the VM does not trust the CA the runner's client cert chains to")
	}

	var vmRule map[string]any
	for _, r := range kube.cnps[ns+"/ci-egress"]["egress"].([]any) {
		if m := r.(map[string]any); m["toCIDR"] != nil {
			if vmRule != nil {
				t.Fatal("more than one toCIDR egress rule")
			}
			vmRule = m
		}
	}
	want := map[string]any{
		"toCIDR":  []string{ip + "/32"},
		"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "1234", "protocol": "TCP"}}}},
	}
	if !reflect.DeepEqual(vmRule, want) {
		t.Fatalf("VM egress rule = %v, want %v (CIDR and port in one item)", vmRule, want)
	}
	// buildctl's session answers the VM's registry token requests, so a
	// build runner reaches Docker Hub's token service; the layers are the VM's
	var fqdnRule, dnsRule map[string]any
	for _, r := range kube.cnps[ns+"/ci-egress"]["egress"].([]any) {
		m := r.(map[string]any)
		switch {
		case m["toFQDNs"] != nil:
			fqdnRule = m
		case strings.Contains(fmt.Sprint(m["toEndpoints"]), "kube-dns"):
			dnsRule = m
		}
	}
	if !strings.Contains(fmt.Sprint(fqdnRule["toFQDNs"]), "auth.docker.io") || !strings.Contains(fmt.Sprint(dnsRule), "auth.docker.io") {
		t.Fatalf("build runner egress lacks auth.docker.io in the 443 or DNS rule: %v %v", fqdnRule, dnsRule)
	}
	if s := fmt.Sprint(kube.cnps[ns+"/ci-egress"]); strings.Contains(s, "registry-1.docker.io") || strings.Contains(s, "docker.com") {
		t.Fatalf("build runner egress reaches Docker Hub's registry or CDN: %s", s)
	}
	if dnsRule == nil || !strings.Contains(fmt.Sprint(dnsRule), "build-cache.forgejo.svc.cluster.local") {
		t.Fatalf("DNS rule missing the build cache: %v", dnsRule)
	}
	// the store's token service: its public host resolves in-cluster to the
	// edge gateway, which the policy admits as entity ingress on 443
	if !strings.Contains(fmt.Sprint(dnsRule), "matchName:git.aisoftwarefactory.world") {
		t.Fatalf("DNS rule missing the store's host: %v", dnsRule)
	}
	var gatewayRule map[string]any
	for _, rule := range kube.cnps[ns+"/ci-egress"]["egress"].([]any) {
		if r := rule.(map[string]any); r["toEntities"] != nil {
			gatewayRule = r
		}
	}
	wantGateway := map[string]any{
		"toEntities": []any{"ingress"},
		"toPorts":    []any{map[string]any{"ports": []any{map[string]any{"port": "443", "protocol": "TCP"}}}},
	}
	if !reflect.DeepEqual(gatewayRule, wantGateway) {
		t.Fatalf("gateway egress rule = %v, want %v", gatewayRule, wantGateway)
	}
	var cacheRule map[string]any
	for _, rule := range kube.cnps[ns+"/ci-egress"]["egress"].([]any) {
		r := rule.(map[string]any)
		if strings.Contains(fmt.Sprint(r["toEndpoints"]), "build-cache") {
			cacheRule = r
		}
	}
	wantCache := map[string]any{
		"toEndpoints": []any{map[string]any{
			"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "forgejo",
				"k8s:app.kubernetes.io/name":      "build-cache",
			},
		}},
		"toPorts": []any{map[string]any{
			"ports": []any{map[string]any{"port": "5000", "protocol": "TCP"}},
		}},
	}
	if !reflect.DeepEqual(cacheRule, wantCache) {
		t.Fatalf("build cache egress rule = %v, want %v", cacheRule, wantCache)
	}
	if quota := kube.objects["/api/v1/namespaces/"+ns+"/resourcequotas"]["spec"].(map[string]any)["hard"].(map[string]any); quota["pods"] != "1" {
		t.Fatalf("resource quota pods = %v, want 1", quota["pods"])
	}
	if kube.objects["/api/v1/namespaces/"+ns+"/services"] != nil {
		t.Fatal("a build job must not create a Service")
	}
}

// An ordinary job gets no VM, no client pair and no CIDR egress.
func TestCISpawnerOrdinaryJobGetsNoBuildVM(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 51, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	hz, _ := ciBuildFakes(spawner)

	spawner.poll(context.Background())

	ns := "factory-agents-ci-51"
	if len(hz.calls) != 0 || hz.pricingCalled != 0 {
		t.Fatalf("hetzner calls = %v", hz.calls)
	}
	if _, ok := kube.secrets[ns+"/buildkit-client"]; ok {
		t.Fatal("ordinary job got a buildkit client secret")
	}
	_, container := podContainer(t, kube, ns)
	if s := fmt.Sprint(container["env"], container["volumeMounts"]); strings.Contains(s, "BUILDKIT") || strings.Contains(s, "buildkit") {
		t.Fatalf("ordinary runner carries build wiring: %s", s)
	}
	if strings.Contains(fmt.Sprint(kube.cnps[ns+"/ci-egress"]["egress"]), "toCIDR:") {
		t.Fatal("ordinary job egress has a CIDR rule")
	}
}

// At most CI_BUILD_VMS_MAX VMs live at once: a further build job is not
// claimed (it stays queued in Forgejo) while ordinary jobs still spawn,
// and it is claimed once a finished job's VM is released.
func TestCISpawnerBuildJobsWaitForAVMSlot(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{
		{ID: 1, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"},
		{ID: 2, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"},
		{ID: 3, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
	}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.builds.cfg.Max = 1
	hz, _ := ciBuildFakes(spawner)
	ctx := context.Background()

	spawner.poll(ctx)
	spawner.poll(ctx)

	for ns, want := range map[string]bool{"factory-agents-ci-1": true, "factory-agents-ci-2": false, "factory-agents-ci-3": true} {
		if _, ok := kube.namespaces[ns]; ok != want {
			t.Fatalf("namespace %s present = %v, want %v with one VM slot", ns, ok, want)
		}
	}
	if len(hub.registered) != 2 || len(hz.servers) != 1 {
		t.Fatalf("registered = %v, servers = %d: the queued build job must not be claimed", hub.registered, len(hz.servers))
	}

	kube.pods["factory-agents-ci-1/"+ciPodName].phase = "Succeeded"
	hub.jobs[0].Status = "success"
	spawner.poll(ctx)

	if _, ok := kube.namespaces["factory-agents-ci-2"]; !ok {
		t.Fatal("build job 2 not claimed once job 1's VM was released")
	}
	if len(hz.servers) != 1 {
		t.Fatalf("servers = %d, want job 2's only", len(hz.servers))
	}
}

// Teardown releases the job's VM and firewall and closes their rows before
// it deletes the namespace, whatever ended the job.
func TestCISpawnerTeardownReleasesBuildVM(t *testing.T) {
	for _, phase := range []string{"Succeeded", "Failed"} {
		t.Run(phase, func(t *testing.T) {
			kube := newFakeKube()
			hub := &ciHub{jobs: []CIJob{{ID: 52, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"}}}
			spawner := newTestCISpawner(t, kube, hub)
			hz, reg := ciBuildFakes(spawner)
			ctx := context.Background()
			spawner.poll(ctx)
			ns := "factory-agents-ci-52"
			kube.pods[ns+"/"+ciPodName].phase = phase
			hz.calls = nil

			spawner.reconcile(ctx, codeCIRepos, &runnerStarts{})

			if _, ok := kube.namespaces[ns]; ok {
				t.Fatal("finished build namespace survived reconcile")
			}
			if strings.Join(hz.calls, ",") != "delete server/102,delete firewall/101" || len(hz.servers)+len(hz.firewalls) != 0 {
				t.Fatalf("hetzner calls = %v", hz.calls)
			}
			for id := int64(1); id <= 2; id++ {
				if r, _ := reg.Get(id); r.State != cloudres.StateDeleted {
					t.Fatalf("row %d = %s, want deleted", id, r.State)
				}
			}
			if len(hub.deleted) != 1 {
				t.Fatalf("deleted registrations = %v", hub.deleted)
			}
		})
	}
}

// A VM that cannot be created fails the setup: the registration is rolled
// back and the next reconcile removes the half-built namespace, so the job
// is claimed again later.
func TestCISpawnerBuildVMFailureRollsBack(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 53, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	hz, reg := ciBuildFakes(spawner)
	hz.serverErr = &hcloud.APIError{Status: 403, Code: "resource_limit_exceeded"}
	ctx := context.Background()

	spawner.poll(ctx)

	ns := "factory-agents-ci-53"
	if _, ok := kube.pods[ns+"/"+ciPodName]; ok {
		t.Fatal("runner pod created without a VM")
	}
	if len(hub.deleted) != 1 {
		t.Fatalf("deleted registrations = %v, want the rollback", hub.deleted)
	}
	if rows, _ := reg.Open(ctx, "ci"); len(rows) != 0 || len(hz.firewalls) != 0 {
		t.Fatalf("open rows = %+v, firewalls = %v", rows, hz.firewalls)
	}
	// the provider failed: further ticks claim nothing, no registration churn
	spawner.poll(ctx)
	spawner.poll(ctx)
	if len(hub.registered) != 1 {
		t.Fatalf("registered = %v while backing off, want the first attempt only", hub.registered)
	}
	hz.serverErr = nil
	spawner.builds.now = func() time.Time { return buildVMNow.Add(time.Minute) }
	spawner.poll(ctx)
	spawner.poll(ctx)
	if _, ok := kube.pods[ns+"/"+ciPodName]; !ok {
		t.Fatal("job not claimed again after the back-off")
	}
}

// rbacKube answers reads in a namespace Forbidden until factoryd's
// RoleBinding exists there, as the API server does; bindingErr fails the
// binding's creation.
type rbacKube struct {
	*fakeKube
	bindingErr error
}

func rbacBindingPath(ns string) string {
	return "/apis/rbac.authorization.k8s.io/v1/namespaces/" + ns + "/rolebindings"
}

func (k rbacKube) bound(ns string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, ok := k.objects[rbacBindingPath(ns)]
	return ok
}

func (k rbacKube) Create(ctx context.Context, path string, obj map[string]any) error {
	if k.bindingErr != nil && strings.HasSuffix(path, "/rolebindings") {
		return k.bindingErr
	}
	return k.fakeKube.Create(ctx, path, obj)
}

func (k rbacKube) PodStatus(ctx context.Context, namespace, name string) (string, int32, PodWait, error) {
	if !k.bound(namespace) {
		return "", -1, PodWait{}, fmt.Errorf("%w: GET pods/%s", ErrForbidden, name)
	}
	return k.fakeKube.PodStatus(ctx, namespace, name)
}

func (k rbacKube) GetSecretData(ctx context.Context, namespace, name string) (map[string]string, error) {
	if namespace != "factory" && !k.bound(namespace) {
		return nil, fmt.Errorf("%w: GET secrets/%s", ErrForbidden, name)
	}
	return k.fakeKube.GetSecretData(ctx, namespace, name)
}

// A build VM that fails to provision (hcloud "Primary IP limit exceeded",
// job 1889) leaves a namespace the next reconcile can read and tear down,
// so a later poll spawns the job again.
func TestCISpawnerFailedBuildVMLeavesNoShellNamespace(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 54, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.kube = rbacKube{fakeKube: kube}
	hz, _ := ciBuildFakes(spawner)
	hz.serverErr = &hcloud.APIError{Status: 403, Code: "resource_limit_exceeded", Message: "Primary IP limit exceeded"}
	ctx := context.Background()

	spawner.poll(ctx)
	if live := spawner.reconcile(ctx, codeCIRepos, &runnerStarts{}); live != 0 {
		t.Fatalf("live = %d after the failed spawn, want 0", live)
	}
	if _, ok := kube.namespaces["factory-agents-ci-54"]; ok {
		t.Fatal("the failed spawn's namespace survived a reconcile")
	}
}

// A RoleBinding that cannot be created takes its namespace with it: no
// reconcile could read one without it.
func TestCISpawnerFailedBindingRemovesTheNamespace(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 55, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.kube = rbacKube{fakeKube: kube, bindingErr: errors.New("apiserver says no")}

	spawner.poll(context.Background())

	if _, ok := kube.namespaces["factory-agents-ci-55"]; ok {
		t.Fatal("namespace without its RoleBinding left behind")
	}
	if len(hub.deleted) != 1 {
		t.Fatalf("deleted = %v, want the registration rolled back", hub.deleted)
	}
}

// A firewall its deleting server still holds must not stall the poll loop:
// teardown tries it once and leaves the row deleting; the collector's next
// pass deletes it.
func TestCISpawnerTeardownLeavesAFirewallInUseToTheCollector(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 54, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	hz, reg := ciBuildFakes(spawner)
	ctx := context.Background()
	spawner.poll(ctx)
	kube.pods["factory-agents-ci-54/"+ciPodName].phase = "Succeeded"
	hz.calls, hz.fwInUseTimes = nil, 1

	start := time.Now()
	spawner.reconcile(ctx, codeCIRepos, &runnerStarts{})

	if time.Since(start) > time.Second {
		t.Fatalf("teardown waited %s on the firewall", time.Since(start))
	}
	if strings.Join(hz.calls, ",") != "delete server/102,in use firewall/101" {
		t.Fatalf("hetzner calls = %v", hz.calls)
	}
	if _, ok := kube.namespaces["factory-agents-ci-54"]; ok {
		t.Fatal("namespace survived teardown")
	}
	if r, _ := reg.Get(1); r.State != cloudres.StateDeleting {
		t.Fatalf("firewall row = %s, want deleting", r.State)
	}
	if err := spawner.builds.collector.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	if r, _ := reg.Get(1); r.State != cloudres.StateDeleted || len(hz.firewalls) != 0 {
		t.Fatalf("firewall row = %s, firewalls = %v", r.State, hz.firewalls)
	}
}

// A build job Forgejo still lists as waiting after its namespace was torn
// down gets no second VM within the window; after it, it is claimed again.
func TestCISpawnerDoesNotReclaimATornDownBuildJob(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 60, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	hz, _ := ciBuildFakes(spawner)
	now := buildVMNow
	spawner.now = func() time.Time { return now }
	ctx := context.Background()
	spawner.poll(ctx)
	kube.pods["factory-agents-ci-60/"+ciPodName].phase = "Succeeded"

	spawner.poll(ctx) // tears 60 down; Forgejo still lists it waiting
	spawner.poll(ctx)

	if len(hub.registered) != 1 || len(hz.serverReqs) != 1 {
		t.Fatalf("registered = %v, servers created = %d: a torn-down job was claimed again", hub.registered, len(hz.serverReqs))
	}
	now = now.Add(ciReclaimWindow)
	spawner.poll(ctx)
	if len(hub.registered) != 2 || len(hz.serverReqs) != 2 {
		t.Fatalf("registered = %v, servers created = %d: want the job claimed again after the window", hub.registered, len(hz.serverReqs))
	}
}

// Main CI's jobs on the trusted runner are timed, never served.
func TestCISpawnerTimesTrustedJobsWithoutServingThem(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 60, Name: "check", RunsOn: []string{"ubuntu-latest"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	m, reader := testMetrics(t)
	spawner.cfg.Queue = NewCIQueue(m)
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	spawner.cfg.Queue.now = func() time.Time { return now }
	spawner.poll(context.Background())
	hub.mu.Lock()
	hub.jobs[0].Status, hub.jobs[0].TaskID = "running", 300
	hub.mu.Unlock()
	now = now.Add(30 * time.Second)
	spawner.poll(context.Background())
	if len(hub.registered) != 0 {
		t.Fatalf("registered %v for a trusted job", hub.registered)
	}
	got := histograms(t, reader, "factory.ci.job.queue")
	if !reflect.DeepEqual(got, map[string]histPoint{"job=check,label=ubuntu-latest": {1, 30}}) {
		t.Fatalf("queue %v", got)
	}
	if s, ok := spawner.cfg.Queue.Seconds(300); !ok || s != 30 {
		t.Fatalf("task 300 queue %v %v", s, ok)
	}
}

// A build runner pod waits for its VM's buildkitd in a trusted init
// container; its finish, read before the teardown, is the VM's ready time.
func TestCISpawnerBuildRunnerWaitsForBuildkitdAndReportsReady(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 50, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	_, reg := ciBuildFakes(spawner)
	m, reader := testMetrics(t)
	spawner.builds.metrics = m
	spawner.builds.collector.Deleted = spawner.builds.Deleted
	reg.Now = func() time.Time { return buildVMNow }
	ctx := context.Background()
	spawner.poll(ctx)

	ns := "factory-agents-ci-50"
	spec, container := podContainer(t, kube, ns)
	inits := spec["initContainers"].([]any)
	if len(inits) != 1 {
		t.Fatalf("init containers %v", inits)
	}
	init := inits[0].(map[string]any)
	cmd := fmt.Sprint(init["command"])
	if init["name"] != "buildkitd-ready" || init["image"] != "reg/runner@sha256:abc" ||
		!strings.HasPrefix(cmd, "[/bin/sh -c if timeout 180 sh -c 'until buildctl") || !strings.Contains(cmd, "debug workers") ||
		!strings.HasSuffix(cmd, `then echo ready > /dev/termination-log; exit 0; fi; test -n "${BUILDKITD_LAST_TRY:-}"]`) {
		t.Fatalf("init container %v", init)
	}
	if !reflect.DeepEqual(init["securityContext"], container["securityContext"]) || !reflect.DeepEqual(init["resources"], container["resources"]) {
		t.Fatalf("init container runs under %v %v, the runner under %v %v", init["securityContext"], init["resources"],
			container["securityContext"], container["resources"])
	}
	if env := fmt.Sprint(init["env"]); !strings.Contains(env, "tcp://203.0.113.102:1234") || !strings.Contains(fmt.Sprint(init["volumeMounts"]), "buildkit-client") {
		t.Fatalf("init container env %s mounts %v", env, init["volumeMounts"])
	}

	kube.mu.Lock()
	kube.pods[ns+"/"+ciPodName].phase = "Succeeded"
	kube.initFinished = map[string]time.Time{ns + "/" + ciPodName: buildVMNow.Add(47 * time.Second)}
	kube.mu.Unlock()
	spawner.builds.collector.Now = func() time.Time { return buildVMNow.Add(5 * time.Minute) }
	spawner.poll(ctx)
	if got := histograms(t, reader, "factory.ci.buildvm.ready"); !reflect.DeepEqual(got, map[string]histPoint{"deleted_by=teardown,server_type=cx23": {1, 47}}) {
		t.Fatalf("ready %v", got)
	}
}

// A build VM whose buildkitd never answers fails its pod in the init
// container, before the runner takes the job (#209, 2.28.143.173): the job
// gets a second VM at once, whose init container lets the runner start
// and pr.yml fail loudly if it stays silent too; no third VM.
func TestCISpawnerReplacesASilentBuildVMOnce(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 56, RunsOn: []string{"pr-untrusted-build"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	ctx := context.Background()
	ns := "factory-agents-ci-56"
	lastTry := func() bool {
		spec, _ := podContainer(t, kube, ns)
		init := spec["initContainers"].([]any)[0].(map[string]any)
		return strings.Contains(fmt.Sprint(init["env"]), "BUILDKITD_LAST_TRY")
	}
	fail := func() {
		kube.mu.Lock()
		kube.pods[ns+"/"+ciPodName].phase = "Failed"
		kube.mu.Unlock()
	}

	spawner.poll(ctx)
	if lastTry() {
		t.Fatal("the first VM's init container is its last try")
	}
	fail()
	spawner.poll(ctx) // tears the silent VM down and spawns the second at once
	if len(hub.registered) != 2 || !lastTry() {
		t.Fatalf("registered %v, last try %v: want a second runner at once, on its last try", hub.registered, lastTry())
	}
	fail()
	spawner.poll(ctx)
	if len(hub.registered) != 2 {
		t.Fatalf("registered %v: a second silent VM gets no third", hub.registered)
	}
}

func TestCISpawnerOrdinaryRunnerHasNoInitContainer(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 52, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	spec, _ := podContainer(t, kube, "factory-agents-ci-52")
	if inits := spec["initContainers"].([]any); len(inits) != 0 {
		t.Fatalf("init containers %v", inits)
	}
}

// Task 65: the spawner serves every project agents work on,
// each with its Actions token (the seed project's seeded registrar token,
// the factory project's factory-projects token); a runner registers in,
// and is deleted from, the repository whose job it serves. A project on
// agents none, one before register-project and a row without a file get
// no runner.
func TestCISpawnerServesEveryProjectRepository(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	tokens := map[string]string{"sf/ai-software-factory-code": "registrar-tok", "demo-app/demo-app": "projects-tok"}
	jobs := map[string][]CIJob{
		"sf/ai-software-factory-code": {{ID: 7, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}},
		"demo-app/demo-app":           {{ID: 9, Name: "checks", RunsOn: []string{"pr-untrusted"}, Status: "waiting"}},
	}
	next := int64(100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/")
		parts := strings.SplitN(rest, "/", 3)
		repo := parts[0] + "/" + parts[1]
		if r.Header.Get("Authorization") != "token "+tokens[repo] {
			t.Errorf("%s %s with %q, want %s's own token", r.Method, r.URL.Path, r.Header.Get("Authorization"), repo)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runners/jobs"):
			var out []CIJob
			for _, j := range jobs[repo] {
				if slices.Contains(j.RunsOn, r.URL.Query().Get("labels")) {
					j.Handle = cmp.Or(j.Handle, fmt.Sprintf("attempt-%d", j.ID))
					out = append(out, j)
				}
			}
			json.NewEncoder(w).Encode(nonNil(out))
		case r.Method == http.MethodPost:
			next++
			calls = append(calls, "register "+repo)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d,"uuid":"u","token":"t"}`, next)
		case r.Method == http.MethodDelete:
			calls = append(calls, "delete "+rest)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet:
			io.WriteString(w, "[]")
		}
	}))
	defer srv.Close()
	kube := newFakeKube()
	kube.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": "{}"}
	builds, _, _ := newTestBuildVMs(t, 2)
	store := &memProjects{m: map[string]Project{
		"demo-app": {Name: "demo-app", Repository: "demo-app/demo-app", Objects: "factory", Agents: "coder", File: true, GitToken: "g",
			Environments: []Environment{{Namespace: "demo-app-staging", Path: "deploy/staging"}, {Namespace: "demo-app-prod", Path: "deploy/prod"}}},
		"waiting":                   {Name: "waiting", Repository: "waiting/waiting", Objects: "factory", Agents: "coder", File: true},
		"gone":                      {Name: "gone", Repository: "gone/gone", GitToken: "g"},
		"ai-software-factory-infra": {Name: "ai-software-factory-infra", Repository: "sf/ai-software-factory-infra", Objects: "seed", Agents: "none", File: true, Tokens: policy.SeedTokens{Read: policy.SecretConfig}},
		"ai-software-factory-code":  seedProject("sf/ai-software-factory-code"),
	}}
	store.m["ai-software-factory-code"] = func(p Project) Project { p.Name = "ai-software-factory-code"; return p }(store.m["ai-software-factory-code"])
	cfg := testCIConfig()
	f := &Forgejo{BaseURL: srv.URL, HTTP: srv.Client(), ProjectsToken: "projects-tok", Seeded: testSeeded}
	cfg.Repos = CIReposOf(f, store)
	cfg.Placer = &Placer{Kube: kube, Repos: cfg.Repos}
	spawner, err := NewCISpawner(cfg, f, kube, builds)
	if err != nil {
		t.Fatal(err)
	}
	spawner.poll(context.Background())
	if kube.secrets["factory-agents-ci-9/"+ciSecretName]["repo"] != "demo-app/demo-app" {
		t.Fatalf("job 9's registration = %v", kube.secrets["factory-agents-ci-9/"+ciSecretName])
	}
	// a project's run (its main workflow too) reaches Forgejo's SSH for the
	// deploy key and factoryd's alerts endpoint; the code repository's not
	project, code := fmt.Sprint(kube.cnps["factory-agents-ci-9/ci-egress"]), fmt.Sprint(kube.cnps["factory-agents-ci-7/ci-egress"])
	for _, want := range []string{"port:2222", "k8s:app:factoryd", "port:8080", "matchName:forgejo-ssh.forgejo.svc.cluster.local",
		"matchName:factoryd.factory.svc.cluster.local"} {
		if !strings.Contains(project, want) || strings.Contains(code, want) {
			t.Errorf("%s: in the project's egress %v, in the code's %v", want, strings.Contains(project, want), strings.Contains(code, want))
		}
	}
	// neither staging nor prod: only the smoke runner reaches staging
	if strings.Contains(project, "demo-app-staging") || strings.Contains(project, "demo-app-prod") || strings.Contains(code, "demo-app-staging") {
		t.Errorf("staging in the project's egress %v, prod %v, staging in the code's %v", strings.Contains(project, "demo-app-staging"),
			strings.Contains(project, "demo-app-prod"), strings.Contains(code, "demo-app-staging"))
	}
	if got := kube.pods["factory-agents-ci-9/"+ciPodName].spec["metadata"].(map[string]any)["labels"]; !reflect.DeepEqual(got, map[string]string{"app.kubernetes.io/name": "ci-runner", CIJobLabel: "checks"}) {
		t.Errorf("pr-untrusted pod labels = %v, want the ci-runner name and its job", got)
	}
	if !strings.Contains(project, "matchName:registry.npmjs.org") || !strings.Contains(code, "matchName:registry.npmjs.org") {
		t.Errorf("the npm registry: in the project's egress %v, in the code's %v", strings.Contains(project, "registry.npmjs.org"), strings.Contains(code, "registry.npmjs.org"))
	}
	if kube.createdNs["factory-agents-ci-9"][CIProjectLabel] != "demo-app" || kube.createdNs["factory-agents-ci-7"][CIProjectLabel] != "" {
		t.Errorf("namespace labels: %v / %v", kube.createdNs["factory-agents-ci-9"], kube.createdNs["factory-agents-ci-7"])
	}
	kube.pods["factory-agents-ci-9/"+ciPodName].phase = "Succeeded"
	mu.Lock()
	jobs["demo-app/demo-app"][0].Status = "success"
	mu.Unlock()
	spawner.poll(context.Background())
	mu.Lock()
	defer mu.Unlock()
	want := []string{"register sf/ai-software-factory-code", "register demo-app/demo-app", "delete demo-app/demo-app/actions/runners/102"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
}

// smokeHub scripts demo/demo's Forgejo for the smoke runner: its jobs, its
// newest tasks, and its runs, answered whatever the query's filters (a
// Forgejo that drops an unknown filter answers the newest runs).
type smokeHub struct {
	mu       sync.Mutex
	jobs     []CIJob
	tasks    []ActionTask
	runs     []ActionRun
	runsFail bool
	// failList is a label whose job list answers 500
	failList string
	deleted  []string
	next     int64
}

func (h *smokeHub) set(f func(h *smokeHub)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *smokeHub) spawner(t *testing.T, kube *fakeKube) (*CISpawner, CIRepo) {
	t.Helper()
	h.next = 100
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if r.Header.Get("Authorization") != "token projects-tok" {
			t.Errorf("%s %s with %q, want the project's token", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runners/jobs"):
			if h.failList != "" && r.URL.Query().Get("labels") == h.failList {
				http.Error(w, "the job list is down", http.StatusInternalServerError)
				return
			}
			var out []CIJob
			for _, j := range h.jobs {
				if slices.Contains(j.RunsOn, r.URL.Query().Get("labels")) {
					out = append(out, j)
				}
			}
			json.NewEncoder(w).Encode(nonNil(out))
		case r.URL.Path == "/api/v1/repos/demo/demo/actions/tasks":
			json.NewEncoder(w).Encode(map[string]any{"workflow_runs": nonNil(h.tasks)})
		case r.URL.Path == "/api/v1/repos/demo/demo/actions/runs":
			if h.runsFail {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"workflow_runs": nonNil(h.runs)})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/demo/demo/actions/runners":
			h.next++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d,"uuid":"u","token":"t"}`, h.next)
		case r.Method == http.MethodDelete:
			h.deleted = append(h.deleted, strings.TrimPrefix(r.URL.Path, "/api/v1/repos/demo/demo/actions/runners/"))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/demo/demo/actions/runners":
			io.WriteString(w, "[]")
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	kube.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": "{}"}
	builds, _, _ := newTestBuildVMs(t, 2)
	repo := CIRepo{Repo: Repo{Owner: "demo", Name: "demo"}, Token: "projects-tok", Project: "demo", Cache: "cache-ci-demo", CacheGiB: 10, Staging: "demo-staging"}
	cfg := testCIConfig()
	cfg.Repos = func(context.Context) ([]CIRepo, error) { return []CIRepo{repo}, nil }
	cfg.Placer = &Placer{Kube: kube, Repos: cfg.Repos}
	spawner, err := NewCISpawner(cfg, &Forgejo{BaseURL: srv.URL, HTTP: srv.Client()}, kube, builds)
	if err != nil {
		t.Fatal(err)
	}
	return spawner, repo
}

func smokeJob(id int64, status, handle string, task int64) CIJob {
	return CIJob{ID: id, Name: "smoke", RunsOn: []string{"demo-smoke"}, Status: status, Handle: handle, TaskID: task}
}

// demoRuns are the newest runs of demo/demo: run 7 a push to main, run 8 a
// pull request, run 9 a push to another branch, run 10 a pull request's
// pull_request_target workflow, which runs on main, run 11 the push of a
// tag named main, whose prettyref reads "main" too.
var demoRuns = []ActionRun{{ID: 70, Index: 7, Event: "push", PrettyRef: "main", EventPayload: `{"ref":"refs/heads/main","before":"a1"}`},
	{ID: 80, Index: 8, Event: "pull_request", PrettyRef: "#3", EventPayload: `{"action":"opened","number":3}`},
	{ID: 90, Index: 9, Event: "push", PrettyRef: "feature", EventPayload: `{"ref":"refs/heads/feature"}`},
	{ID: 100, Index: 10, Event: "pull_request", PrettyRef: "main", EventPayload: `{"action":"opened","number":4}`},
	{ID: 110, Index: 11, Event: "push", PrettyRef: "main", EventPayload: `{"ref":"refs/tags/main"}`}}

// A staging project's <project>-smoke job gets a runner bound to the job's
// attempt, labelled the smoke runner and with its handle, without staging
// and without the project's CI cache, which pull request jobs write. Once
// it took the job, staging's egress follows only when the job's run, read
// by its own fields, is a push to main; any other run's runner is torn
// down, the reason logged once. A job without a handle is never served; a
// bound runner whose job is gone, or whose job waits again as another
// attempt, is torn down.
func TestCISpawnerServesTheSmokeJobOnlyForAPushToMain(t *testing.T) {
	logs := captureLog(t)
	kube := newFakeKube()
	hub := &smokeHub{jobs: []CIJob{smokeJob(11, "waiting", "h-11", 0), smokeJob(12, "waiting", "h-12", 0), smokeJob(13, "waiting", "h-13", 0),
		smokeJob(14, "waiting", "", 0), smokeJob(15, "waiting", "h-15", 0), smokeJob(16, "waiting", "h-16", 0), smokeJob(17, "waiting", "h-17", 0),
		smokeJob(18, "waiting", "h-18", 0)},
		tasks: []ActionTask{{ID: 505, RunNumber: 11}, {ID: 504, RunNumber: 10}, {ID: 503, RunNumber: 9}, {ID: 502, RunNumber: 8}, {ID: 501, RunNumber: 7}}, runs: demoRuns}
	spawner, repo := hub.spawner(t, kube)

	spawner.poll(context.Background())
	for _, id := range []string{"11", "12", "13", "15", "16", "17", "18"} {
		ns := "factory-agents-ci-" + id
		if l := kube.createdNs[ns]; l[CIRoleLabel] != "smoke" || l[CIProjectLabel] != "demo" || l[CIHandleLabel] != "h-"+id {
			t.Fatalf("%s labels = %v, want the smoke role of project demo and handle h-%s", ns, l, id)
		}
		if egress := string(mustJSON(kube.cnps[ns+"/ci-egress"])); strings.Contains(egress, "demo-staging") {
			t.Fatalf("%s reaches staging before its run is read: %s", ns, egress)
		}
		if claim := kube.objects["/api/v1/namespaces/"+ns+"/persistentvolumeclaims"]; claim != nil {
			t.Fatalf("%s claims %v, want no cache", ns, claim)
		}
	}
	if _, ok := kube.createdNs["factory-agents-ci-14"]; ok {
		t.Fatal("job 14 names no handle, but got a runner")
	}
	pod := kube.pods["factory-agents-ci-11/"+ciPodName].spec
	if got, want := pod["metadata"].(map[string]any)["labels"], map[string]string{"app.kubernetes.io/name": "ci-runner", CIRoleLabel: "smoke", CIJobLabel: "smoke"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("smoke pod labels = %v, want %v", got, want)
	}
	spec := pod["spec"].(map[string]any)
	container := spec["containers"].([]any)[0].(map[string]any)
	wantArgs := []any{"one-job", "--url", "http://forgejo-http.forgejo.svc.cluster.local:3000", "--uuid", "$(RUNNER_UUID)",
		"--token-url", "file:/var/run/secrets/ci/token", "--label", "demo-smoke:host", "--handle", "h-11", "--wait"}
	if !reflect.DeepEqual(container["args"], wantArgs) {
		t.Fatalf("smoke runner args = %v, want %v", container["args"], wantArgs)
	}
	var vols, mounts, env []string
	for _, v := range spec["volumes"].([]any) {
		vols = append(vols, v.(map[string]any)["name"].(string))
	}
	for _, m := range container["volumeMounts"].([]any) {
		mounts = append(mounts, m.(map[string]any)["mountPath"].(string))
	}
	for _, e := range container["env"].([]any) {
		env = append(env, e.(map[string]any)["name"].(string))
	}
	if want := []string{"workspace", "home", "tmp", "registration"}; !reflect.DeepEqual(vols, want) {
		t.Errorf("smoke pod volumes = %v, want %v", vols, want)
	}
	if want := []string{"/workspace", "/home/runner", "/tmp", "/var/run/secrets/ci"}; !reflect.DeepEqual(mounts, want) {
		t.Errorf("smoke runner mounts = %v, want %v", mounts, want)
	}
	if want := []string{"HOME", "GOMAXPROCS", "RUNNER_UUID"}; !reflect.DeepEqual(env, want) {
		t.Errorf("smoke runner env = %v, want %v (no PATH naming /cache)", env, want)
	}

	hub.set(func(h *smokeHub) {
		h.jobs = []CIJob{smokeJob(11, "running", "h-11", 501), smokeJob(12, "running", "h-12", 502), smokeJob(14, "waiting", "", 0),
			smokeJob(15, "waiting", "h-15b", 0), smokeJob(16, "running", "h-16", 503), smokeJob(17, "running", "h-17", 504),
			smokeJob(18, "running", "h-18", 505)}
	})
	spawner.poll(context.Background())
	spawner.poll(context.Background())

	if got, want := string(mustJSON(kube.cnps["factory-agents-ci-11/ci-egress"])), string(mustJSON(spawner.ciEgressSpec(nil, repo, "demo-staging"))); got != want {
		t.Fatalf("job 11's run is a push to main, its egress = %s, want %s", got, want)
	}
	if want := []string{"factory-agents-ci-11/ci-egress"}; !reflect.DeepEqual(kube.applies, want) {
		t.Fatalf("applied egress = %v, want %v once", kube.applies, want)
	}
	// the second poll walks the jobs in order (12 refused, 15 a new
	// attempt, 16, 17 and 18 refused), then sweeps 13; the third spawns 15
	// again
	if want := []string{"factory-agents-ci-12", "factory-agents-ci-15", "factory-agents-ci-16", "factory-agents-ci-17", "factory-agents-ci-18",
		"factory-agents-ci-13"}; !reflect.DeepEqual(kube.deletedNs, want) {
		t.Fatalf("deleted namespaces = %v, want %v", kube.deletedNs, want)
	}
	hub.set(func(h *smokeHub) {
		if want := []string{"102", "104", "105", "106", "107", "103"}; !reflect.DeepEqual(h.deleted, want) {
			t.Fatalf("deregistered runners = %v, want %v", h.deleted, want)
		}
	})
	if args := fmt.Sprint(kube.pods["factory-agents-ci-15/"+ciPodName].spec["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["args"]); !strings.Contains(args, "--handle h-15b --wait") {
		t.Fatalf("job 15's new attempt: runner args = %s, want it bound to h-15b", args)
	}
	for _, line := range []string{
		"ci spawner: job 12 (demo-smoke) is in run 8, no push to main: no staging, its runner torn down",
		"ci spawner: job 16 (demo-smoke) is in run 9, no push to main: no staging, its runner torn down",
		"ci spawner: job 17 (demo-smoke) is in run 10, no push to main: no staging, its runner torn down",
		"ci spawner: job 18 (demo-smoke) is in run 11, no push to main: no staging, its runner torn down",
		"ci spawner: job 14 (demo-smoke) names no handle to bind a runner to: not served",
		"ci spawner: factory-agents-ci-13: its job is neither waiting nor running: torn down",
		"ci spawner: factory-agents-ci-15: bound to attempt h-15, its job now waits as h-15b: torn down",
	} {
		if n := strings.Count(logs.String(), line); n != 1 {
			t.Errorf("%q logged %d times, want once; log:\n%s", line, n, logs)
		}
	}

	// a re-run of job 11 after its runner finished is a new attempt
	kube.pods["factory-agents-ci-11/"+ciPodName].phase = "Succeeded"
	hub.set(func(h *smokeHub) { h.jobs[0] = smokeJob(11, "waiting", "h-11b", 0) })
	spawner.poll(context.Background())
	if args := fmt.Sprint(kube.pods["factory-agents-ci-11/"+ciPodName].spec["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["args"]); !strings.Contains(args, "--handle h-11b --wait") {
		t.Fatalf("re-run's runner args = %s, want it bound to h-11b", args)
	}
}

// Staging stays closed while factoryd cannot tie the running attempt to
// the runner or read its run: the job running as another attempt than the
// runner's, its task not yet among the newest (logged once per attempt),
// the runs unreadable, the policy not applied. The runner keeps its
// namespace, and staging opens once the run reads as a push to main.
func TestCISpawnerKeepsStagingClosedUntilItReadsThePush(t *testing.T) {
	logs := captureLog(t)
	kube := newFakeKube()
	hub := &smokeHub{jobs: []CIJob{smokeJob(21, "waiting", "h-21", 0)}, tasks: []ActionTask{{ID: 600, RunNumber: 8}}, runs: demoRuns}
	spawner, repo := hub.spawner(t, kube)
	spawner.poll(context.Background())

	const ns = "factory-agents-ci-21"
	closed := func(step string) {
		t.Helper()
		if _, ok := kube.namespaces[ns]; !ok {
			t.Fatalf("%s: %s was torn down", step, ns)
		}
		if len(kube.applies) != 0 || strings.Contains(string(mustJSON(kube.cnps[ns+"/ci-egress"])), "demo-staging") {
			t.Fatalf("%s: staging opened (%v)", step, kube.applies)
		}
	}
	hub.set(func(h *smokeHub) {
		h.jobs = []CIJob{smokeJob(21, "running", "h-21x", 601)}
		h.tasks = []ActionTask{{ID: 601, RunNumber: 7}}
	})
	spawner.poll(context.Background())
	closed("another attempt running")

	hub.set(func(h *smokeHub) {
		h.jobs = []CIJob{smokeJob(21, "running", "h-21", 601)}
		h.tasks = []ActionTask{{ID: 600, RunNumber: 8}}
	})
	spawner.poll(context.Background())
	spawner.poll(context.Background())
	closed("task 601 not listed")
	if line := "ci spawner: job 21: its task 601 is not among demo/demo's newest tasks"; strings.Count(logs.String(), line) != 1 {
		t.Errorf("%q logged %d times over two polls, want once; log:\n%s", line, strings.Count(logs.String(), line), logs)
	}

	hub.set(func(h *smokeHub) { h.tasks = []ActionTask{{ID: 601, RunNumber: 7}}; h.runsFail = true })
	spawner.poll(context.Background())
	closed("runs unreadable")

	hub.set(func(h *smokeHub) { h.runsFail = false })
	kube.applyErr = errors.New("apply refused")
	spawner.poll(context.Background())
	closed("policy not applied")

	kube.applyErr = nil
	spawner.poll(context.Background())
	spawner.poll(context.Background())
	if want := []string{ns + "/ci-egress"}; !reflect.DeepEqual(kube.applies, want) {
		t.Fatalf("applied egress = %v, want %v once", kube.applies, want)
	}
	if got, want := string(mustJSON(kube.cnps[ns+"/ci-egress"])), string(mustJSON(spawner.ciEgressSpec(nil, repo, "demo-staging"))); got != want {
		t.Fatalf("egress = %s, want %s", got, want)
	}
}

// review-task65 m8: a CI namespace from before projects names no
// repository; its runner is the code repository's.
func TestCISpawnerTeardownOfAnOldNamespace(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 5, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	spawner := newTestCISpawner(t, kube, hub)
	spawner.poll(context.Background())
	ns := "factory-agents-ci-5"
	delete(kube.secrets[ns+"/"+ciSecretName], "repo")
	kube.pods[ns+"/"+ciPodName].phase = "Succeeded"
	logs := captureLog(t)
	spawner.reconcile(context.Background(), codeCIRepos, &runnerStarts{})
	if strings.Contains(logs.String(), "left to itself") {
		t.Fatalf("teardown did not take the runner as the code repository's:\n%s", logs)
	}
	if len(hub.deleted) != 1 {
		t.Fatalf("deleted registrations = %v, want the runner removed from the code repository", hub.deleted)
	}
}

// Main's jobs stay off the shared cache, so their GOCACHE, GOPATH
// and npm cache fill the pod's own tmp emptyDir: a real app's cold checks
// pass 1 GiB and the kubelet killed the pod mid-download (round 2's exit
// test, linkshort3 runs 1 to 22). The limit holds a cold checks run.
func TestCIRunnerTmpHoldsAColdMainChecksRun(t *testing.T) {
	spawner := newTestCISpawner(t, newFakeKube(), &ciHub{})
	pod, _ := spawner.runnerPodSpec(ciJobKind{label: "pr-untrusted"}, CIRepo{Cache: "cache-ci-linkshort3"}, nil, false)["spec"].(map[string]any)
	vols, _ := pod["volumes"].([]any)
	for _, v := range vols {
		m, _ := v.(map[string]any)
		if m["name"] != "tmp" {
			continue
		}
		ed, _ := m["emptyDir"].(map[string]any)
		if lim, _ := ed["sizeLimit"].(string); lim != "4Gi" {
			t.Fatalf("tmp emptyDir sizeLimit = %v, want 4Gi", ed["sizeLimit"])
		}
		return
	}
	t.Fatal("no tmp emptyDir with a size limit found")
}

// The runner pod's memory limit, the namespace quota's limits.memory and
// the LimitRange's max are one value, above the 4Gi that vet of the
// largest package outgrew; a job no project file sizes requests 1Gi, and
// the quota lets a sized job request up to the limit.
func TestCIMemoryLimitFitsTheSuitesPeak(t *testing.T) {
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 51, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	newTestCISpawner(t, kube, hub).poll(context.Background())
	ns := "factory-agents-ci-51"
	_, container := podContainer(t, kube, ns)
	resources := container["resources"].(map[string]any)
	limit := resources["limits"].(map[string]any)["memory"]
	quota := kube.objects["/api/v1/namespaces/"+ns+"/resourcequotas"]["spec"].(map[string]any)["hard"].(map[string]any)["limits.memory"]
	max := kube.objects["/api/v1/namespaces/"+ns+"/limitranges"]["spec"].(map[string]any)["limits"].([]any)[0].(map[string]any)["max"].(map[string]any)["memory"]
	if limit != quota || limit != max {
		t.Fatalf("pod limit %v, quota limits.memory %v, LimitRange max %v: want one value", limit, quota, max)
	}
	var gi int64
	if _, err := fmt.Sscanf(fmt.Sprint(limit), "%dGi", &gi); err != nil || gi<<30 <= 4294967296 {
		t.Fatalf("memory limit %v, want a whole number of Gi above 4Gi", limit)
	}
	if req := resources["requests"].(map[string]any)["memory"]; req != "1Gi" {
		t.Fatalf("requests.memory = %v, want 1Gi", req)
	}
	if req := kube.objects["/api/v1/namespaces/"+ns+"/resourcequotas"]["spec"].(map[string]any)["hard"].(map[string]any)["requests.memory"]; req != limit {
		t.Fatalf("quota requests.memory = %v, want the limit %v", req, limit)
	}
	var procs any
	for _, e := range container["env"].([]any) {
		if m := e.(map[string]any); m["name"] == "GOMAXPROCS" {
			procs = m["value"]
		}
	}
	if procs != "2" {
		t.Fatalf("GOMAXPROCS = %v, want 2: go test -p follows it", procs)
	}
}

// The pull-request workflow's GOMEMLIMIT leaves the pod room beside the Go
// processes it bounds: Postgres, the runner, gVisor's own memory and the
// page cache of the build. The compile of internal/factoryd's test binary
// peaked at 3287 MiB under 3000MiB, and the kernel kept the pod alive at
// 5Gi; without the limit it peaked at 4987 MiB and the pod was killed.
func TestPullRequestJobsKeepGoUnderThePodLimit(t *testing.T) {
	data, err := os.ReadFile("../../.forgejo/workflows/pr.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Env  map[string]string `yaml:"env"`
		Jobs map[string]struct {
			Env   map[string]string `yaml:"env"`
			Steps []struct {
				Env map[string]string `yaml:"env"`
				Run string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`^([0-9]+)MiB$`).FindStringSubmatch(wf.Env["GOMEMLIMIT"])
	if m == nil {
		t.Fatalf("pr.yml env GOMEMLIMIT = %q, want a number of MiB", wf.Env["GOMEMLIMIT"])
	}
	soft, _ := strconv.ParseInt(m[1], 10, 64)
	for name, job := range wf.Jobs {
		_, set := job.Env["GOMEMLIMIT"]
		for _, st := range job.Steps {
			_, inStep := st.Env["GOMEMLIMIT"]
			set = set || inStep || strings.Contains(st.Run, "GOMEMLIMIT")
		}
		if set {
			t.Errorf("job %s sets GOMEMLIMIT itself: the workflow's one value is the bound this test holds", name)
		}
	}
	var gi int64
	if _, err := fmt.Sscanf(fmt.Sprint(ciLimits["memory"]), "%dGi", &gi); err != nil {
		t.Fatalf("ciLimits memory = %v, want a whole number of Gi", ciLimits["memory"])
	}
	if limit := gi << 10; soft > limit*6/10 {
		t.Fatalf("GOMEMLIMIT %d MiB is above 60 percent of the pod's %d MiB: the build's page cache and gVisor need the rest", soft, limit)
	}
}

// pullRig is a spawner with one waiting job whose runner pod is spawned,
// on a clock the test moves.
type pullRig struct {
	t       *testing.T
	spawner *CISpawner
	kube    *fakeKube
	hub     *ciHub
	ns      string
	now     time.Time
}

func newPullRig(t *testing.T, job int64) *pullRig {
	t.Helper()
	r := &pullRig{t: t, kube: newFakeKube(), now: time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC), ns: fmt.Sprintf("factory-agents-ci-%d", job)}
	r.hub = &ciHub{jobs: []CIJob{{ID: job, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	r.spawner = newTestCISpawner(t, r.kube, r.hub)
	r.spawner.now = func() time.Time { return r.now }
	r.poll(0)
	return r
}

// poll moves the clock by after and polls.
func (r *pullRig) poll(after time.Duration) {
	r.now = r.now.Add(after)
	r.spawner.poll(context.Background())
}

// waits sets what the job's pod waits in.
func (r *pullRig) waits(reason string) {
	r.t.Helper()
	r.kube.mu.Lock()
	defer r.kube.mu.Unlock()
	p := r.kube.pods[r.ns+"/"+ciPodName]
	if p == nil {
		r.t.Fatalf("the job has no pod in %s", r.ns)
	}
	p.phase, p.wait = "Pending", PodWait{Reason: reason, Message: pullDenied}
}

// failPull lets the job's pod fail its pull, seen by one poll, and polls
// again 4 minutes later.
func (r *pullRig) failPull() {
	r.t.Helper()
	r.waits("ErrImagePull")
	r.poll(0)
	r.poll(4 * time.Minute)
}

const pullDenied = `Back-off pulling image "git.example/sf/ci-runner:1": unauthorized: authentication required`

// A runner pod the spawner has seen fail its pull for longer than
// ciPullWait gives its room back: its namespace is deleted, and the job
// spawns again with a copy of the pull secret as it reads then. The log
// names the pod, the job, the reason and the pull's message.
func TestCISpawnerTearsDownARunnerThatCannotPullItsImage(t *testing.T) {
	r := newPullRig(t, 61)
	r.waits("ImagePullBackOff")
	r.poll(0)
	r.kube.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": `{"auths":{"git.example":{"auth":"new"}}}`}
	logs := captureLog(t)

	r.poll(4 * time.Minute)

	if !slices.Contains(r.kube.deletedNs, r.ns) {
		t.Fatalf("deleted namespaces = %v, want %s: the pod's storage stays taken", r.kube.deletedNs, r.ns)
	}
	if len(r.hub.registered) != 2 || len(r.hub.deleted) != 1 {
		t.Fatalf("registered %v, deleted %v: want the first runner removed and the job spawned again", r.hub.registered, r.hub.deleted)
	}
	if got := r.kube.secrets[r.ns+"/forgejo-registry"][".dockerconfigjson"]; got != `{"auths":{"git.example":{"auth":"new"}}}` {
		t.Fatalf("the new namespace's pull secret = %q, want the copy of the secret as it reads now", got)
	}
	if p := r.kube.pods[r.ns+"/"+ciPodName]; p == nil || p.phase != "Running" {
		t.Fatalf("the job's new pod = %+v, want one spawned again", p)
	}
	line := "ci spawner: " + r.ns + ": the runner pod of job 61 cannot pull its image (ImagePullBackOff: " + pullDenied + "): torn down, and the job spawns again with a new copy of the pull secret (try 1 of 3)"
	if !strings.Contains(logs.String(), line) || strings.Contains(logs.String(), "storage") {
		t.Fatalf("the log = %q, want %q and no word of storage", logs.String(), line)
	}
}

// The wait counts from the poll that first saw the pull fail, not from the
// pod's start: a pod that started 10 minutes ago and fails its pull now
// stays, and goes 4 minutes after that. A pull seen failing for 2 minutes
// stays, a pull that goes on starts the wait anew, and a pod whose
// container is being created has failed no pull.
func TestCISpawnerCountsThePullWaitFromTheFirstFailureItSaw(t *testing.T) {
	stays := func(t *testing.T, r *pullRig, when string) {
		t.Helper()
		if _, ok := r.kube.namespaces[r.ns]; !ok || len(r.kube.deletedNs) != 0 || len(r.hub.registered) != 1 {
			t.Fatalf("%s: namespaces deleted %v, registered %v: want the pod left alone", when, r.kube.deletedNs, r.hub.registered)
		}
	}
	t.Run("a pod that started 10 minutes ago", func(t *testing.T) {
		r := newPullRig(t, 62)
		r.poll(10 * time.Minute)
		r.waits("ErrImagePull")
		r.poll(0)
		stays(t, r, "at the first failure seen")
		r.poll(2 * time.Minute)
		stays(t, r, "2 minutes after it")
		r.poll(2 * time.Minute)
		if !slices.Contains(r.kube.deletedNs, r.ns) || len(r.hub.registered) != 2 {
			t.Fatalf("4 minutes after the first failure seen: deleted %v, registered %v: want the pod torn down and the job spawned again", r.kube.deletedNs, r.hub.registered)
		}
	})
	t.Run("a pull that goes on", func(t *testing.T) {
		r := newPullRig(t, 62)
		r.waits("ImagePullBackOff")
		r.poll(0)
		r.waits("ContainerCreating")
		r.poll(2 * time.Minute)
		r.waits("ImagePullBackOff")
		r.poll(2 * time.Minute)
		stays(t, r, "4 minutes after a failure the pull got past")
	})
	t.Run("ContainerCreating for 10 minutes", func(t *testing.T) {
		r := newPullRig(t, 62)
		r.waits("ContainerCreating")
		r.poll(0)
		r.poll(10 * time.Minute)
		stays(t, r, "with no pull failure")
	})
}

// A job whose runner could not pull its image ciPullTries times gets no
// pod at once: every poll's log says the image cannot be pulled, why, and
// when the next try comes, not that storage is short. After ciPullRetry
// the job gets one more pod, and one more failure waits again.
func TestCISpawnerRetriesSlowlyARunnerWhoseImageCannotBePulled(t *testing.T) {
	r := newPullRig(t, 63)
	r.failPull() // torn down at 10:04, spawned again
	r.failPull() // torn down at 10:08, spawned again
	if len(r.hub.registered) != 3 {
		t.Fatalf("registered %v: want the job spawned three times", r.hub.registered)
	}
	r.waits("ErrImagePull")
	r.poll(0)
	queued := func(when, next string, pods int) {
		t.Helper()
		// the poll that tears the pod down, and the one after it
		for poll, after := range []time.Duration{4 * time.Minute, 0} {
			logs := captureLog(t)
			r.poll(after)
			if _, ok := r.kube.namespaces[r.ns]; ok || len(r.hub.registered) != pods {
				t.Fatalf("%s, poll %d: namespace %v, registered %v: want the pod torn down and no pod after it", when, poll+1, r.kube.namespaces[r.ns], r.hub.registered)
			}
			line := "ci spawner: job 63 (pr-untrusted) stays queued: its runner pod could not pull its image (ErrImagePull: " + pullDenied + "): the next try comes at " + next
			if strings.Count(logs.String(), line) != 1 || strings.Contains(logs.String(), "storage") {
				t.Fatalf("%s, poll %d: the log = %q, want %q once and no word of storage", when, poll+1, logs.String(), line)
			}
		}
	}
	queued("the third failure, at 10:12", "2026-11-19T10:27:00Z", 3)
	r.poll(14 * time.Minute) // 10:26
	if len(r.hub.registered) != 3 {
		t.Fatalf("registered %v at 10:26: want no pod before the slow retry", r.hub.registered)
	}
	r.poll(2 * time.Minute) // 10:28, 16 minutes after the third failure
	if len(r.hub.registered) != 4 || r.kube.pods[r.ns+"/"+ciPodName] == nil {
		t.Fatalf("registered %v at 10:28: want one more pod", r.hub.registered)
	}
	r.waits("ErrImagePull")
	r.poll(0)
	queued("the fourth failure, at 10:32", "2026-11-19T10:47:00Z", 4)
}

// A job list Forgejo fails to answer forgets no count: the jobs of a
// repository whose list was not read keep theirs.
func TestCISpawnerKeepsThePullCountsOfARepositoryItCouldNotList(t *testing.T) {
	r := newPullRig(t, 64)
	r.failPull()
	r.failPull()
	r.failPull()
	if len(r.hub.registered) != 3 {
		t.Fatalf("registered %v: want three pods and none after the third failure", r.hub.registered)
	}
	r.hub.mu.Lock()
	r.hub.failJobs = true
	r.hub.mu.Unlock()
	r.poll(time.Minute)
	r.hub.mu.Lock()
	r.hub.failJobs = false
	r.hub.mu.Unlock()
	r.poll(time.Minute)
	if len(r.hub.registered) != 3 {
		t.Fatalf("registered %v: a failed job list bought the job a new pod", r.hub.registered)
	}
	// a job Forgejo no longer lists is forgotten
	r.hub.mu.Lock()
	r.hub.jobs = nil
	r.hub.mu.Unlock()
	r.poll(time.Minute)
	if len(r.spawner.pullFails) != 0 {
		t.Fatalf("pull counts = %v, want none for a job no longer listed", r.spawner.pullFails)
	}
}

// A smoke job's runner is under the same bound as any other: three pods
// that cannot pull, then one more pod every ciPullRetry, never a pod at
// once after the third.
func TestCISpawnerRetriesSlowlyASmokeRunnerWhoseImageCannotBePulled(t *testing.T) {
	kube := newFakeKube()
	hub := &smokeHub{jobs: []CIJob{smokeJob(21, "waiting", "h-21", 0)}}
	spawner, _ := hub.spawner(t, kube)
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	spawner.now = func() time.Time { return now }
	ctx := context.Background()
	const ns = "factory-agents-ci-21"
	spawned := func() int64 {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.next - 100
	}
	failPull := func() {
		t.Helper()
		kube.mu.Lock()
		p := kube.pods[ns+"/"+ciPodName]
		if p == nil {
			kube.mu.Unlock()
			t.Fatalf("the smoke job has no pod at %s", now.Format("15:04"))
		}
		p.phase, p.wait = "Pending", PodWait{Reason: "ImagePullBackOff", Message: pullDenied}
		kube.mu.Unlock()
		spawner.poll(ctx)
		now = now.Add(4 * time.Minute)
		spawner.poll(ctx)
	}
	spawner.poll(ctx)
	failPull() // 10:04
	failPull() // 10:08
	if spawned() != 3 {
		t.Fatalf("%d pods, want the smoke job spawned three times", spawned())
	}
	logs := captureLog(t)
	failPull() // 10:12: the third failure
	line := "ci spawner: job 21 (demo-smoke) stays queued: its runner pod could not pull its image (ImagePullBackOff: " + pullDenied + "): the next try comes at 2026-11-19T10:27:00Z"
	if _, ok := kube.namespaces[ns]; ok || spawned() != 3 || !strings.Contains(logs.String(), line) {
		t.Fatalf("after the third failure: namespace %v, %d pods, log %q; want no fourth pod and %q", kube.namespaces[ns], spawned(), logs.String(), line)
	}
	spawner.poll(ctx)
	if spawned() != 3 || strings.Count(logs.String(), line) != 2 {
		t.Fatalf("at the next poll: %d pods, log %q; want no pod and the line once per poll", spawned(), logs.String())
	}
	now = now.Add(14 * time.Minute) // 10:26
	spawner.poll(ctx)
	if spawned() != 3 {
		t.Fatalf("%d pods at 10:26, want no pod before the slow retry", spawned())
	}
	now = now.Add(2 * time.Minute) // 10:28
	spawner.poll(ctx)
	if spawned() != 4 {
		t.Fatalf("%d pods at 10:28, want one more", spawned())
	}
	failPull() // 10:32: the fourth failure waits again
	if _, ok := kube.namespaces[ns]; ok || spawned() != 4 {
		t.Fatalf("after the fourth failure: namespace %v, %d pods; want no fifth pod", kube.namespaces[ns], spawned())
	}
}

// A smoke job list Forgejo fails to answer forgets no count: a smoke job held
// after its tries stays held through that poll and the next.
func TestCISpawnerKeepsThePullCountsOfASmokeRepositoryItCouldNotList(t *testing.T) {
	kube := newFakeKube()
	hub := &smokeHub{jobs: []CIJob{smokeJob(21, "waiting", "h-21", 0)}}
	spawner, _ := hub.spawner(t, kube)
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	spawner.now = func() time.Time { return now }
	ctx := context.Background()
	spawner.pullFails[21] = pullFail{tries: ciPullTries, at: now, why: "ErrImagePull: " + pullDenied, repo: "demo/demo"}
	hub.set(func(h *smokeHub) { h.failList = "demo-smoke" })
	spawner.poll(ctx)
	if got := spawner.pullFails[21]; got.tries != ciPullTries {
		t.Fatalf("pull counts = %v after a failed smoke list, want the job's %d tries kept", spawner.pullFails, ciPullTries)
	}
	hub.set(func(h *smokeHub) { h.failList = "" })
	now = now.Add(time.Minute)
	spawner.poll(ctx)
	hub.mu.Lock()
	spawned := hub.next - 100
	hub.mu.Unlock()
	if spawned != 0 {
		t.Fatalf("%d pods: the job held after its tries got a pod once its list was read again", spawned)
	}
}

// pending sets the runner pod of namespace ns Pending, its scheduling
// decided at since: refused with reason and message, or placed when reason
// is "".
func pending(t *testing.T, kube *fakeKube, ns string, since time.Time, reason, message string) {
	t.Helper()
	kube.mu.Lock()
	defer kube.mu.Unlock()
	p := kube.pods[ns+"/"+ciPodName]
	if p == nil {
		t.Fatalf("no runner pod in %s", ns)
	}
	c := PodCondition{Type: "PodScheduled", Status: "True", Since: since}
	if reason != "" {
		c.Status, c.Reason, c.Message = "False", reason, message
	}
	p.phase, p.conditions = "Pending", []PodCondition{c}
}

// A runner pod that stays Pending for ciStartWait from the decision on its
// scheduling hands the cause it waits on to the raise: a claim of its
// namespace that is not bound, with the claim's newest event, else the
// scheduler's refusal with the pod's newest event. Each cause is one hold,
// its pods one line each, from the first pod's wait plus ciStartWait. A pod
// Pending for less hands nothing. Each poll says whether a runner pod runs
// or no job waits for one, and a poll that could not read a pod hands
// nothing over.
func TestCISpawnerRaisesWhatItsRunnerPodsWaitOn(t *testing.T) {
	ctx := context.Background()
	kube := newFakeKube()
	hub := &ciHub{jobs: []CIJob{{ID: 71, RunsOn: []string{"pr-untrusted"}, Status: "waiting"},
		{ID: 72, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}, {ID: 73, RunsOn: []string{"pr-untrusted"}, Status: "waiting"}}}
	s := newTestCISpawner(t, kube, hub)
	now := time.Date(2026, 11, 26, 4, 14, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	type raise struct {
		holds   []RunnerHold
		started bool
	}
	var raised []raise
	s.RaiseStarts(func(_ context.Context, holds []RunnerHold, started bool, at time.Time) error {
		if !at.Equal(now) {
			t.Errorf("raised at %v, want the poll's %v", at, now)
		}
		raised = append(raised, raise{holds, started})
		return nil
	})
	poll := func(after time.Duration) raise {
		t.Helper()
		now = now.Add(after)
		n := len(raised)
		s.poll(ctx)
		if len(raised) != n+1 {
			t.Fatalf("at %v the poll raised %d times, want once", now, len(raised)-n)
		}
		return raised[n]
	}
	if got := poll(0); len(got.holds) != 0 || got.started {
		t.Fatalf("the poll that spawns: %+v, want no hold and no runner pod running", got)
	}
	refused := "the shared path needs its switch"
	pending(t, kube, "factory-agents-ci-71", now, "SchedulerError", `running PreBind plugin "VolumeBinding": binding volumes: provisioning failed for PVC "cache-ci-demo"`)
	pending(t, kube, "factory-agents-ci-72", now.Add(30*time.Second), "Unschedulable", "0/3 nodes are available: 3 Insufficient cpu.")
	pending(t, kube, "factory-agents-ci-73", now.Add(time.Minute), "SchedulerError", `running PreBind plugin "VolumeBinding": binding volumes: provisioning failed for PVC "cache-ci-demo"`)
	kube.claims = map[string][]VolumeClaim{
		"factory-agents-ci-71": {{Name: "cache-ci-demo", Phase: "Pending", Event: "ProvisioningFailed: " + refused}},
		"factory-agents-ci-72": {{Name: "cache-ci-demo", Phase: "Bound"}},
		"factory-agents-ci-73": {{Name: "cache-ci-demo", Phase: "Pending", Event: "ProvisioningFailed: " + refused}},
	}
	kube.events = map[string]string{"factory-agents-ci-72/" + ciPodName: "FailedScheduling: 0/3 nodes are available: 3 Insufficient cpu."}
	if got := poll(5 * time.Minute); len(got.holds) != 0 || got.started {
		t.Fatalf("5 minutes Pending: %+v, want no hold yet", got)
	}
	claimLine := func(job int) string {
		return fmt.Sprintf("the volume claim cache-ci-demo in factory-agents-ci-%d is Pending: ProvisioningFailed: %s", job, refused)
	}
	claim := RunnerHold{Key: "claim", Words: "a volume claim is not bound", At: time.Date(2026, 11, 26, 4, 24, 0, 0, time.UTC), Lines: []string{claimLine(71)}}
	if got := poll(5 * time.Minute); !reflect.DeepEqual(got, raise{[]RunnerHold{claim}, false}) {
		t.Fatalf("at 04:24: %+v, want %+v", got, claim)
	}
	claim.Lines = append(claim.Lines, claimLine(73))
	node := RunnerHold{Key: "unscheduled", Words: "no node takes them", At: time.Date(2026, 11, 26, 4, 24, 30, 0, time.UTC),
		Lines: []string{"the runner pod in factory-agents-ci-72 waits: Unschedulable: 0/3 nodes are available: 3 Insufficient cpu.; " +
			"its newest event: FailedScheduling: 0/3 nodes are available: 3 Insufficient cpu."}}
	if got := poll(time.Minute); !reflect.DeepEqual(got, raise{[]RunnerHold{claim, node}, false}) {
		t.Fatalf("at 04:25: %+v, want %+v", got, []RunnerHold{claim, node})
	}
	kube.mu.Lock()
	kube.pods["factory-agents-ci-72/"+ciPodName].phase = "Running"
	kube.mu.Unlock()
	if got := poll(time.Minute); !reflect.DeepEqual(got, raise{[]RunnerHold{claim}, true}) {
		t.Fatalf("job 72's pod runs: %+v, want the claim alone, and a runner pod running", got)
	}
	kube.statusErr = map[string]error{"factory-agents-ci-71/" + ciPodName: errors.New("the API server is gone")}
	n := len(raised)
	s.poll(ctx)
	if len(raised) != n {
		t.Fatalf("a poll that could not read a pod raised %+v, want nothing", raised[n:])
	}
}

// A job whose runner pods failed their pull ciPullTries times is a cause of
// its own while it waits: its line names the job, the tries and the last
// pull's reason, from the poll that gave up. Once Forgejo lists the job as
// no longer waiting, it holds nothing, and no job waits.
func TestCISpawnerRaisesAPullItGaveUpOn(t *testing.T) {
	r := newPullRig(t, 63)
	var holds []RunnerHold
	var started bool
	r.spawner.RaiseStarts(func(_ context.Context, h []RunnerHold, s bool, _ time.Time) error {
		holds, started = h, s
		return nil
	})
	r.failPull() // torn down at 10:04, spawned again
	r.failPull() // torn down at 10:08, spawned again
	if len(holds) != 0 || started {
		t.Fatalf("after two failed pulls: holds %+v, started %v; want none, none", holds, started)
	}
	r.failPull() // torn down at 10:12, held
	want := []RunnerHold{{Key: "pull", Words: "their image cannot be pulled", At: time.Date(2026, 11, 19, 10, 12, 0, 0, time.UTC),
		Lines: []string{"job 63: 3 runner pods could not pull their image, the last with ErrImagePull: " + pullDenied}}}
	if !reflect.DeepEqual(holds, want) || started {
		t.Fatalf("the spawner gave up: holds %+v, started %v; want %+v, false", holds, started, want)
	}
	r.hub.mu.Lock()
	r.hub.jobs[0].Status = "success"
	r.hub.mu.Unlock()
	r.poll(time.Minute)
	if len(holds) != 0 || !started {
		t.Fatalf("the job no longer waits: holds %+v, started %v; want none, true", holds, started)
	}
}
