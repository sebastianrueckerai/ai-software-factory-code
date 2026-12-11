package planning_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// roundsDoneWorld is roundsWorld whose first round is merged and whose
// plan card is done, as the planner's run left it before its next round:
// sebastian alone writes the repository.
func roundsDoneWorld(t *testing.T) *world {
	t.Helper()
	w := roundsWorld(t)
	w.withCompletion()
	w.runner.Writes = func(_ context.Context, repository, login string) (bool, error) {
		return repository == repo && login == "sebastian", nil
	}
	w.roundsMergeFirstRound()
	w.roundsSet("t-plan", "done")
	return w
}

// roundsSet puts task id in status, finished when it is final.
func (w *world) roundsSet(id, status string) {
	w.t.Helper()
	q := `UPDATE tasks SET status = $2, finished_at = now() WHERE id = $1`
	if status == "queued" || status == "running" {
		q = `UPDATE tasks SET status = $2, finished_at = NULL WHERE id = $1`
	}
	if _, err := w.pg.DB().ExecContext(context.Background(), q, id, status); err != nil {
		w.t.Fatal(err)
	}
}

// roundsSteps are the rows of t-plan's timeline named step.
func (w *world) roundsSteps(step string) []map[string]any {
	w.t.Helper()
	tl, err := w.objects.Get(context.Background(), "sessions/t-plan/timeline.jsonl")
	if err != nil {
		w.t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range bytes.Split(tl, []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["step"] == step {
			out = append(out, m)
		}
	}
	return out
}

// roundsReplans are the timeline's replan steps as origin, revision and round.
func (w *world) roundsReplans() []string {
	w.t.Helper()
	var out []string
	for _, m := range w.roundsSteps("replan") {
		b, _ := json.Marshal(map[string]any{"origin": m["origin"], "revision": m["revision"], "round": m["round"]})
		out = append(out, string(b))
	}
	return out
}

const roundsRoundTwoStep = `{"origin":"round","revision":1,"round":2}`

// roundsReopens are the workflow reopens asked for, as "<id> reopen <signal>".
func (w *world) roundsReopens() []string {
	var out []string
	for _, s := range w.wf.startedIDs() {
		if strings.Contains(s, " reopen") {
			out = append(out, s)
		}
	}
	return out
}
