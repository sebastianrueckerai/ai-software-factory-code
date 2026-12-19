package roll_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

type ciLogStore struct{ status string }

func (s ciLogStore) Task(_ context.Context, id string) (kernel.Task, bool, error) {
	if id == "t-none" {
		return kernel.Task{}, false, nil
	}
	return kernel.Task{ID: id, Repository: mfRepo, Status: s.status}, true, nil
}

func (ciLogStore) ProjectByRepository(context.Context, string) (kernel.Project, bool, error) {
	return kernel.Project{Name: "code", Repository: mfRepo, Objects: policy.ObjectsFactory}, true, nil
}

const ciStamp = "2026-01-01T00:00:00.0000000Z "

// stamped is lines, each with Forgejo's leading timestamp.
func stamped(lines ...string) string {
	return ciStamp + strings.Join(lines, "\n"+ciStamp) + "\n"
}

// ciLogRig answers ci_log calls of a running task against a fake Forgejo
// with run 7, whose four jobs are check, image, wide and queued, and run 8
// with one job.
func ciLogRig(t *testing.T, status string) func(body string) (int, string) {
	t.Helper()
	f := forgetest.New(t)
	f.AddRepo(mfRepo, nil)
	f.Grant(mfRepo, f.BotUser, "admin")
	f.AddToken("actions-token", f.BotUser)
	var many []string
	for i := 1; i <= 450; i++ {
		many = append(many, "line "+strconv.Itoa(i))
	}
	wide := strings.Repeat("x", 10000)
	f.AddRun(mfRepo, forgetest.Run{Index: 7, Status: "failure", Created: time.Now()},
		forgetest.Job{Name: "check", Status: "failure", Attempt: 1, Logs: map[string]string{"1": stamped("go test ./...", "deploy with hunter2-secret now", "FAIL")}},
		forgetest.Job{Name: "image", Status: "success", Attempt: 2, Logs: map[string]string{"2": stamped(many...)}},
		forgetest.Job{Name: "wide", Status: "success", Attempt: 1, Logs: map[string]string{"1": stamped(wide, wide, wide)}},
		forgetest.Job{Name: "queued", Status: "waiting", Attempt: 1})
	f.AddRun(mfRepo, forgetest.Run{Index: 8, Status: "success", Created: time.Now()},
		forgetest.Job{Name: "other", Status: "success", Attempt: 1, Logs: map[string]string{"1": "run eight\n"}})
	client := &forge.Forgejo{BaseURL: f.URL, ProjectsToken: "actions-token"}
	h := factoryd.CILogHandler(ciLogStore{status}, client, redact.New("hunter2-secret").String)
	return func(body string) (int, string) {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/internal/ci-log", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			return rec.Code, strings.TrimSpace(rec.Body.String())
		}
		var out struct{ Text string }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return rec.Code, out.Text
	}
}

func TestCILogReadsAJobByNumberAndByName(t *testing.T) {
	read := ciLogRig(t, "running")
	const want = "Run 7, job check (number 0), attempt 1, failure:\n" +
		"1: go test ./...\n" +
		"2: deploy with [redacted] now\n" +
		"3: FAIL\n" +
		"Lines 1 to 3 of 3: the end of the log."
	for _, job := range []string{`0`, `"check"`, `"0"`} {
		if code, text := read(`{"task_id":"t-1","run":7,"job":` + job + `}`); code != 200 || text != want {
			t.Errorf("job %s = %d %q, want %q", job, code, text, want)
		}
	}
	if code, text := read(`{"task_id":"t-1","run":8,"job":0}`); code != 200 || text != "Run 8, job other (number 0), attempt 1, success:\n1: run eight\nLines 1 to 1 of 1: the end of the log." {
		t.Errorf("run 8 = %d %q", code, text)
	}
}

func TestCILogPagesALongLogAtItsLatestAttempt(t *testing.T) {
	read := ciLogRig(t, "running")
	_, first := read(`{"task_id":"t-1","run":7,"job":"image"}`)
	lines := strings.Split(first, "\n")
	if len(lines) != 202 || lines[0] != "Run 7, job image (number 1), attempt 2, success:" || lines[1] != "1: line 1" || lines[200] != "200: line 200" ||
		lines[201] != "Lines 1 to 200 of 450. Read on with from_line 201." {
		t.Errorf("first page has %d lines, head %q, tail %q", len(lines), lines[:2], lines[198:])
	}
	_, last := read(`{"task_id":"t-1","run":7,"job":1,"from_line":401}`)
	if want := "Run 7, job image (number 1), attempt 2, success:\n401: line 401\n"; !strings.HasPrefix(last, want) ||
		!strings.HasSuffix(last, "450: line 450\nLines 401 to 450 of 450: the end of the log.") {
		t.Errorf("last page = %q", last)
	}
	_, wide := read(`{"task_id":"t-1","run":7,"job":"wide"}`)
	if want := "\nLines 1 to 2 of 3. Read on with from_line 3."; !strings.HasSuffix(wide, want) || len(wide) > 24<<10+200 {
		t.Errorf("wide page has %d bytes and ends %q", len(wide), wide[len(wide)-60:])
	}
}

func TestCILogSaysThatALogOverAMiBStartsAtItsLastMiB(t *testing.T) {
	f := forgetest.New(t)
	f.AddRepo(mfRepo, nil)
	f.Grant(mfRepo, f.BotUser, "admin")
	f.AddToken("actions-token", f.BotUser)
	f.AddRun(mfRepo, forgetest.Run{Index: 1, Status: "failure", Created: time.Now()},
		forgetest.Job{Name: "huge", Status: "failure", Attempt: 1, Logs: map[string]string{"1": "abc\nx" + strings.Repeat("row\n", 262144)}})
	client := &forge.Forgejo{BaseURL: f.URL, ProjectsToken: "actions-token"}
	rec := httptest.NewRecorder()
	factoryd.CILogHandler(ciLogStore{"running"}, client, redact.New().String)(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"task_id":"t-1","run":1,"job":0}`)))
	var out struct{ Text string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	head, _, _ := strings.Cut(out.Text, "\n1: row")
	if want := "Run 1, job huge (number 0), attempt 1, failure:\nThe log is longer than 1 MiB: line 1 is the first whole line of its last MiB."; head != want ||
		!strings.HasSuffix(out.Text, "\nLines 1 to 200 of 262143. Read on with from_line 201.") {
		t.Errorf("answer = %q ... %q", head, out.Text[len(out.Text)-60:])
	}
}

func TestCILogRefusesWithTheStateAndTheFittingAction(t *testing.T) {
	for _, c := range []struct {
		name, status, body string
		code               int
		want               string
	}{
		{"no run", "running", `{"task_id":"t-1","run":99,"job":0}`, 404, "no run 99 of sf/ai-software-factory-code: the run's number is the N of its link /actions/runs/N"},
		{"no job by name", "running", `{"task_id":"t-1","run":7,"job":"nope"}`, 404, "no job nope in run 7: its jobs are 0 check, 1 image, 2 wide, 3 queued"},
		{"no job by number", "running", `{"task_id":"t-1","run":7,"job":9}`, 404, "no job 9 in run 7: its jobs are 0 check, 1 image, 2 wide, 3 queued"},
		{"from_line past the end", "running", `{"task_id":"t-1","run":7,"job":0,"from_line":4}`, 400, "the log has 3 lines: from_line 1 to 3"},
		{"a job that has not run", "running", `{"task_id":"t-1","run":7,"job":"queued"}`, 409, "Run 7, job queued (number 3), attempt 1, waiting: the job has not run yet, so it has no log: read again once it ran"},
		{"a task that ended", "done", `{"task_id":"t-1","run":7,"job":0}`, 409, "task t-1 is done: a task that ended reads no log"},
		{"no task", "running", `{"task_id":"t-none","run":7,"job":0}`, 404, "no task t-none"},
		{"no run given", "running", `{"task_id":"t-1","job":0}`, 400, "task_id, run (1 or more) and job are required, and from_line is 1 or more"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if code, text := ciLogRig(t, c.status)(c.body); code != c.code || text != c.want {
				t.Errorf("answer = %d %q, want %d %q", code, text, c.code, c.want)
			}
		})
	}
}
