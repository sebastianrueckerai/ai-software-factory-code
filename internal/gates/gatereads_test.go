package gates_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
)

const g4Leak = "GET https://user:pass@git.example/pulls/9: Authorization: Bearer abcdefghijklmnopqrstuvwx"

// g4Logged runs body, then answers the log lines written under it.
func g4Logged(t *testing.T, body func()) string {
	t.Helper()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	body()
	return logs.String()
}

// Every error line the criteria gate builds masks what a leaky error or
// answer carries: the URL's userinfo and the bearer value.
func TestEveryGateErrorLineMasksTheURLAndTheBearer(t *testing.T) {
	t.Run("the head read", func(t *testing.T) {
		g := g4Funded(t, 5, 5)
		g.fj.Fail(g4PullRoute, 500, g4Leak)
		got := g4Logged(t, func() { g.settle(1) })
		if !strings.Contains(got, "the criteria gate's head") || !strings.Contains(got, "[redacted]") ||
			strings.Contains(got, "user:pass") || strings.Contains(got, "abcdefghijklmnopqrstuvwx") {
			t.Errorf("log = %q, want the head read's line with the userinfo and the bearer masked", got)
		}
	})
	t.Run("the raise", func(t *testing.T) {
		g := g4Funded(t, 5, 5)
		exec(t, g.pg, `CREATE OR REPLACE FUNCTION g4_leak() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION '`+g4Leak+`'; END $$ LANGUAGE plpgsql`)
		exec(t, g.pg, `CREATE TRIGGER g4_leak BEFORE INSERT ON events FOR EACH ROW WHEN (NEW.kind = 'card_funded') EXECUTE FUNCTION g4_leak()`)
		t.Cleanup(func() { _, _ = g.pg.DB().ExecContext(context.Background(), `DROP TRIGGER IF EXISTS g4_leak ON events`) })
		got := g4Logged(t, func() { g.settle(1) })
		if !strings.Contains(got, "fund the criteria gate") || strings.Contains(got, "user:pass") || strings.Contains(got, "abcdefghijklmnopqrstuvwx") {
			t.Errorf("log = %q, want the raise's line with the userinfo and the bearer masked", got)
		}
	})
}

// The gate waits, and no ask opens, while a read its decision rests on fails;
// and a plan whose close row stands gets neither a gate nor an ask.
func TestTheGateWaitsOnAFailedRead(t *testing.T) {
	t.Run("the verdict rows read fails", func(t *testing.T) {
		g := g4Funded(t, 5, 5)
		exec(t, g.pg, `ALTER TABLE criteria_verdicts RENAME COLUMN source TO source_g4`)
		t.Cleanup(func() {
			_, _ = g.pg.DB().ExecContext(context.Background(), `ALTER TABLE criteria_verdicts RENAME COLUMN source_g4 TO source`)
		})
		got := g4Logged(t, func() { g.settle(2) })
		if len(g.outcomes()) != 0 || len(g.pending()) != 0 || g.closed() != 0 {
			t.Errorf("outcomes %v, pending %+v, closes %d; want neither a run nor an ask", g.outcomes(), g.pending(), g.closed())
		}
		if !strings.Contains(got, "plan t-plan: the close check: ") {
			t.Errorf("log = %q, want the close check's line for the failed read", got)
		}
	})
	t.Run("a plan_closed row stands", func(t *testing.T) {
		g := g4Funded(t, 5, 5)
		g.record(g4Plan, "plan_closed", g4At(12, 0), map[string]any{"criteria": 2})
		g.settle(2)
		if len(g.outcomes()) != 0 || len(g.pending()) != 0 || g.closed() != 1 {
			t.Errorf("outcomes %v, pending %+v, closes %d; want neither a gate nor an ask", g.outcomes(), g.pending(), g.closed())
		}
	})
}
