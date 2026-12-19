package chain_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const refusedLog = "2026-12-19T10:00:00.1Z go vet ./...\n2026-12-19T10:00:00.2Z structure/engine-importers: only the listed packages import the engine (decision 0001). Import the part.\n" +
	"2026-12-19T10:00:00.3Z   cmd/x imports internal/factoryd\n2026-12-19T10:00:00.4Z structure/state-machine: s (decision 0001). Act.\n" +
	"2026-12-19T10:00:00.5Z   taskflow imports factoryd\n2026-12-19T10:00:00.6Z FAIL\n"

// A red head whose log holds two refusals stores two rows, each with the
// lines of its places, and reading the same head again stores no more. A
// database that fails does not change the verdict.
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
	var source, commit, text string
	if err := r.pg.DB().QueryRowContext(ctx, `SELECT source, commit, text FROM structure_refusals WHERE task_id = $1 AND rule = 'structure/state-machine'`, r.task).Scan(&source, &commit, &text); err != nil {
		t.Fatal(err)
	}
	if want := "structure/state-machine: s (decision 0001). Act.\n  taskflow imports factoryd"; source != "ci" || commit != r.head || text != want {
		t.Fatalf("row = %q at %q with %q, want ci at %q with %q", source, commit, text, r.head, want)
	}
	if _, err := r.pg.DB().ExecContext(ctx, `DROP TABLE structure_refusals`); err != nil {
		t.Fatal(err)
	}
	if res := r.waitChecks(); res.State != activityio.ChecksFailure {
		t.Fatalf("result = %+v with a failing store, want failure", res)
	}
}
