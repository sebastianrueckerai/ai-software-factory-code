package planning_test

import (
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
	w.setStatus("t-plan", "done")
	return w
}

// roundsReplans are the timeline's replan steps as origin, revision and round.
func (w *world) roundsReplans() []string {
	w.t.Helper()
	var out []string
	for _, m := range w.stepsOf("t-plan", "replan") {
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
