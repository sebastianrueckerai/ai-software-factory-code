package chain_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const refusedLog = "go vet ./...\nstructure/engine-importers: cmd/x imports internal/factoryd\nstructure/state-machine: taskflow imports factoryd\nFAIL\n"

// A red head whose log holds two refusals stores two rows, and reading the
// same head again stores no more; a database that fails does not change
// the verdict.
func TestARedChecksRunStoresItsRefusalsOncePerCommit(t *testing.T) {
	r := newGateRig(t, false)
	r.cfg.Health = codehealth.NewStore(r.pg.DB())
	r.build()
	r.status("failure", check, jobPath)
	r.run(7, red(11, "check", "failure", refusedLog))
	ctx := context.Background()
	count := func(rule string) int {
		t.Helper()
		n, err := r.cfg.Health.RefusalCount(ctx, r.task, rule)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := 0; i < 2; i++ {
		if res := r.waitChecks(); res.State != activityio.ChecksFailure {
			t.Fatalf("result = %+v, want failure", res)
		}
	}
	if a, b := count("structure/engine-importers"), count("structure/state-machine"); a != 1 || b != 1 {
		t.Fatalf("rows = %d and %d after two reads of one head, want 1 and 1", a, b)
	}
	var source, commit string
	if err := r.pg.DB().QueryRowContext(ctx, `SELECT source, commit FROM structure_refusals WHERE task_id = $1 AND rule = 'structure/state-machine'`, r.task).Scan(&source, &commit); err != nil {
		t.Fatal(err)
	}
	if source != "ci" || commit != r.head {
		t.Fatalf("row = %q at %q, want ci at %q", source, commit, r.head)
	}
	if _, err := r.pg.DB().ExecContext(ctx, `DROP TABLE structure_refusals`); err != nil {
		t.Fatal(err)
	}
	if res := r.waitChecks(); res.State != activityio.ChecksFailure {
		t.Fatalf("result = %+v with a failing store, want failure", res)
	}
}
