package forge_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// jobLogForge is run number 7 of sf/code with its one job holding logs.
func jobLogForge(t *testing.T, attempt int64, logs map[string]string) (*forgetest.Forgejo, *forge.Forgejo) {
	t.Helper()
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{Index: 7, Status: "success"}, forgetest.Job{ID: 31, Name: "build", Status: "success", Attempt: attempt, Logs: logs})
	return f, c
}

func TestAnActionJobLogIsTheTailOfItsAttemptOrStep(t *testing.T) {
	f, c := jobLogForge(t, 2, map[string]string{"1": "old attempt\n", "2": "0123456789abcdef", "2/3": "step three\n"})
	ctx := context.Background()

	got, err := c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 2, -1, 6)
	if err != nil || string(got) != "abcdef" {
		t.Errorf("tail of 6 = %q, %v; want abcdef", got, err)
	}
	reqs := f.Requests()
	if last := reqs[len(reqs)-1]; last.Header.Get("Range") != "bytes=-6" || last.Query.Get("step") != "" || last.Query.Get("attempt") != "2" || last.Auth != "token "+actionsToken {
		t.Errorf("request = %s, Range %q; want attempt 2, no step, Range bytes=-6", last, last.Header.Get("Range"))
	}

	got, err = c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 2, -1, 1000)
	if err != nil || string(got) != "0123456789abcdef" {
		t.Errorf("tail past the log's length = %q, %v; want the whole log", got, err)
	}
	got, err = c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 2, 3, 1000)
	if err != nil || string(got) != "step three\n" {
		t.Errorf("step 3 = %q, %v", got, err)
	}
	reqs = f.Requests()
	if q := reqs[len(reqs)-1].Query; q.Get("step") != "3" {
		t.Errorf("step sent = %q, want 3", q.Get("step"))
	}
	got, err = c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 1, -1, 1000)
	if err != nil || string(got) != "old attempt\n" {
		t.Errorf("attempt 1 = %q, %v", got, err)
	}
	step0, err := c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 2, 0, 1000)
	if err == nil {
		t.Errorf("step 0 has no log, got %q", step0)
	}
}
