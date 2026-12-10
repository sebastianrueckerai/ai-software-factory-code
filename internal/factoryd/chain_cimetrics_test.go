package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ciAPIHub serves actions/tasks and actions/runs page 1 from testdata
// files, later pages empty, and checks the registrar token.
type ciAPIHub struct {
	mu                  sync.Mutex
	tasksFile, runsFile string
	pages               []string // "tasks 1", "runs 1", ...
}

func (h *ciAPIHub) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "token registrar-tok" {
			t.Errorf("auth %q, want the registrar token", got)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		var file, kind string
		switch r.URL.Path {
		case "/api/v1/repos/sf/ai-software-factory-code/actions/tasks":
			file, kind = h.tasksFile, "tasks"
		case "/api/v1/repos/sf/ai-software-factory-code/actions/runs":
			file, kind = h.runsFile, "runs"
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		page := r.URL.Query().Get("page")
		h.pages = append(h.pages, kind+" "+page)
		if page != "1" || file == "" {
			w.Write([]byte(`{"workflow_runs":[],"total_count":0}`))
			return
		}
		body, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Error(err)
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (h *ciAPIHub) set(tasks, runs string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tasksFile, h.runsFile, h.pages = tasks, runs, nil
}

func TestCIRunsEmitsEachFinishedJobAndRunOnce(t *testing.T) {
	m, reader := testMetrics(t)
	hub := &ciAPIHub{tasksFile: "actions-tasks-boot.json", runsFile: "actions-runs-boot.json"}
	srv := hub.serve(t)
	c := &CIRuns{Forgejo: &Forgejo{BaseURL: srv.URL}, Owner: "sf", Repo: "ai-software-factory-code", Token: "registrar-tok", Metrics: m}
	ctx := context.Background()

	// boot: what already finished (tasks 100, 102, run 50) is history
	c.poll(ctx)
	if got := histograms(t, reader, "factory.ci.job.duration"); len(got) != 0 {
		t.Fatalf("boot emitted jobs %v", got)
	}
	if got := histograms(t, reader, "factory.ci.run.duration"); len(got) != 0 {
		t.Fatalf("boot emitted runs %v", got)
	}
	if !reflect.DeepEqual(hub.pages, []string{"tasks 1", "runs 1"}) {
		t.Fatalf("boot read %v, want only the newest pages", hub.pages)
	}

	hub.set("actions-tasks-2.json", "actions-runs-2.json")
	c.poll(ctx)
	hub.set("actions-tasks-3.json", "actions-runs-3.json")
	c.poll(ctx)
	c.poll(ctx)

	jobs := histograms(t, reader, "factory.ci.job.duration")
	want := map[string]histPoint{
		// 101: 10:00:00 to 10:04:18
		"event=pull_request,job=check,status=success": {1, 258},
		// 103: 10:04:20 to 10:05:13
		"event=pull_request,job=image-build,status=success": {1, 53},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Fatalf("job durations %v, want %v", jobs, want)
	}
	// run 51: created 09:59:58, stopped 10:05:13; run 52: created
	// 10:05:39, stopped 10:09:40; run 50 was history at boot
	runs := histograms(t, reader, "factory.ci.run.duration")
	if !reflect.DeepEqual(runs, map[string]histPoint{
		"event=pull_request,status=success": {1, 315},
		"event=push,status=failure":         {1, 241},
	}) {
		t.Fatalf("run durations %v", runs)
	}
}

// A run that finishes after a newer one is still emitted once.
func TestFreshEmitsOutOfOrderFinishesOnce(t *testing.T) {
	type item struct {
		id   int64
		done bool
	}
	id := func(i item) int64 { return i.id }
	done := func(i item) bool { return i.done }
	var f idFloor
	if got := fresh(&f, []item{{3, false}, {2, true}}, id, done); len(got) != 0 {
		t.Fatalf("boot gave %v", got)
	}
	if got := fresh(&f, []item{{4, true}, {3, false}, {2, true}}, id, done); !reflect.DeepEqual(got, []item{{4, true}}) {
		t.Fatalf("second read gave %v", got)
	}
	if f.floor != 2 {
		t.Fatalf("floor %d, want 2: below the open 3", f.floor)
	}
	if got := fresh(&f, []item{{4, true}, {3, true}}, id, done); !reflect.DeepEqual(got, []item{{3, true}}) {
		t.Fatalf("third read gave %v", got)
	}
	if f.floor != 4 || len(f.emitted) != 0 {
		t.Fatalf("floor %d emitted %v, want 4 and none", f.floor, f.emitted)
	}
}

type fakeCIRuns struct{ rows []fakeCIRunRow }

type fakeCIRunRow struct {
	repo, commit string
	pushed       time.Time
	ms           int64
}

func (f *fakeCIRuns) RecordCIRun(ctx context.Context, repository, commit string, pushedAt time.Time, durationMS int64) error {
	f.rows = append(f.rows, fakeCIRunRow{repository, commit, pushedAt, durationMS})
	return nil
}

// Each finished run appends one ci_runs row, pushed at its creation and lasting to its last job's
// finish. A run without a commit sha, or a re-run, records nothing.
func TestCIRunsRecordsFinishedRuns(t *testing.T) {
	m, _ := testMetrics(t)
	hub := &ciAPIHub{tasksFile: "actions-tasks-boot.json", runsFile: "actions-runs-boot.json"}
	srv := hub.serve(t)
	rec := &fakeCIRuns{}
	c := &CIRuns{Forgejo: &Forgejo{BaseURL: srv.URL}, Owner: "sf", Repo: "ai-software-factory-code", Token: "registrar-tok", Metrics: m, Runs: rec}
	ctx := context.Background()

	c.poll(ctx) // run 50 already finished at boot: history, no row
	if len(rec.rows) != 0 {
		t.Fatalf("boot recorded %v", rec.rows)
	}
	hub.set("actions-tasks-2.json", "actions-runs-2.json")
	c.poll(ctx) // run 51 finishes
	hub.set("actions-tasks-3.json", "actions-runs-3.json")
	c.poll(ctx) // run 52 finishes
	hub.set("actions-tasks-3.json", "actions-runs-empty.json")
	c.poll(ctx) // run 53 finishes with no commit sha
	c.poll(ctx)

	want := []fakeCIRunRow{
		{"sf/ai-software-factory-code", "c62cd2d1ad2dd06b8e73354a0ff07fde47321184", time.Date(2026, 9, 28, 9, 59, 58, 0, time.UTC), 315000},
		{"sf/ai-software-factory-code", "9f1e0c3a5b7d2e4f6a8c0b1d3e5f7a9c1b3d5e7f", time.Date(2026, 9, 28, 10, 5, 39, 0, time.UTC), 241000},
	}
	if !reflect.DeepEqual(rec.rows, want) {
		t.Fatalf("recorded %v, want %v", rec.rows, want)
	}
}

func readRunJobs(t *testing.T, file string) []CIJob {
	t.Helper()
	body, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var jobs []CIJob
	if err := json.Unmarshal(body, &jobs); err != nil {
		t.Fatal(err)
	}
	return jobs
}

func TestCIQueueMeasuresWaitingToPickedUp(t *testing.T) {
	m, reader := testMetrics(t)
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	q := NewCIQueue(m)
	q.now = func() time.Time { return now }
	for i, file := range []string{"runner-jobs-1.json", "runner-jobs-2.json", "runner-jobs-3.json", "runner-jobs-4.json"} {
		now = time.Date(2026, 9, 28, 10, 0, 10*i, 0, time.UTC)
		q.Observe(context.Background(), "pr-untrusted", readRunJobs(t, file))
	}
	// 8 left waiting at 10 s, 7 at 20 s; 9 vanished while waiting (cancelled)
	got := histograms(t, reader, "factory.ci.job.queue")
	want := map[string]histPoint{
		"job=job-env-audit,label=pr-untrusted": {1, 10},
		"job=check,label=pr-untrusted":         {1, 20},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("queue %v, want %v", got, want)
	}
	if s, ok := q.Seconds(207); !ok || s != 20 {
		t.Fatalf("task 207 queue %v %v", s, ok)
	}
	if s, ok := q.Seconds(208); !ok || s != 10 {
		t.Fatalf("task 208 queue %v %v", s, ok)
	}
	if _, ok := q.Seconds(209); ok {
		t.Fatal("an unknown task has no queue time")
	}
	if got := sums(t, reader, "factory.ci.job.queue.unmeasured"); len(got) != 0 {
		t.Fatalf("measured jobs counted unmeasured: %v", got)
	}
}

// A job already taken when first seen counts as unmeasured, once; at a
// label's first poll nothing counts.
func TestCIQueueCountsJobsTakenBeforeTheyWereSeen(t *testing.T) {
	m, reader := testMetrics(t)
	q := NewCIQueue(m)
	ctx := context.Background()
	q.Observe(ctx, "ubuntu-latest", []CIJob{{ID: 1, Name: "check", Status: "running", TaskID: 11}})
	for range 2 {
		q.Observe(ctx, "ubuntu-latest", []CIJob{{ID: 1, Name: "check", Status: "running", TaskID: 11},
			{ID: 2, Name: "image", Status: "running", TaskID: 12}})
	}
	if got := sums(t, reader, "factory.ci.job.queue.unmeasured"); !reflect.DeepEqual(got, map[string]float64{"job=image,label=ubuntu-latest": 1}) {
		t.Fatalf("unmeasured %v", got)
	}
	if got := histograms(t, reader, "factory.ci.job.queue"); len(got) != 0 {
		t.Fatalf("queue %v", got)
	}
}

func TestCIJobsOfAHeadListsNameQueueAndRun(t *testing.T) {
	hub := &ciAPIHub{tasksFile: "actions-tasks-3.json"}
	srv := hub.serve(t)
	m, _ := testMetrics(t)
	q := NewCIQueue(m)
	q.byTask[101] = queued{seconds: 30}
	jobs, err := CIJobsOf(context.Background(), &Forgejo{BaseURL: srv.URL}, "registrar-tok", "sf", "ai-software-factory-code",
		"c62cd2d1ad2dd06b8e73354a0ff07fde47321184", q)
	if err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"name": "check", "status": "success", "queue_s": 30.0, "run_s": 258.0},
		{"name": "job-env-audit", "status": "success", "run_s": 146.0},
		{"name": "image-build", "status": "success", "run_s": 53.0},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Fatalf("jobs %v, want %v", jobs, want)
	}
}

// A forge that answers a runs page over the read limit when asked for more
// than a page of runs: the metric reads in pages the forge's answer fits in.
func TestCIRunsReadsRunsInPagesThatFitTheAnswerLimit(t *testing.T) {
	m, _ := testMetrics(t)
	run := func(id int64) string {
		return fmt.Sprintf(`{"id":%d,"commit_sha":"sha%d","event":"push","trigger_event":"push","status":"success","created":"2026-09-28T10:00:00Z","stopped":"2026-09-28T10:01:00Z"}`, id, id)
	}
	ids := map[string][]int64{}
	for id := int64(125); id >= 106; id-- {
		ids["1"] = append(ids["1"], id)
	}
	for id := int64(105); id >= 101; id-- {
		ids["2"] = append(ids["2"], id)
	}
	boot := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if n, _ := strconv.Atoi(q.Get("limit")); n > 20 {
			w.Write([]byte(`{"workflow_runs":[{"id":1,"event_payload":"` + strings.Repeat("x", 1<<20) + `"}]}`))
			return
		}
		list := ids[q.Get("page")]
		if boot {
			list = []int64{100}
			if q.Get("page") != "1" {
				list = nil
			}
		}
		parts := make([]string, 0, len(list))
		for _, id := range list {
			parts = append(parts, run(id))
		}
		w.Write([]byte(`{"workflow_runs":[` + strings.Join(parts, ",") + `]}`))
	}))
	t.Cleanup(srv.Close)
	rec := &fakeCIRuns{}
	c := &CIRuns{Forgejo: &Forgejo{BaseURL: srv.URL}, Owner: "sf", Repo: "r", Token: "tok", Metrics: m, Runs: rec}
	ctx := context.Background()

	if err := c.pollRuns(ctx); err != nil {
		t.Fatal(err)
	}
	boot = false
	if err := c.pollRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if len(rec.rows) != 25 {
		t.Fatalf("recorded %d runs, want 25 across two pages", len(rec.rows))
	}
}

// ci_runs is append-only: the first finished run of a commit carries the
// push time every later figure reads, so a re-run never rewrites it.
func TestPGStoreRecordCIRun(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "factoryd", `TRUNCATE ci_runs`)
	at := time.Date(2026, 10, 19, 9, 59, 58, 0, time.UTC)
	if err := s.RecordCIRun(ctx, "sf/ai-software-factory-code", "c62cd2d1", at, 315000); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCIRun(ctx, "sf/ai-software-factory-code", "c62cd2d1", at.Add(time.Hour), 999000); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordCIRun(ctx, "sf/ai-software-factory-code", "9f1e0c3a", at.Add(6*time.Minute), 1000); err != nil {
		t.Fatal(err)
	}
	var pushedAt time.Time
	var duration int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT pushed_at, duration_ms FROM ci_runs WHERE repository = 'sf/ai-software-factory-code' AND commit = 'c62cd2d1'`).
		Scan(&pushedAt, &duration); err != nil {
		t.Fatal(err)
	}
	if !pushedAt.Equal(at) || duration != 315000 {
		t.Fatalf("the first run of the commit won: %v %d", pushedAt, duration)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM ci_runs`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows = %d, %v; want 2", n, err)
	}
}
