package planning_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// stagesDoneWorld is stagesWorld whose first stage is merged and whose
// plan card is done, as the planner's run left it: sebastian alone writes
// the repository.
func stagesDoneWorld(t *testing.T) *world {
	t.Helper()
	w := stagesWorld(t)
	w.withCompletion()
	w.runner.Writes = func(_ context.Context, repository, login string) (bool, error) {
		return repository == repo && login == "sebastian", nil
	}
	w.stagesMergeFirstStage()
	w.setStatus("t-plan", "done")
	return w
}

// stagesReplans are the timeline's replan steps as origin, revision and stage.
func (w *world) stagesReplans() []string {
	w.t.Helper()
	var out []string
	for _, m := range w.stepsOf("t-plan", "replan") {
		b, _ := json.Marshal(map[string]any{"origin": m["origin"], "revision": m["revision"], "stage": m["stage"]})
		out = append(out, string(b))
	}
	return out
}

// stagesReopens are the workflow reopens asked for, as "<id> reopen <signal>".
func (w *world) stagesReopens() []string {
	var out []string
	for _, s := range w.wf.startedIDs() {
		if strings.Contains(s, " reopen") {
			out = append(out, s)
		}
	}
	return out
}
