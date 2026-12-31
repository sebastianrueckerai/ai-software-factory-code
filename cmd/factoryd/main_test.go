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
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloudtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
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

// A first argument that names no command starts no second factoryd.
func TestOnlyAFlagOrNothingServes(t *testing.T) {
	for _, args := range [][]string{nil, {"-addr", ":1"}, {"--version"}} {
		if c, err := command(args); c != nil || err != nil {
			t.Errorf("%q: a command %v, %v; want factoryd to serve", args, c != nil, err)
		}
	}
	if c, err := command([]string{"config", "check", "factory"}); c == nil || err != nil {
		t.Errorf("config: a command %v, %v", c != nil, err)
	}
	for _, name := range []string{"static-login", "", "serve"} {
		c, err := command([]string{name})
		if c != nil || err == nil {
			t.Fatalf("%q: a command %v, %v; want an error", name, c != nil, err)
		}
		if got := err.Error(); strings.Contains(got, "\n") || !strings.Contains(got, "config, export-context, ") {
			t.Errorf("%q: %q, want one line that names the commands", name, got)
		}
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

// shutdownRecorder is the mock worker, rungs and work lock of the
// shutdown test: it records every operation in call order.
type shutdownRecorder struct {
	mu  sync.Mutex
	ops []string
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

func (r *shutdownRecorder) Stop() { r.record("workerStop") }

func (r *shutdownRecorder) End(time.Duration) { r.record("workEnded") }

func (r *shutdownRecorder) Release() error { r.record("workLockReleased"); return nil }

func (r *shutdownRecorder) StopRungs(time.Duration) { r.record("rungsStopped") }

// On shutdown the CI spawner's context goes first, then the temporal worker stops, then the
// admitted work ends, then the rung conversations end, then the work lock goes to the next factoryd, and only then do the servers shut
// down. No build machine is touched: a job's runner pod outlives the stop.
func TestShutdownStopsTheSpawnerFirstAndLeavesTheBuildMachines(t *testing.T) {
	rec := &shutdownRecorder{}
	ctx, cancel := context.WithCancel(context.Background())
	// the mock CI spawner: it notices its run context ended, returns from
	// its loop and lets spawning go; only then does the worker stop.
	var spawning sync.Mutex
	spawning.Lock()
	go func() {
		defer spawning.Unlock()
		<-ctx.Done()
		rec.record("ciSpawnerNoticed")
		rec.record("ciSpawnerStopped")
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
		runShutdown(ctx, &spawning, rec, rec, rec, rec, consoleServer, server)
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
	want := []string{"ciSpawnerNoticed", "ciSpawnerStopped", "workerStop", "workEnded", "rungsStopped", "workLockReleased"}
	if got := rec.Ops(); !slices.Equal(got, want) {
		t.Fatalf("ops = %v; want %v", got, want)
	}
}

type releaseFunc func() error

func (f releaseFunc) Release() error { return f() }

// A chat turn runs on past its request. At the SIGTERM it has ended, and no
// request is admitted, before the next factoryd gets the work lock and sends
// the turn's wake again; a start of the work that comes late does nothing.
func TestShutdownEndsTheTurnsBeforeTheLockGoes(t *testing.T) {
	work := &metrics.WorkStarts{}
	work.Open()
	req, end, _ := work.Admit(t.Context())
	turn := metrics.Detached(req)
	end()
	ctx, sigterm := context.WithCancel(t.Context())
	sigterm()
	released := false
	lock := releaseFunc(func() error {
		released = true
		work.Open()
		if _, _, ok := work.Admit(t.Context()); ok || turn.Err() == nil || work.Context(t.Context()).Err() != nil || metrics.Detached(work.Context(t.Context())).Err() == nil {
			t.Errorf("at the lock's release: a request is admitted %v, the turn's end %v; want none admitted and the turn ended", ok, turn.Err())
		}
		return nil
	})
	rec := &shutdownRecorder{}
	runShutdown(ctx, &sync.Mutex{}, rec, work, rec, lock, &http.Server{}, &http.Server{}) // #nosec G112 -- neither serves
	if !released {
		t.Fatal("the work lock was not released")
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

// fakeWorker is one Temporal worker that a restartWorker built.
type fakeWorker struct {
	worker.Worker
	rec  *shutdownRecorder
	name string
	err  error
	stop chan struct{}
}

func (f *fakeWorker) Start() error { f.rec.record(f.name + " starts"); return f.err }

func (f *fakeWorker) Stop() {
	f.rec.record(f.name + " stops")
	if f.stop != nil {
		<-f.stop
	}
}

// Each start builds a worker, since the SDK starts none twice; one that
// failed to start is built anew. A stop waits for the stop a pause began,
// and once factoryd is stopping no start does anything.
func TestTheTemporalWorkerIsBuiltAnewAtEachStart(t *testing.T) {
	rec := &shutdownRecorder{}
	ctx, sigterm := context.WithCancel(context.Background())
	drained := make(chan struct{})
	built := []*fakeWorker{{rec: rec, name: "w1"}, {rec: rec, name: "w2", err: errors.New("temporal is away")}, {rec: rec, name: "w3", stop: drained}}
	r := &restartWorker{ctx: ctx, build: func() worker.Worker {
		w := built[0]
		built = built[1:]
		return w
	}}
	r.Stop() // before any start
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	r.Stop()
	if err := r.Start(); err == nil {
		t.Fatal("a worker that cannot start = nil error")
	}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	paused, stopped := make(chan struct{}), make(chan struct{})
	go func() { r.Stop(); close(paused) }()
	for !slices.Contains(rec.Ops(), "w3 stops") {
		runtime.Gosched()
	}
	sigterm()
	go func() { r.Stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("the shutdown's stop returned while the pause's stop drained")
	default:
	}
	close(drained)
	<-paused
	<-stopped
	if err := r.Start(); err != nil || len(built) != 0 {
		t.Fatalf("a start after the SIGTERM = %v with %d workers left to build", err, len(built))
	}
	want := []string{"w1 starts", "w1 stops", "w2 starts", "w3 starts", "w3 stops", "w3 stops"}
	if got := rec.Ops(); !slices.Equal(got, want) {
		t.Fatalf("ops = %v, want %v", got, want)
	}
}
