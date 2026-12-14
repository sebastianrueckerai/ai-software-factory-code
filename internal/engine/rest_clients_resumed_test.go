package engine_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A resumed card of a project at its bound can take no slot, so it is ahead
// of no card of another project: that project's queued card starts.
func TestAResumedCardOfAFullProjectBlocksNoOtherProject(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t, 1, nil)
	at := time.Now()
	w.task(kernel.Task{ID: "rb", Kind: "agent", Track: "direct", Repository: repo, Status: "running", CreatedAt: at, IssueNumber: 1})
	w.task(kernel.Task{ID: "wb", Kind: "agent", Track: "direct", Repository: repo, Status: "queued", CreatedAt: at, IssueNumber: 2})
	w.task(kernel.Task{ID: "qa", Kind: "agent", Track: "direct", Repository: "a/app", Status: "queued", CreatedAt: at, IssueNumber: 1})
	if err := w.pg.SetAdmitted(ctx, "rb"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET resumed_at = now() WHERE id = 'wb'`); err != nil {
		t.Fatal(err)
	}
	b := factoryd.BoundedWorkflows{Workflows: w.flows, Store: w.pg, Policy: func() policy.Tree {
		return policy.Tree{Projects: map[string]policy.ProjectConfig{
			"demo": {Repository: repo, WorkInProgress: 1}, "a": {Repository: "a/app", WorkInProgress: 1}}}
	}}
	if err := b.Start(ctx, "qa"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.flows.started, []string{"qa"}) {
		t.Fatalf("starts = %v, want qa: demo is at its own bound, so wb takes no slot ahead of it", w.flows.started)
	}
}
