package gates_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

func TestTheMigrationGateFlagsTheMigrationsForAHuman(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1InGate(r, gateresults.GateMigration)
	from := time.Now()
	if _, err := r.activity(t.Context(), stepnames.ActivityGateMigration, r.task, r.pr, []string{"internal/factoryd/migrations/0016_x.sql"}); err != nil {
		t.Fatal(err)
	}
	g1Started(r, "gate_migration", from)
	c := r.comments()
	if len(c) != 1 || !strings.Contains(c[0], "schema migration: human review required") || !strings.Contains(c[0], "0016_x.sql") {
		t.Fatalf("comments = %q", c)
	}
	if step := r.timelineStep("gate_migration"); step["pr"] != float64(r.pr) {
		t.Fatalf("step = %v", step)
	}
}
