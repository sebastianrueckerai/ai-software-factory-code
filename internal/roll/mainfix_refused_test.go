package roll_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const (
	mfRerunJob = "POST /api/v1/repos/{owner}/{repo}/actions/jobs/{id}/rerun"
	mfListJobs = "GET /api/v1/repos/{owner}/{repo}/actions/runs/{id}/jobs"
)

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
			if card.Source != kernel.SourceMainFix || !strings.Contains(card.Objective, c.in) || red.Jobs[0].Attempt != 1 {
				t.Fatalf("card %+v, attempt %d; want the fix card holding %q", card, red.Jobs[0].Attempt, c.in)
			}
		})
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
