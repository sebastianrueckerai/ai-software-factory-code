package forge_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

const (
	actionsFull  = "sf/code"
	actionsToken = "ci-tok"
	actionsRead  = "reader-tok"
)

var actionsRepo = factoryd.Repo{Owner: "sf", Name: "code"}

// actionsForge is a repository sf/code with a writer's token and a
// reader's token.
func actionsForge(t *testing.T) (*forgetest.Forgejo, *factoryd.Forgejo) {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, actionsFull, map[string]string{"README.md": "x\n"})
	f.AddUser("ci", "pw")
	f.AddToken(actionsToken, "ci")
	f.Grant(actionsFull, "ci", "admin")
	f.AddUser("reader", "pw")
	f.AddToken(actionsRead, "reader")
	f.Grant(actionsFull, "reader", "read")
	return f, c
}

func actionRunIDs(runs []factoryd.ActionRun) []int64 {
	var ids []int64
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	return ids
}

func TestActionRunsAreNewestFirstAndAlwaysAskForAPage(t *testing.T) {
	f, c := actionsForge(t)
	for id := int64(1); id <= 3; id++ {
		f.AddRun(actionsFull, forgetest.Run{ID: id, Event: "push", Status: "success"})
	}
	ctx := context.Background()

	runs, err := c.ActionRuns(ctx, actionsToken, "sf", "code", url.Values{"limit": {"2"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := actionRunIDs(runs); !slices.Equal(got, []int64{3, 2}) {
		t.Errorf("first page of 2 = %v, want [3 2]", got)
	}
	reqs := f.Requests()
	if q := reqs[len(reqs)-1].Query; q.Get("page") != "1" || q.Get("limit") != "2" {
		t.Errorf("query sent = %v, want page=1 added to limit=2", q)
	}

	runs, err = c.ActionRuns(ctx, actionsToken, "sf", "code", url.Values{"limit": {"2"}, "page": {"2"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := actionRunIDs(runs); !slices.Equal(got, []int64{1}) {
		t.Errorf("second page of 2 = %v, want [1]", got)
	}
	reqs = f.Requests()
	if q := reqs[len(reqs)-1].Query; q.Get("page") != "2" {
		t.Errorf("page sent = %q, want the caller's 2", q.Get("page"))
	}
}

func TestActionRunsDoNotChangeTheCallersQuery(t *testing.T) {
	_, c := actionsForge(t)
	q := url.Values{"event": {"push"}}
	if _, err := c.ActionRuns(context.Background(), actionsToken, "sf", "code", q); err != nil {
		t.Fatal(err)
	}
	if q.Has("page") {
		t.Errorf("caller's query = %v, want it left without a page", q)
	}
}

// A nil query is the natural "no filter"; the client must ask page 1 for it.
func TestActionRunsOfANilQueryAskForPageOne(t *testing.T) {
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{ID: 1, Event: "push", Status: "success"})
	runs, err := c.ActionRuns(context.Background(), actionsToken, "sf", "code", nil)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs, err = %v, %v; want the 1 run", runs, err)
	}
	reqs := f.Requests()
	if got := reqs[len(reqs)-1].Query.Get("page"); got != "1" {
		t.Errorf("page sent = %q, want 1", got)
	}
}

func TestActionRunsCarryTheirFields(t *testing.T) {
	f, c := actionsForge(t)
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.AddRun(actionsFull, forgetest.Run{ID: 9, Index: 4, CommitSHA: "abc123", PrettyRef: "main", Event: "push", TriggerEvent: "push",
		Status: "failure", Created: created, Started: created.Add(time.Minute), Stopped: created.Add(3 * time.Minute), EventPayload: `{"ref":"refs/heads/main"}`})

	runs, err := c.ActionRuns(context.Background(), actionsToken, "sf", "code", url.Values{"head_sha": {"abc123"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs for head_sha = %d, want 1", len(runs))
	}
	r := runs[0]
	if r.ID != 9 || r.Index != 4 || r.CommitSHA != "abc123" || r.PrettyRef != "main" || r.Event != "push" || r.Status != "failure" {
		t.Errorf("run = %+v", r)
	}
	if !r.Created.Equal(created) || !r.Started.Equal(created.Add(time.Minute)) || !r.Stopped.Equal(created.Add(3*time.Minute)) {
		t.Errorf("times = %v %v %v", r.Created, r.Started, r.Stopped)
	}
	if got := r.PushedRef(); got != "refs/heads/main" {
		t.Errorf("PushedRef = %q", got)
	}
	if !r.Finished() {
		t.Error("a failed run is finished")
	}
}

func TestActionRunsForAnEventDropRunsAnotherTriggerStarted(t *testing.T) {
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{ID: 1, Event: "push", Status: "success"})
	f.AddRun(actionsFull, forgetest.Run{ID: 2, Event: "push", TriggerEvent: "push", Status: "success"})
	f.AddRun(actionsFull, forgetest.Run{ID: 3, Event: "push", TriggerEvent: "schedule", Status: "success"})
	ctx := context.Background()

	runs, err := c.ActionRuns(ctx, actionsToken, "sf", "code", url.Values{"event": {"push"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := actionRunIDs(runs); !slices.Equal(got, []int64{2, 1}) {
		t.Errorf("push runs = %v, want [2 1]: the scheduled run 3 is not a push", got)
	}
	runs, err = c.ActionRuns(ctx, actionsToken, "sf", "code", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if got := actionRunIDs(runs); !slices.Equal(got, []int64{3, 2, 1}) {
		t.Errorf("runs of no event = %v, want [3 2 1]", got)
	}
}

func TestActionRunsAnswerErrors(t *testing.T) {
	_, c := actionsForge(t)
	ctx := context.Background()
	if _, err := c.ActionRuns(ctx, actionsToken, "sf", "nope", url.Values{}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("unknown repository: %v, want ErrNotFound", err)
	}
	if _, err := c.ActionRuns(ctx, "wrong", "sf", "code", url.Values{}); err == nil {
		t.Error("an unknown token read the runs")
	}

}

func TestActionRunsOfAGarbledAnswerFail(t *testing.T) {
	f, c := actionsForge(t)
	f.Handle("GET /api/v1/repos/sf/code/actions/runs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	})
	if _, err := c.ActionRuns(context.Background(), actionsToken, "sf", "code", url.Values{}); err == nil || !strings.Contains(err.Error(), "forgejo actions runs") {
		t.Errorf("garbled answer: %v", err)
	}
}

func TestActionRunsPastTheReadLimitFail(t *testing.T) {
	f, c := actionsForge(t)
	f.Handle("GET /api/v1/repos/sf/code/actions/runs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"workflow_runs":[` + strings.Repeat(" ", 1<<20) + `]}`))
	})
	_, err := c.ActionRuns(context.Background(), actionsToken, "sf", "code", url.Values{})
	if !errors.Is(err, factoryd.ErrAnswerTooLong) || !strings.HasSuffix(err.Error(), ": the answer is longer than its read limit of 1048576 bytes") {
		t.Errorf("answer past the read limit: %v", err)
	}
}

func TestPushedRefIsEmptyWhenThePayloadNamesNone(t *testing.T) {
	for payload, want := range map[string]string{
		`{"ref":"refs/tags/main"}`:  "refs/tags/main",
		`{"ref":"refs/heads/main"}`: "refs/heads/main",
		`{"after":"abc"}`:           "",
		``:                          "",
		`not json`:                  "",
	} {
		if got := (factoryd.ActionRun{EventPayload: payload}).PushedRef(); got != want {
			t.Errorf("PushedRef of %q = %q, want %q", payload, got, want)
		}
	}
}

func TestOnlyAFinalStatusIsFinished(t *testing.T) {
	for status, want := range map[string]bool{
		"success": true, "failure": true, "cancelled": true, "skipped": true,
		"waiting": false, "running": false, "blocked": false, "": false,
	} {
		if got := (factoryd.ActionRun{Status: status}).Finished(); got != want {
			t.Errorf("run %q Finished = %v, want %v", status, got, want)
		}
		if got := (factoryd.ActionTask{Status: status}).Finished(); got != want {
			t.Errorf("task %q Finished = %v, want %v", status, got, want)
		}
	}
}

func TestATasksRunSecondsAreItsFinishMinusItsStart(t *testing.T) {
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	task := factoryd.ActionTask{RunStartedAt: start, UpdatedAt: start.Add(90*time.Second + 500*time.Millisecond)}
	if got := task.RunSeconds(); got != 90.5 {
		t.Errorf("RunSeconds = %v, want 90.5", got)
	}
}

func TestActionTasksPageThroughTheTaskList(t *testing.T) {
	f, c := actionsForge(t)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	repo := f.Repo(actionsFull)
	f.Edit(func() {
		for i := int64(1); i <= 120; i++ {
			repo.Actions.Tasks = append(repo.Actions.Tasks, forgetest.Task{ID: i, Name: "ci", HeadSHA: "sha", RunNumber: i, Event: "push", Status: "success",
				CreatedAt: start, RunStartedAt: start, UpdatedAt: start.Add(time.Minute)})
		}
	})
	ctx := context.Background()

	for i, wantLen := range []int{50, 50, 20, 0} {
		page := i + 1
		tasks, err := c.ActionTasks(ctx, actionsToken, "sf", "code", page)
		if err != nil {
			t.Fatal(err)
		}
		if len(tasks) != wantLen {
			t.Errorf("page %d holds %d tasks, want %d", page, len(tasks), wantLen)
		}
	}
	reqs := f.Requests()
	if q := reqs[len(reqs)-1].Query; q.Get("page") != "4" || q.Get("limit") != "50" {
		t.Errorf("query = %v, want page=4 limit=50", q)
	}

	tasks, _ := c.ActionTasks(ctx, actionsToken, "sf", "code", 3)
	last := tasks[19]
	if last.ID != 120 || last.Name != "ci" || last.HeadSHA != "sha" || last.RunNumber != 120 || last.Event != "push" || last.RunSeconds() != 60 || !last.Finished() {
		t.Errorf("last task = %+v", last)
	}
}

func TestActionTasksAnswerErrors(t *testing.T) {
	f, c := actionsForge(t)
	ctx := context.Background()
	if _, err := c.ActionTasks(ctx, actionsToken, "sf", "nope", 1); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("unknown repository: %v", err)
	}
	f.Handle("GET /api/v1/repos/sf/code/actions/tasks", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[1"))
	})
	if _, err := c.ActionTasks(ctx, actionsToken, "sf", "code", 1); err == nil || !strings.Contains(err.Error(), "forgejo actions tasks") {
		t.Errorf("garbled answer: %v", err)
	}
}

func TestActionRunJobsListTheJobsOfARun(t *testing.T) {
	f, c := actionsForge(t)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	run := f.AddRun(actionsFull, forgetest.Run{Status: "running"},
		forgetest.Job{ID: 71, Name: "build", Status: "success", Attempt: 2, Started: start, Stopped: start.Add(time.Minute)},
		forgetest.Job{ID: 72, Name: "test", Status: "waiting", Attempt: 1})
	other := f.AddRun(actionsFull, forgetest.Run{Status: "success"}, forgetest.Job{ID: 73, Name: "lint", Status: "success", Attempt: 1})

	jobs, err := c.ActionRunJobs(context.Background(), actionsToken, "sf", "code", run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs = %+v, want the 2 of the run", jobs)
	}
	b, w := jobs[0], jobs[1]
	if b.ID != 71 || b.Name != "build" || b.Status != "success" || b.Attempt != 2 || !b.Started.Equal(start) || !b.Stopped.Equal(start.Add(time.Minute)) {
		t.Errorf("first job = %+v", b)
	}
	if w.ID != 72 || w.Status != "waiting" || !w.Started.IsZero() {
		t.Errorf("second job = %+v", w)
	}
	jobs, err = c.ActionRunJobs(context.Background(), actionsToken, "sf", "code", other.ID)
	if err != nil || len(jobs) != 1 || jobs[0].ID != 73 {
		t.Errorf("jobs of the other run = %+v, %v", jobs, err)
	}
}

func TestActionRunJobsAnswerErrors(t *testing.T) {
	f, c := actionsForge(t)
	ctx := context.Background()
	if _, err := c.ActionRunJobs(ctx, actionsToken, "sf", "code", 404); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
	f.Handle("GET /api/v1/repos/sf/code/actions/runs/5/jobs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"jobs":`))
	})
	if _, err := c.ActionRunJobs(ctx, actionsToken, "sf", "code", 5); err == nil || !strings.Contains(err.Error(), "forgejo jobs of run 5 of sf/code") {
		t.Errorf("garbled answer: %v", err)
	}
}

func TestARerunQueuesTheRunsJobsAgain(t *testing.T) {
	f, c := actionsForge(t)
	run := f.AddRun(actionsFull, forgetest.Run{Status: "failure"},
		forgetest.Job{Name: "build", Status: "failure", Attempt: 1}, forgetest.Job{Name: "test", Status: "success", Attempt: 1})

	if err := c.RerunActionRun(context.Background(), actionsToken, "sf", "code", run.ID); err != nil {
		t.Fatal(err)
	}
	jobs, err := c.ActionRunJobs(context.Background(), actionsToken, "sf", "code", run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if j.Attempt != 2 || j.Status != "waiting" {
			t.Errorf("job %s after the rerun = attempt %d, %s; want attempt 2, waiting", j.Name, j.Attempt, j.Status)
		}
	}
	calls := f.Calls("POST")
	if want := "POST /api/v1/repos/sf/code/actions/runs/" + strconv.FormatInt(run.ID, 10) + "/rerun token " + actionsToken; !slices.Contains(calls, want) {
		t.Errorf("calls = %v, want %q", calls, want)
	}
}

func TestARerunAnswersNoRerunWhenForgejoOffersNone(t *testing.T) {
	f, c := actionsForge(t)
	run := f.AddRun(actionsFull, forgetest.Run{Status: "failure"}, forgetest.Job{ID: 81, Status: "failure", Attempt: 1})
	ctx := context.Background()

	for name, err := range map[string]error{
		"a run, token with no write right": c.RerunActionRun(ctx, actionsRead, "sf", "code", run.ID),
		"an unknown run":                   c.RerunActionRun(ctx, actionsToken, "sf", "code", 999),
		"a job, token with no write right": c.RerunActionJob(ctx, actionsRead, "sf", "code", 81),
		"an unknown job":                   c.RerunActionJob(ctx, actionsToken, "sf", "code", 999),
	} {
		if !errors.Is(err, factoryd.ErrNoRerun) {
			t.Errorf("rerun of %s: %v, want ErrNoRerun", name, err)
		}
	}
	repo := f.Repo(actionsFull)
	f.Edit(func() {
		if got := repo.Actions.Runs[0].Jobs[0].Attempt; got != 1 {
			t.Errorf("a refused rerun moved the attempt to %d", got)
		}
	})
}

func TestARerunOfAnUnfinishedRunIsARefusalNotMissingSupport(t *testing.T) {
	f, c := actionsForge(t)
	run := f.AddRun(actionsFull, forgetest.Run{Status: "running"}, forgetest.Job{ID: 91, Status: "running", Attempt: 1})
	ctx := context.Background()

	for name, err := range map[string]error{
		"run": c.RerunActionRun(ctx, actionsToken, "sf", "code", run.ID),
		"job": c.RerunActionJob(ctx, actionsToken, "sf", "code", 91),
	} {
		if err == nil || errors.Is(err, factoryd.ErrNoRerun) || !errors.Is(err, kube.ErrRefused) {
			t.Errorf("rerun of a running %s: %v, want ErrRefused and not ErrNoRerun", name, err)
		}
	}
}

func TestARerunOfOneJobQueuesThatJob(t *testing.T) {
	f, c := actionsForge(t)
	run := f.AddRun(actionsFull, forgetest.Run{Status: "failure"},
		forgetest.Job{ID: 61, Name: "build", Status: "failure", Attempt: 1}, forgetest.Job{ID: 62, Name: "test", Status: "success", Attempt: 1})

	if err := c.RerunActionJob(context.Background(), actionsToken, "sf", "code", 61); err != nil {
		t.Fatal(err)
	}
	jobs, _ := c.ActionRunJobs(context.Background(), actionsToken, "sf", "code", run.ID)
	if jobs[0].Attempt != 2 || jobs[0].Status != "waiting" {
		t.Errorf("rerun job = %+v, want attempt 2, waiting", jobs[0])
	}
	if jobs[1].Attempt != 1 || jobs[1].Status != "success" {
		t.Errorf("other job = %+v, want it untouched", jobs[1])
	}
}

func TestActionJobStepsAnswerTheLatestAttemptsSteps(t *testing.T) {
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{Status: "success"},
		forgetest.Job{ID: 41, Name: "build", Status: "success", Attempt: 3, Steps: []forgetest.Step{
			{Number: 0, Name: "Set up job", Status: "success"}, {Number: 1, Name: "go test", Status: "success"}, {Number: 2, Name: "Complete job", Status: "success"}}},
		forgetest.Job{ID: 42, Name: "queued", Status: "waiting"})
	ctx := context.Background()

	attempt, steps, err := c.ActionJobSteps(ctx, actionsToken, "sf", "code", 41)
	if err != nil {
		t.Fatal(err)
	}
	want := []factoryd.ActionStep{{Number: 0, Name: "Set up job", Status: "success"}, {Number: 1, Name: "go test", Status: "success"}, {Number: 2, Name: "Complete job", Status: "success"}}
	if attempt != 3 || !slices.Equal(steps, want) {
		t.Errorf("steps = attempt %d, %+v; want attempt 3, %+v", attempt, steps, want)
	}

	attempt, steps, err = c.ActionJobSteps(ctx, actionsToken, "sf", "code", 42)
	if err != nil || attempt != 0 || len(steps) != 0 {
		t.Errorf("job no runner took = %d, %v, %v; want none", attempt, steps, err)
	}
}

func TestActionJobStepsAnswerErrors(t *testing.T) {
	f, c := actionsForge(t)
	ctx := context.Background()
	if _, _, err := c.ActionJobSteps(ctx, actionsToken, "sf", "code", 404); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("unknown job: %v", err)
	}
	f.Handle("GET /api/v1/repos/sf/code/actions/jobs/7", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[]"))
	})
	if _, _, err := c.ActionJobSteps(ctx, actionsToken, "sf", "code", 7); err == nil || !strings.Contains(err.Error(), "forgejo job 7 of sf/code") {
		t.Errorf("garbled answer: %v", err)
	}
}

func TestADispatchStartsTheWorkflowOnTheRefWithItsInputs(t *testing.T) {
	f, c := actionsForge(t)
	f.Commit(actionsFull, "main", "add workflow", map[string]string{".forgejo/workflows/nightly build.yml": "name: nightly\n"})

	err := c.DispatchWorkflow(context.Background(), actionsToken, actionsRepo, "nightly build.yml", "main", map[string]string{"scope": "all"})
	if err != nil {
		t.Fatal(err)
	}
	repo := f.Repo(actionsFull)
	f.Edit(func() {
		got := repo.Actions.Dispatches
		if len(got) != 1 || got[0].Workflow != "nightly build.yml" || got[0].Ref != "main" || got[0].Inputs["scope"] != "all" {
			t.Errorf("dispatches = %+v", got)
		}
	})
	if reqs := f.Requests(); !strings.Contains(reqs[len(reqs)-1].Path, "/workflows/nightly%20build.yml/dispatches") {
		t.Errorf("path = %q, want the workflow name escaped", reqs[len(reqs)-1].Path)
	}
}

func TestADispatchOfAMissingWorkflowOrByAReaderFails(t *testing.T) {
	f, c := actionsForge(t)
	f.Commit(actionsFull, "main", "add workflow", map[string]string{".forgejo/workflows/ci.yml": "name: ci\n"})
	ctx := context.Background()

	if err := c.DispatchWorkflow(ctx, actionsToken, actionsRepo, "gone.yml", "main", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("missing workflow: %v, want ErrNotFound", err)
	}
	if err := c.DispatchWorkflow(ctx, actionsRead, actionsRepo, "ci.yml", "main", nil); err == nil {
		t.Error("a reader dispatched a workflow")
	}
	repo := f.Repo(actionsFull)
	f.Edit(func() {
		if n := len(repo.Actions.Dispatches); n != 0 {
			t.Errorf("%d dispatches recorded after two refusals", n)
		}
	})
}
