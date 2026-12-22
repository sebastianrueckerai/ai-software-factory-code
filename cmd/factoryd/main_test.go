package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloudtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	tlog "go.temporal.io/sdk/log"
)

// A factoryd that waits for the previous one is ready and says its work
// waits; it names no pass, and refuses every other request with the state.
func TestHeldFactorydAnswersHealthAndRefusesTheRest(t *testing.T) {
	starts := &metrics.WorkStarts{}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("served")) })
	h := answersHeld(starts, next)
	ready := readyz(func(context.Context) error { return nil }, starts, func(time.Time) map[string]time.Duration {
		return map[string]time.Duration{"heal": 3 * time.Second}
	})
	rec := httptest.NewRecorder()
	ready(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if want := "ok\nwork_waiting 1\n"; rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("held readyz = %d %q, want 200 %q", rec.Code, rec.Body.String(), want)
	}
	for _, path := range []string{"/readyz", "/versionz"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Body.String() != "served" {
			t.Fatalf("held %s = %d %q, want it passed on", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{"/tasks", "/webhooks/forgejo", "/internal/delegations", "/"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" ||
			!strings.Contains(rec.Body.String(), "waiting for the previous factoryd") {
			t.Fatalf("held POST %s = %d %q retry-after %q, want 503 naming the wait and Retry-After 5", path, rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
		}
	}
	starts.Open()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/tasks", nil))
	if rec.Body.String() != "served" {
		t.Fatalf("opened POST /tasks = %d %q, want it passed on", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	ready(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if want := "ok\npass_heal_age_s 3\n"; rec.Body.String() != want {
		t.Fatalf("opened readyz = %q, want %q", rec.Body.String(), want)
	}
}

// The boot retries a failed store open instead of exiting, since a node churn hangs the dial and an
// exit restart-looped factoryd. It retries every 5s until the boot's wait has passed, then the last
// error answers.
func TestBootStoreRetriesUntilDeadline(t *testing.T) {
	tries := 0
	open := func(context.Context, string) (*factoryd.PGStore, error) {
		tries++
		return nil, errors.New("dial tcp: connect: connection refused")
	}
	now := time.Unix(0, 0)
	bootBy := now.Add(bootWait)
	advance := make(map[int]time.Duration)
	sleep := func(d time.Duration) {
		advance[tries] = d
		now = now.Add(d)
	}
	if _, err := bootStore(t.Context(), "dsn", open, sleep, func() time.Time { return now }, bootBy); err == nil {
		t.Fatal("bootStore with a store that never opens = nil error, want the last open error")
	}
	if tries != 121 { // the first try, then a retry every 5s across the 10-minute wait
		t.Fatalf("open tried %d times, want 121: the first try, then one retry every 5s until the wait had passed", tries)
	}
	if advance[1] != 5*time.Second {
		t.Fatalf("retry slept %v, want 5s", advance[1])
	}

	tries = 0
	openOK := func(context.Context, string) (*factoryd.PGStore, error) {
		tries++
		if tries < 3 {
			return nil, errors.New("dial tcp: connect: connection refused")
		}
		return &factoryd.PGStore{}, nil
	}
	now = time.Unix(0, 0)
	if s, err := bootStore(t.Context(), "dsn", openOK, sleep, func() time.Time { return now }, bootBy); err != nil || s == nil {
		t.Fatalf("bootStore with a store that opens on the third try = %v, %v, want a store and no error", s, err)
	}
	if tries != 3 {
		t.Fatalf("open tried %d times, want 3", tries)
	}
}

// A boot step that reads the cluster retries its transient failure instead
// of exiting, since a node churn takes a dependency down for minutes and an
// exit restart-looped factoryd. It retries every 5s until the boot's wait
// has passed, then the last error answers.
func TestBootRetryUntilDeadline(t *testing.T) {
	tries := 0
	now := time.Unix(0, 0)
	bootBy := now.Add(bootWait)
	sleeps := 0
	err := bootRetry("config boot", func() error {
		tries++
		return errors.New("read current policy: connection refused")
	}, func(time.Duration) { sleeps++; now = now.Add(5 * time.Second) }, func() time.Time { return now }, bootBy)
	if err == nil {
		t.Fatal("bootRetry with a step that never succeeds = nil error, want the last error")
	}
	if tries != 121 { // the first try, then a retry every 5s across the 10-minute wait
		t.Fatalf("tried %d times, want 121: the first try, then one retry every 5s until the wait had passed", tries)
	}
	if sleeps != 120 {
		t.Fatalf("slept %d times, want 120", sleeps)
	}

	tries = 0
	if err := bootRetry("temporal client", func() error {
		tries++
		if tries < 3 {
			return errors.New("dial tcp: connect: connection refused")
		}
		return nil
	}, func(time.Duration) {}, func() time.Time { return time.Unix(0, 0) }, bootBy); err != nil {
		t.Fatalf("bootRetry with a step that succeeds on the third try = %v, want no error", err)
	}
	if tries != 3 {
		t.Fatalf("tried %d times, want 3", tries)
	}
}

// The boot's steps share one deadline, so the boot ends within its startup
// probe's budget however many steps wait: a step after one that spent the
// wait tries once instead of waiting as long again.
func TestBootStepsShareOneDeadline(t *testing.T) {
	now := time.Unix(0, 0)
	bootBy := now.Add(bootWait)
	down := func() error { return errors.New("connection refused") }
	if err := bootRetry("open task store", down, func(d time.Duration) { now = now.Add(d) }, func() time.Time { return now }, bootBy); err == nil || !now.Equal(bootBy) {
		t.Fatalf("a step that never succeeds = %v at %s, want its error once the wait to %s was spent", err, now, bootBy)
	}
	tries := 0
	if err := bootRetry("temporal client", func() error { tries++; return down() }, func(time.Duration) {}, func() time.Time { return now }, bootBy); err == nil || tries != 1 {
		t.Fatalf("a step after the wait was spent = %v in %d tries, want its error at one try", err, tries)
	}
}

func TestRequireBearer(t *testing.T) {
	h := requireBearer("s3cret", func(w http.ResponseWriter, r *http.Request) {})
	for header, want := range map[string]int{
		"":               http.StatusUnauthorized,
		"s3cret":         http.StatusUnauthorized,
		"Bearer wrong":   http.StatusUnauthorized,
		"Bearer s3cret2": http.StatusUnauthorized,
		"Bearer s3cre":   http.StatusUnauthorized,
		"Basic s3cret":   http.StatusUnauthorized,
		"Bearer s3cret":  http.StatusOK,
	} {
		req := httptest.NewRequest(http.MethodPost, "/tasks", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Authorization %q: status %d, want %d", header, rec.Code, want)
		}
	}
}

type projectRows []kernel.Project

func (p projectRows) Projects(context.Context) ([]kernel.Project, error) { return p, nil }

// The console's writer lists cover every project agents work on and the factory's own code project.
// A project whose writers cannot be read keeps its last list for a while, then is left out, and one
// never read is left out at once. The own project's failure fails the lists.
func TestConsoleWriters(t *testing.T) {
	coder := func(name, repo string, ns ...string) kernel.Project {
		return kernel.Project{Name: name, Repository: repo, Objects: policy.ObjectsSeed, Agents: policy.AgentsCoder, File: true, Namespaces: ns}
	}
	rows := projectRows{coder("code", "sf/code", "factory"), coder("demo", "demo/demo"), coder("broken", "x/broken"),
		{Name: "infra", Repository: "sf/infra", Objects: policy.ObjectsSeed, Agents: policy.AgentsNone, File: true}}
	failing := map[string]bool{"x/broken": true}
	writersOf := func(_ context.Context, p kernel.Project) ([]string, error) {
		if failing[p.Repository] {
			return nil, errors.New("forgejo: 502")
		}
		return []string{"w-" + p.Name}, nil
	}
	at := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	lists := consoleWriters(rows, writersOf, "factory", now)
	want := func(when string, wantLists map[string][]string) {
		t.Helper()
		own, got, err := lists(context.Background())
		if err != nil || own != "sf/code" || !reflect.DeepEqual(got, wantLists) {
			t.Fatalf("%s: lists = %q, %v, %v; want %v", when, own, got, err, wantLists)
		}
	}
	want("x/broken never read", map[string][]string{"sf/code": {"w-code"}, "demo/demo": {"w-demo"}})
	failing = map[string]bool{"demo/demo": true}
	at = at.Add(4 * time.Minute)
	want("demo failing 4 minutes after its last list", map[string][]string{"sf/code": {"w-code"}, "demo/demo": {"w-demo"}, "x/broken": {"w-broken"}})
	at = at.Add(2 * time.Minute)
	want("demo failing 6 minutes after its last list", map[string][]string{"sf/code": {"w-code"}, "x/broken": {"w-broken"}})
	failing = map[string]bool{"sf/code": true}
	if _, _, err := lists(context.Background()); err == nil {
		t.Fatal("the own project's writers failed, the lists did not")
	}
	if _, _, err := consoleWriters(rows, writersOf, "elsewhere", now)(context.Background()); err == nil {
		t.Fatal("no project lists the namespace, the lists did not fail")
	}
}

// shutdownRecorder is the mock CI sweep provider and worker of the
// shutdown test: it records every operation in call order, with the
// context each ran under.
type shutdownRecorder struct {
	mu          sync.Mutex
	ops         []string
	listCtx     context.Context
	listTimeout time.Duration
	deleteCtx   context.Context
	deleteErr   string
	sweepCalls  int
}

func (r *shutdownRecorder) record(op string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, op)
}

func (r *shutdownRecorder) Ops() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ops)
}

func (r *shutdownRecorder) Servers(ctx context.Context, labelSelector string) ([]hcloud.Server, error) {
	dl, ok := ctx.Deadline()
	var left time.Duration
	if ok {
		left = time.Until(dl)
	}
	r.mu.Lock()
	r.listCtx = ctx
	r.listTimeout = left
	r.sweepCalls++
	r.mu.Unlock()
	r.record("ciSweepList:" + labelSelector)
	return []hcloud.Server{{ID: 7}}, nil
}

func (r *shutdownRecorder) DeleteServer(ctx context.Context, id int64) error {
	r.mu.Lock()
	r.deleteCtx = ctx
	errStr := ""
	if ctx.Err() != nil {
		errStr = ctx.Err().Error()
	}
	r.mu.Unlock()
	r.record("ciSweepDelete:" + strconv.FormatInt(id, 10))
	if errStr != "" {
		return errors.New(errStr)
	}
	return nil
}

func (r *shutdownRecorder) Stop() { r.record("workerStop") }

func (r *shutdownRecorder) Release() error { r.record("workLockReleased"); return nil }

func (r *shutdownRecorder) StopRungs(time.Duration) { r.record("rungsStopped") }

// On shutdown the CI spawner's context goes first, then the temporal worker stops, then
// SweepCIMachines deletes every labelled machine on a fresh context, then the rung conversations end,
// then the work lock goes to the next factoryd, and only then do the servers shut down.
func TestShutdownSweepsCIMachinesBeforeExit(t *testing.T) {
	rec := &shutdownRecorder{}
	ctx, cancel := context.WithCancel(context.Background())
	ciRunCtx, ciRunCancel := context.WithCancelCause(ctx)
	// the mock CI spawner: it notices its run context ended, returns from
	// its loop and closes spawnerDone; only then may the shutdown sweep.
	spawnerDone := make(chan struct{})
	go func() {
		<-ciRunCtx.Done()
		rec.record("ciSpawnerNoticed")
		rec.record("ciSpawnerStopped")
		close(spawnerDone)
	}()
	consoleServer := &http.Server{Addr: "127.0.0.1:0", Handler: http.NotFoundHandler()}
	server := &http.Server{Addr: "127.0.0.1:0", Handler: http.NotFoundHandler()}
	cons, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srvLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = consoleServer.Serve(cons) }()
	go func() { _ = server.Serve(srvLn) }()
	shutdownDone := make(chan struct{})
	go func() {
		runShutdown(ciRunCtx, ciRunCancel, spawnerDone, rec, rec, rec, rec, consoleServer, server)
		close(shutdownDone)
	}()
	select {
	case <-shutdownDone:
		t.Fatal("runShutdown returned before the process context ended")
	default:
	}
	cancel() // the SIGTERM
	select {
	case <-shutdownDone:
	case <-time.After(10 * time.Second):
		t.Fatal("runShutdown did not return")
	}
	want := []string{"ciSpawnerNoticed", "ciSpawnerStopped", "workerStop",
		"ciSweepList:" + chain.CISweepLabelSelector, "ciSweepDelete:7", "rungsStopped", "workLockReleased"}
	if got := rec.Ops(); !slices.Equal(got, want) {
		t.Fatalf("ops = %v; want %v", got, want)
	}
	if rec.sweepCalls != 1 {
		t.Fatalf("sweep list calls = %d; want 1", rec.sweepCalls)
	}
	if rec.listTimeout <= 0 || rec.listTimeout > 30*time.Second {
		t.Fatalf("the sweep's context timeout = %s; want a fresh one of at most 30 seconds", rec.listTimeout)
	}
	if rec.deleteCtx == nil {
		t.Fatal("the sweep never deleted the machine it listed")
	}
	if rec.deleteErr != "" {
		t.Fatalf("the sweep deleted on a dead context: %s", rec.deleteErr)
	}
}

// On local the build VMs' provider is the agent at CI_LOCAL_BUILD_MACHINES_URL
// with its own token, one VM at a time of type and location local, and the
// firewalls admit CI_LOCAL_BUILD_VM_SOURCES.
func TestLocalBuildMachinesAreTheAgentAtItsURL(t *testing.T) {
	agent := hcloudtest.New(t)
	t.Setenv("CI_LOCAL_BUILD_MACHINES_URL", agent.URL)
	t.Setenv("CI_LOCAL_BUILD_VM_SOURCES", "10.0.1.10,10.0.1.11,10.0.1.12")
	provider, sources, cfg := buildMachines("local", hcloud.New("the Hetzner CI project's token"),
		map[string]string{"CI_LOCAL_BUILD_MACHINES_TOKEN": hcloudtest.Token})
	if _, err := provider.Servers(t.Context(), "factory=ci"); err != nil {
		t.Fatalf("list the agent's servers: %v", err)
	}
	if calls := agent.Calls(); !slices.Equal(calls, []string{"GET /servers"}) {
		t.Errorf("the agent saw %q, want the one list", calls)
	}
	if sources != "10.0.1.10,10.0.1.11,10.0.1.12" || cfg.Max != 1 || cfg.ServerType != "local" || !slices.Equal(cfg.Locations, []string{"local"}) {
		t.Errorf("sources %q, config %+v: want the nodes' bridge addresses and one VM of type and location local", sources, cfg)
	}
}

// An activity a cancel ended logs at info, through a logger the SDK
// derived with its tags; one that failed stays an error.
func TestACanceledActivityLogsNoError(t *testing.T) {
	var out bytes.Buffer
	l := tlog.With(tlog.NewStructuredLogger(slog.New(cancelQuiet{slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo})})), "ActivityType", "RunPlan")
	l.Error("Activity error.", "Error", context.Canceled)
	l.Error("Activity error.", "Error", errors.New("the forge refused"))
	want := `level=INFO msg="Activity canceled." ActivityType=RunPlan Error="context canceled"` + "\n" +
		`level=ERROR msg="Activity error." ActivityType=RunPlan Error="the forge refused"` + "\n"
	if got := timeField.ReplaceAllString(out.String(), ""); got != want {
		t.Fatalf("log =\n%s\nwant\n%s", got, want)
	}
}

var timeField = regexp.MustCompile(`(?m)^time=\S+ `)
