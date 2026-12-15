package roll_test

import (
	"context"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// rtTask files a roll task row in status.
func (w *rtWorld) rtTask(id, source, status string) {
	w.t.Helper()
	t := kernel.Task{ID: id, Repository: rtCode, Kind: "agent", Track: "direct", Source: source, Status: status, Objective: "o " + id}
	if source == kernel.SourceRollFailed || source == kernel.SourceRollRefused {
		t.Kind, t.Track = "human", ""
	}
	err := w.store.CreateTask(context.Background(), t)
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *rtWorld) rtSetStatus(id, status string) {
	w.t.Helper()
	if _, err := w.store.DB().ExecContext(context.Background(), `UPDATE tasks SET status = $2, finished_at = now() WHERE id = $1`, id, status); err != nil {
		w.t.Fatal(err)
	}
}

func (w *rtWorld) rtReq(sha string, run int64, state, task string) factoryd.RollRequest {
	w.t.Helper()
	r := factoryd.RollRequest{SHA: sha, Repository: rtCode, RunID: run, State: state, TaskID: task, PRs: []int64{3}, Changes: map[string]string{"factoryd": "sha256:aa"}, Summary: "roll " + sha}
	if err := w.store.InsertRollRequest(context.Background(), r); err != nil {
		w.t.Fatal(err)
	}
	return r
}
