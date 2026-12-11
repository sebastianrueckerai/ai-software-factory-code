package gates_test

import (
	"context"
	"testing"
)

// The run's re-checks: a plan closed during the pull request read gets no
// raise and no run; one closed during the raise gets no run.
func TestAPlanClosedMidReadGetsNoRaiseAndNoRun(t *testing.T) {
	t.Run("during the pull request read", func(t *testing.T) {
		g := g4Funded(t, 5, 5)
		g.fj.Before(g4PullRoute, func(int) { g.closePlan() })
		g.settle(1)
		if len(g.outcomes()) != 0 || g.budget("t-int") != 5 {
			t.Errorf("outcomes %v, budget %.2f; want no run and no raise", g.outcomes(), g.budget("t-int"))
		}
	})
	t.Run("during the raise", func(t *testing.T) {
		g := g4Funded(t, 5, 5)
		exec(t, g.pg, `CREATE OR REPLACE FUNCTION g4_close_plan() RETURNS trigger AS $$ BEGIN
			UPDATE tasks SET status = 'closed', finished_at = now() WHERE id = 't-plan'; RETURN NEW; END $$ LANGUAGE plpgsql`)
		exec(t, g.pg, `CREATE TRIGGER g4_close_plan AFTER INSERT ON events FOR EACH ROW WHEN (NEW.kind = 'card_funded') EXECUTE FUNCTION g4_close_plan()`)
		t.Cleanup(func() {
			_, _ = g.pg.DB().ExecContext(context.Background(), `DROP TRIGGER IF EXISTS g4_close_plan ON events`)
		})
		g.settle(1)
		if got := g.ran(); len(got) != 0 || g.budget("t-int") != 5.4 {
			t.Errorf("outcomes %v, budget %.2f; want no run and the raise kept", got, g.budget("t-int"))
		}
	})
}
