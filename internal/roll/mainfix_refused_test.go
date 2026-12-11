package roll_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

const (
	mfRerunJob = "POST /api/v1/repos/{owner}/{repo}/actions/jobs/{id}/rerun"
	mfListJobs = "GET /api/v1/repos/{owner}/{repo}/actions/runs/{id}/jobs"
)

func TestAMainWhoseJobsLostTheirRunnerGoesToAHumanWhenTheReRunCannotRun(t *testing.T) {
	for _, c := range []struct {
		name    string
		pattern string
		status  int
		body    string
		why     string
	}{
		{"Forgejo has no rerun API", mfRerunJob, 404, `{"message":"not found"}`, "Forgejo offered no re-run: it has no rerun API"},
		{"Forgejo refuses the re-run", mfRerunJob, 500, `{"message":"boom"}`, "its re-run failed ("},
		{"Forgejo does not list the jobs", mfListJobs, 500, `{"message":"secret-xyz is down"}`, "Forgejo did not list the run's jobs ("},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, red, _ := mfLostMain(t, mfRunnerLost)
			w.F.Fail(c.pattern, c.status, c.body)
			w.Polls(1)
			pause, _ := w.Pause()
			card := w.Task(pause.FixTask)
			if card.Source != factoryd.SourceRerun || !strings.Contains(card.Objective, c.why) || red.Jobs[0].Attempt != 1 {
				t.Fatalf("card %+v, attempt %d; want a re-run card saying %q with no re-run done", card, red.Jobs[0].Attempt, c.why)
			}
		})
	}
}

func TestAMainRedInAStepGetsItsFixCardWhateverTheReRunDid(t *testing.T) {
	const stepRed = "2026-01-01T00:00:00.0000000Z go test: FAIL\n"
	for _, c := range []struct {
		name, pattern, in string
	}{
		{"Forgejo refuses the re-run", mfRerunJob, "go test: FAIL"},
		{"Forgejo does not list the jobs", mfListJobs, "factoryd cannot list the run's jobs, so this card carries no log lines ("},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, red, _ := mfLostMain(t, stepRed)
			w.F.Fail(c.pattern, 500, `{"message":"boom"}`)
			w.Polls(1)
			pause, _ := w.Pause()
			card := w.Task(pause.FixTask)
			if card.Source != factoryd.SourceMainFix || !strings.Contains(card.Objective, c.in) || red.Jobs[0].Attempt != 1 {
				t.Fatalf("card %+v, attempt %d; want the fix card holding %q", card, red.Jobs[0].Attempt, c.in)
			}
		})
	}
}

func TestAFailedJobWhoseLogCannotBeReadIsToldSo(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	red := w.Run("failure", w.Commit("two"), forgetest.Job{Name: "check", Status: "failure", Attempt: 2})
	w.Status(red.CommitSHA, "ci / check (push)", "failure", red, 0)
	w.Polls(1)
	pause, _ := w.Pause()
	card := w.Task(pause.FixTask)
	if card.Source != factoryd.SourceRerun || !strings.Contains(card.Objective, "ci / check (push), https://git.example/"+mfRepo+"/actions/runs/") ||
		!strings.Contains(card.Objective, "the factory cannot read its log (") {
		t.Fatalf("card %+v; want a re-run card telling the log cannot be read", card)
	}
}

func TestAFailedStatusOfAnotherRunsJobIsNoLostRunner(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	other := w.Run("running", w.Commit("two"), mfJob("x", "running", 1, ""))
	red := w.Run("failure", w.Commit("three"), mfJob("check", "failure", 2, mfRunnerLost))
	w.Status(red.CommitSHA, "ci / check (push)", "failure", other, 0)
	w.Polls(1)
	pause, _ := w.Pause()
	if card := w.Task(pause.FixTask); card.Source != factoryd.SourceMainFix {
		t.Fatalf("card %+v, want the fix card: the status names no job of the red run", card)
	}
}

func TestAFixCardTellsAnEmptyLogAndAnUnreadableOne(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("empty", "success", 1, "ok"))
	red := w.Run("failure", w.Commit("two"),
		forgetest.Job{Name: "empty", Status: "failure", Attempt: 2, Logs: map[string]string{"2": ""}},
		forgetest.Job{Name: "gone", Status: "failure", Attempt: 2})
	w.Polls(1)
	pause, _ := w.Pause()
	card := w.Task(pause.FixTask)
	if red.Jobs[0].Attempt != 2 || !strings.Contains(card.Objective, "empty, attempt 2: its log is empty.") || !strings.Contains(card.Objective, "gone, attempt 2: the factory cannot read its log (") {
		t.Fatalf("objective %q", card.Objective)
	}
}

func TestAFixCardCarriesTheLastLinesOfTheAttemptThatFailedAndNoMore(t *testing.T) {
	var log strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&log, "2026-01-01T00:00:00.0000000Z line %03d\n", i)
	}
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	w.Run("failure", w.Commit("two"), forgetest.Job{Name: "check", Status: "failure", Attempt: 2, Logs: map[string]string{"1": "first attempt\n", "2": log.String()}})
	w.Polls(1)
	pause, _ := w.Pause()
	obj := w.Task(pause.FixTask).Objective
	if strings.Contains(obj, "first attempt") || !strings.Contains(obj, "line 100") || !strings.Contains(obj, "line 041") || strings.Contains(obj, "line 040") {
		t.Fatalf("objective %q, want the last 60 lines of attempt 2 alone", obj)
	}
}
