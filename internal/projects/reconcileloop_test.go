package projects_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// runLoop runs the Registrar's loop with the version and returns its stop.
func (r *clusterRig) runLoop(t *testing.T, version func() int64, every time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.reg.ReconcileLoop(ctx, version, 5*time.Millisecond, every)
	}()
	t.Cleanup(func() { cancel(); <-done })
}

const clusterQuotaPath = "/api/v1/namespaces/demo-prod/resourcequotas/project"

const clusterQuotaByHand = `{"apiVersion":"v1","kind":"ResourceQuota","metadata":{"name":"project","namespace":"demo-prod","labels":{"factory/project":"demo-app"}},"spec":{"hard":{"requests.cpu":"64"}}}`

// The loop reconciles at its start, so a hand edit of the cluster is set
// back; within the interval after it, and at a new policy version at once.
func TestReconcileLoopSetsBackAHandEdit(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	r.register(t)
	want := r.specJSON(t, clusterQuotaPath)

	r.kube.Put(clusterQuotaPath, clusterQuotaByHand)
	var mu sync.Mutex
	version, reads := int64(1), 0
	get := func() int64 { mu.Lock(); defer mu.Unlock(); reads++; return version }
	readsSoFar := func() int { mu.Lock(); defer mu.Unlock(); return reads }
	r.runLoop(t, get, time.Hour)
	clusterEventually(t, "the quota set back at the loop's start", func() bool { return r.specJSON(t, clusterQuotaPath) == want })

	// the interval is an hour: only a new version reconciles again. The
	// loop reads the version once per pass, so a second read after the
	// edit means a whole pass ran past it.
	r.kube.Put(clusterQuotaPath, clusterQuotaByHand)
	after := readsSoFar()
	clusterEventually(t, "a whole pass after the edit", func() bool { return readsSoFar() >= after+2 })
	if got := r.specJSON(t, clusterQuotaPath); got == want {
		t.Fatalf("the loop reconciled again within its interval and without a new version")
	}
	mu.Lock()
	version = 2
	mu.Unlock()
	clusterEventually(t, "the quota set back at version 2", func() bool { return r.specJSON(t, clusterQuotaPath) == want })
}

// A short interval sets a hand edit back with no new version.
func TestReconcileLoopSetsBackEveryInterval(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	r.register(t)
	want := r.specJSON(t, clusterQuotaPath)
	r.runLoop(t, func() int64 { return 1 }, 20*time.Millisecond)
	clusterEventually(t, "the loop's first pass", func() bool {
		return strings.Contains(clusterLogs.String(), "project demo-app: demo-prod resourcequota: no change")
	})
	r.kube.Put(clusterQuotaPath, clusterQuotaByHand)
	clusterEventually(t, "the quota set back by the interval", func() bool { return r.specJSON(t, clusterQuotaPath) == want })
}

// Each poll hands every ready factory project, and only those, to
// FluxAlerts: not a seed project or a row whose file is gone, nor demo-app
// while its repository has no main and registration waits for the first push.
func TestPollRaisesTheFluxAlertsOfReadyFactoryProjects(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	r.register(t)
	ctx := t.Context()
	if clusterProject(t, r).ReadyAt.IsZero() != true {
		t.Fatal("demo-app is ready before its first push")
	}
	if _, err := r.store.EnsureProjectRows(ctx, []string{"ai-software-factory-code", "gone"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ai-software-factory-code", "gone"} {
		if err := r.store.SetProjectReady(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	counts := map[string]int{}
	r.reg.FluxAlerts = func(_ context.Context, p factoryd.Project, _ time.Time) {
		mu.Lock()
		counts[p.Name]++
		mu.Unlock()
	}
	r.runLoop(t, func() int64 { return 1 }, time.Hour)
	clusterEventually(t, "two polls", func() bool { mu.Lock(); defer mu.Unlock(); return counts["linkshort"] >= 2 })
	mu.Lock()
	if len(counts) != 1 || counts["linkshort"] < 2 {
		t.Errorf("FluxAlerts on %v, want linkshort alone (demo-app waits for its first push, the code project is a seed, gone has no file)", counts)
	}
	mu.Unlock()
	r.forge.Commit("demo-app/demo-app", "main", "first", map[string]string{"README.md": "demo\n"})
	if err := r.reg.MainPushed(ctx, "demo-app/demo-app"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	clear(counts)
	mu.Unlock()
	clusterEventually(t, "demo-app's alerts", func() bool { mu.Lock(); defer mu.Unlock(); return counts["demo-app"] >= 2 && counts["linkshort"] >= 2 })
	mu.Lock()
	if len(counts) != 2 {
		t.Errorf("FluxAlerts on %v, want demo-app and linkshort", counts)
	}
	mu.Unlock()
}

// A seed project's reconcile keeps the labels and the bot's fork, reads the
// webhook and each namespace's project label, and reports them. It creates
// nothing else, in Forgejo or the cluster.
func TestSeedProjectIsReadAndReported(t *testing.T) {
	r := newCluster(t, "cluster", clusterDemoFile("", ""))
	const repo = "sf/ai-software-factory-code"
	r.forge.AddRepo(repo, map[string]string{"README.md": "code\n"})
	r.forge.Grant(repo, r.forge.BotUser, "write")
	r.forge.AddToken("registrar-tok", "sebastian")
	r.forge.AddUser("plain", "plain-pw")
	r.forge.AddToken("config-tok", "plain")
	r.forge.Grant(repo, "plain", "read")
	r.reg.Forgejo.Seeded = map[string]string{policy.SecretCIRegistrar: "registrar-tok", policy.SecretMerge: "registrar-tok", policy.SecretConfig: "config-tok"}
	if _, err := r.store.EnsureProjectRows(t.Context(), []string{"ai-software-factory-code"}); err != nil {
		t.Fatal(err)
	}
	p, _, err := r.store.Project(t.Context(), "ai-software-factory-code")
	if err != nil {
		t.Fatal(err)
	}

	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatalf("Reconcile: %v\n%s", err, clusterLogs.String())
	}
	clusterContains(t, "log", clusterLogs.String(),
		"project ai-software-factory-code: labels: created agent, backlog,",
		"project ai-software-factory-code: fork factory-agent/ai-software-factory-code: ready\n",
		"project ai-software-factory-code: webhook: missing: the seed makes it, factoryd never does\n",
		"project ai-software-factory-code: namespace factory labels factory/project, factory/objects: missing: no namespace factory; the infra repository makes it\n")
	for _, w := range r.forge.Calls() {
		if !strings.HasSuffix(w, " basic factory-agent") || !strings.Contains(w, "/labels") && !strings.Contains(w, "/forks") && !strings.Contains(w, "/repos/factory-agent/") {
			t.Errorf("a seed project's reconcile wrote %s", w)
		}
	}
	for _, q := range r.kube.Requests() {
		if q.Method != http.MethodGet {
			t.Errorf("a seed project's reconcile wrote %s %s to the cluster", q.Method, q.Path)
		}
	}

	// the seed made the hook and the namespace: present, nothing written
	hook, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, r.forge.URL+"/api/v1/repos/"+repo+"/hooks",
		strings.NewReader(`{"type":"forgejo","active":true,"events":["push"],"config":{"url":"`+r.reg.WebhookURL+`","content_type":"json"}}`))
	hook.Header.Set("Authorization", "token registrar-tok")
	hook.Header.Set("Content-Type", "application/json")
	if resp, err := http.DefaultClient.Do(hook); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("making the hook: %v %v", resp, err)
	}
	r.kube.Put("/api/v1/namespaces/factory", `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"factory","labels":{"factory/project":"ai-software-factory-code","factory/objects":"seed"}}}`)
	r.forge.Reset()
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "second log", clusterLogs.String(), "project ai-software-factory-code: webhook: present\n", "project ai-software-factory-code: labels: no change\n",
		"project ai-software-factory-code: namespace factory labels factory/project, factory/objects: present\n")
	if c := r.forge.Calls(); len(c) != 0 {
		t.Errorf("the second run wrote %v", c)
	}

	// a namespace of another project and one without the seed mark
	r.kube.Put("/api/v1/namespaces/factory", `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"factory","labels":{"factory/project":"other","factory/objects":"seed"}}}`)
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "wrong label log", clusterLogs.String(),
		`namespace factory labels factory/project, factory/objects: wrong: "other", "seed", want "ai-software-factory-code", "seed"; the infra repository sets them`+"\n")

	// a read token without admin cannot see the hooks: one line, no error
	p.Tokens = policy.SeedTokens{Read: policy.SecretConfig, Actions: policy.SecretConfig, Merge: policy.SecretMerge}
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "unreadable hooks log", clusterLogs.String(), "project ai-software-factory-code: webhook: not checkable, no admin credential on "+repo+"\n")

	// a namespace the infra repository made without the labels
	r.kube.Put("/api/v1/namespaces/factory", `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"factory"}}`)
	clusterLogs.Reset()
	if err := r.reg.Reconcile(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	clusterContains(t, "unlabelled namespace log", clusterLogs.String(),
		"project ai-software-factory-code: namespace factory labels factory/project, factory/objects: missing: the infra repository sets them\n")

	// a read token Forgejo no longer knows is an error, not a report
	r.reg.Forgejo.Seeded["FACTORY_GONE_TOKEN"] = "gone-tok"
	p.Tokens.Read = "FACTORY_GONE_TOKEN"
	err = r.reg.Reconcile(t.Context(), p)
	if err == nil || !strings.Contains(err.Error(), "cannot read the hooks with FACTORY_GONE_TOKEN") {
		t.Fatalf("Reconcile with a dead read token = %v, want the hooks it cannot read", err)
	}
}
