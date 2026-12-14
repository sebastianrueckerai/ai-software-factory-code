package digest_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// refusedCall is a gateway call of the card at time at that the gateway refused with decision.
func (g *digestWorld) refusedCall(at time.Time, decision string) {
	g.t.Helper()
	exec(g.t, g.pg, `INSERT INTO audit (ts, task_id, decision, reason, model_alias) VALUES ($1, $2, $3, '', 'small')`, at, cardID, decision)
}

func TestADigestFoldsSessionsWhoseCostsDiffer(t *testing.T) {
	g := newDigest(t, 60, nil)
	g.session(5, 10, 2, "no_push")
	g.session(15, 20, 3, "no_push")
	g.spend(g.at(6), 0.10)
	g.spend(g.at(16), 0.20)
	want := "   2 +0:05   session 2 small        → no push ×2, 0.30 EUR, 2 calls\n"
	if got := g.digest().Render(); !strings.Contains(got, want) {
		t.Fatalf("Render =\n%s\nwant the line\n%s", got, want)
	}
}

// A session with no end before another session costs up to the next
// one's start: the row at +25 is the second session's alone.
func TestADigestBoundsASessionWithNoEndAtTheNextStart(t *testing.T) {
	g := newDigest(t, 60, nil)
	g.line(10, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
	g.session(20, 30, 2, "no_push")
	g.spend(g.at(12), 0.10)
	g.spend(g.at(25), 0.20)
	d := g.digest()
	first, second := d.Steps[1], d.Steps[2]
	if first.Ref.Session != "s-1" || first.Outcome != "no end" || first.CostEUR != 0.10 {
		t.Fatalf("first session = %+v, want s-1 with no end at 0.10 EUR", first)
	}
	if second.Ref.Session != "s-2-20" || second.CostEUR != 0.20 {
		t.Fatalf("second session = %+v, want s-2-20 at 0.20 EUR", second)
	}
}

func TestADigestFlagsAGrantThatBoughtNothing(t *testing.T) {
	bought := []factoryd.DigestFlag{{Name: "grant_bought_nothing", Detail: "session 4"}}
	answer := func(g *digestWorld) {
		g.event(10, factoryd.EventQuestionAnswered, "sebastian", map[string]any{"answer": "Grant one session"})
	}
	for _, tc := range []struct {
		name   string
		budget float64
		seed   func(g *digestWorld)
		want   []factoryd.DigestFlag
	}{
		{"an answer", 5, func(g *digestWorld) {
			answer(g)
			g.session(11, 20, 4, "no_push")
			g.spend(g.at(12), 0.05)
		}, bought},
		{"a granted session", 5, func(g *digestWorld) {
			g.event(10, factoryd.EventSessionGranted, "sebastian", map[string]any{"comment": 27002})
			g.session(11, 20, 4, "escalate")
			g.spend(g.at(12), 0.05)
		}, bought},
		{"a fund", 6, func(g *digestWorld) {
			g.event(10, factoryd.EventCardFunded, "sebastian", map[string]any{"amount_eur": 1.0, "from_eur": 5.0, "to_eur": 6.0})
			g.session(11, 20, 4, "no_push")
			g.spend(g.at(12), 0.05)
		}, bought},
		{"a later push", 5, func(g *digestWorld) {
			answer(g)
			g.session(11, 20, 4, "no_push")
			g.spend(g.at(12), 0.05)
			g.session(21, 30, 5, "pushed")
			g.spend(g.at(22), 0.05)
		}, nil},
		{"a session whose pod never started", 5, func(g *digestWorld) {
			answer(g)
			g.session(11, 20, 4, string(factoryd.OutcomeNotStarted))
		}, nil},
		{"a session a cap refused", 5, func(g *digestWorld) {
			g.event(10, factoryd.EventSessionGranted, "sebastian", map[string]any{"comment": 27002})
			g.session(11, 20, 4, "escalate")
			g.refusedCall(g.at(12), policy.RefusedProjectCap)
		}, nil},
		{"a session cut before its first call, then one that ran", 5, func(g *digestWorld) {
			answer(g)
			g.session(11, 20, 4, "no_push")
			g.session(21, 30, 5, "no_push")
			g.spend(g.at(22), 0.05)
		}, []factoryd.DigestFlag{{Name: "grant_bought_nothing", Detail: "session 5"}}},
		{"a report session that filed its report, then a planner session that runs", 6, func(g *digestWorld) {
			g.event(10, factoryd.EventCardFunded, factoryd.FactoryDecider, map[string]any{"amount_eur": 1.0, "from_eur": 5.0, "to_eur": 6.0})
			g.line(11, "session_start", map[string]any{"session": "s-map", "model": "factory/small", "mode": "report", "role": "repo-map"})
			g.line(20, "session_end", map[string]any{"session": "s-map", "model": "factory/small", "mode": "report", "role": "repo-map",
				"outcome": "reported", "summary": "the map", "started": g.at(11).Format(time.RFC3339)})
			g.spend(g.at(12), 0.01)
			g.line(21, "session_start", map[string]any{"session": "s-spec", "model": "factory/big", "mode": "report", "role": "planner-spec"})
		}, nil},
		{"no run of three sessions without a push when one never ran", 5, func(g *digestWorld) {
			g.session(11, 20, 4, "no_push")
			g.spend(g.at(12), 0.05)
			g.session(21, 30, 5, "no_push")
			g.session(31, 40, 6, "no_push")
			g.spend(g.at(32), 0.05)
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDigest(t, 45, func(c *kernel.Task) { c.BudgetEUR = tc.budget })
			tc.seed(g)
			if got := g.digest().Flags; !slices.Equal(got, tc.want) {
				t.Fatalf("Flags = %v, want %v", got, tc.want)
			}
		})
	}
}

// planAnswer is a digest world whose t1410 is a plan that holds revision 1, the human's answer to
// its question at +0:10, and the planner's session after it, ended with outcome: the answer is the
// grant, and what the session bought shows in whether it filed a revision.
func planAnswer(t *testing.T, outcome string) *digestWorld {
	t.Helper()
	g := newDigest(t, 45, func(c *kernel.Task) { c.Track = policy.TrackPlan })
	if err := g.pg.SetPlanName(t.Context(), cardID, "session-metrics"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.AddPlanRevision(t.Context(), cardID, mustJSON(factoryd.Plan{}), "r1"); err != nil {
		t.Fatal(err)
	}
	g.event(10, factoryd.EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": 1, "index": 0, "answer": "Keep the table"})
	g.session(13, 20, 0, outcome)
	g.spend(g.at(14), 0.05)
	return g
}

// A plan's grant closes on the revision a planner's session filed, as a
// direct card's closes on a push, also after a planner session that filed
// nothing, and the revision stands on the digest as a step. A planner
// session that files nothing leaves the grant open.
func TestADigestCountsAFiledRevisionAsTheGrantsResult(t *testing.T) {
	t.Run("a revision closes the grant", func(t *testing.T) {
		filed := planAnswer(t, "no_report")
		filed.session(21, 25, 1, "reported")
		filed.spend(filed.at(22), 0.05)
		filed.line(26, "plan_revision", map[string]any{"revision": 2, "cards": 3, "sha256": "5e4b081"})
		d := filed.digest()
		if len(d.Flags) != 0 {
			t.Fatalf("Flags after the planner's session filed revision 2 = %v, want none", d.Flags)
		}
		want := "#1410 · plan #1410 session-metrics · budget 5.00 spent 0.00 holds 0.00 EUR · slot held · running\n" +
			"   1 +0:00   filed by webhook       → direct card\n" +
			"   2 +0:10   answer by sebastian    → Keep the table\n" +
			"   3 +0:13   session 0 small        → no report, 0.05 EUR, 1 call\n" +
			"   4 +0:21   session 1 small        → reported, 0.05 EUR, 1 call\n" +
			"   5 +0:26   revision               → revision 2, 3 cards\n" +
			"flags: none\n"
		if got := d.Render(); got != want {
			t.Fatalf("Render =\n%s\nwant\n%s", got, want)
		}
	})
	t.Run("a planner session that filed nothing leaves it open", func(t *testing.T) {
		want := []factoryd.DigestFlag{{Name: "grant_bought_nothing", Detail: "session 0"}}
		if got := planAnswer(t, "no_report").digest().Flags; !slices.Equal(got, want) {
			t.Fatalf("Flags after a planner session that filed nothing = %v, want %v", got, want)
		}
	})
}
