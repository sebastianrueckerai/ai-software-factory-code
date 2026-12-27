package digest_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// proofHeld writes the queue reason and the time it has held since onto the card.
func (g *digestWorld) proofHeld(reason string, since time.Time) {
	g.t.Helper()
	exec(g.t, g.pg, `UPDATE tasks SET queue_reason = $2, queue_since = $3 WHERE id = $1`, cardID, reason, since)
}

// The owned wait is read through the flag a wait over its bound raises: wait_over_bound names the wait's kind
// and since when. The old test read the wait itself, which no exported name returns; a wait under its bound
// raises no flag, so a case that wants a wait held under its bound proves it by the time it chose: just past
// the bound of the wait a row of an earlier kind would own.
// Each row of the owned wait, read just past its bound, is taken in order. The first row that holds wins, a
// failed merge's retry before its gate, and a rung's step only on a card no earlier row holds.
func TestTheOwnedWaitTakesTheFirstRowThatHolds(t *testing.T) {
	inReview := func(gate string) func(*kernel.Task) {
		return func(c *kernel.Task) { c.Status, c.Gate = "in-review", gate }
	}
	moved := func(m int, status, gate string) func(g *digestWorld) {
		return func(g *digestWorld) {
			g.event(m, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": status, "gate": gate})
		}
	}
	queued := func(g *digestWorld, reason string) { g.proofHeld(reason, g.at(60)) }
	rungStep := func(status string, rung, due int) func(g *digestWorld) {
		return func(g *digestWorld) {
			g.line(40, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
			id := g.caseRow(cases.Case{TaskID: cardID, Kind: casekinds.CaseMonitorFlag, StateKey: "k1", Status: status, OpenedAt: g.at(10)})
			dueAt := g.at(due)
			g.caseStep(cases.CaseStep{CaseID: id, Rung: rung, StartedAt: g.at(10), Outcome: cases.StepInProgress, DueAt: &dueAt})
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*kernel.Task)
		seed   func(g *digestWorld)
		at     int
		flags  []carddigest.DigestFlag
	}{
		{"queued with a reason", func(c *kernel.Task) { c.Status = "queued" }, func(g *digestWorld) { queued(g, "waits on #7") }, 90, nil},
		{"queued with no reason", func(c *kernel.Task) { c.Status = "queued" }, nil, 90, nil},
		{"waiting on dependencies", func(c *kernel.Task) { c.Status = "waiting-deps" }, moved(10, "waiting-deps", gateresults.GateDependencies), 48*60 + 11,
			[]carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "dependency since @10"}}},
		{"in a gate with no gate time of its own", inReview(gateresults.GateReview), func(g *digestWorld) {
			exec(g.t, g.pg, `UPDATE tasks SET gate_since = NULL WHERE id = $1`, cardID)
			moved(30, "in-review", gateresults.GateReview)(g)
		}, 6*60 + 31,
			[]carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "gate since @30"}}},
		{"in a gate since its own start", inReview(gateresults.GateReview), func(g *digestWorld) {
			exec(g.t, g.pg, `UPDATE tasks SET gate_since = $2 WHERE id = $1`, cardID, g.at(40))
			moved(30, "in-review", gateresults.GateChecks)(g)
		}, 6*60 + 41, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "gate since @40"}}},
		{"at the approval", inReview(gateresults.GateApproval), moved(30, "in-review", gateresults.GateApproval), 6*60 + 31, nil},
		{"a failed merge with its retry pending", inReview(gateresults.GateMerge), func(g *digestWorld) {
			moved(30, "in-review", gateresults.GateMerge)(g)
			g.line(50, "merge_failed", map[string]any{"pr": 12, "commit": "c1", "error": "forgejo is down"})
		}, 111, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "merge_retry since @50"}}},
		{"a failed merge a later step followed", inReview(gateresults.GateMerge), func(g *digestWorld) {
			moved(30, "in-review", gateresults.GateMerge)(g)
			g.line(50, "merge_failed", map[string]any{"pr": 12, "commit": "c1", "error": "forgejo is down"})
			g.line(55, "queue_turn", map[string]any{"pr": 12})
		}, 111, nil},
		{"a provider refusal", nil, func(g *digestWorld) {
			g.session(10, 12, 1, string(activityio.OutcomeProviderRefused))
			g.line(12, cardfaces.StepProviderRefused, map[string]any{"status": 529, "reason": "overloaded", "backoff_s": 120})
		}, 45, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "provider_backoff since @14"}}},
		{"a quiet run", nil, func(g *digestWorld) {
			g.line(20, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
		}, 51, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "run_quiet since @20"}}},
		{"queued and never started while no node has room", func(c *kernel.Task) { c.Status = "queued" }, func(g *digestWorld) {
			queued(g, "waits for a node: a session needs 4Gi of memory, and no node has it free. 3 checks and 2 sessions hold the nodes.")
		}, 90 * 24 * 60, nil},
		{"queued while its next session waits for a node", func(c *kernel.Task) { c.Status = "queued" },
			func(g *digestWorld) { queued(g, sessionfacts.NodeWaitReason+"no node has 4Gi of memory free") }, 90 * 24 * 60, nil},
		{"in review while its gate's pod waits for a node", inReview(gateresults.GateCriteria),
			func(g *digestWorld) { queued(g, sessionfacts.NodeWaitReason+"no node has 4Gi of memory free") }, 90 * 24 * 60, nil},
		{"a run that moves", nil, func(g *digestWorld) {
			g.line(40, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
		}, 60, nil},
		{"a run with no step that answers", nil, func(g *digestWorld) {
			g.line(20, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
			g.spend(g.at(45), 0.01)
		}, 51, nil},
		{"a run whose last answer is older than the bound", nil, func(g *digestWorld) {
			moved(5, "running", gateresults.GateSession)(g)
			g.line(10, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
			g.spend(g.at(4*60+29), 0.01)
		}, 5 * 60, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "run_quiet since @269"}}},
		{"a rung's step past its due", nil, rungStep(cases.CaseOpen, 1, 45), 46, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "rung_answer since @10"}}},
		{"a rung's step past a due inside the bound", nil, rungStep(cases.CaseOpen, 1, 20), 21,
			[]carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "rung_answer since @10"}}},
		{"a rung's step not yet due", nil, rungStep(cases.CaseOpen, 1, 50), 46, nil},
		{"a rung's step on a case that ended", nil, rungStep(cases.CaseResolved, 1, 45), 46, nil},
		{"the human's step past its due", nil, func(g *digestWorld) {
			rungStep(cases.CaseAtHuman, 3, 45)(g)
			var id int64
			if err := g.pg.DB().QueryRowContext(g.t.Context(), `SELECT id FROM cases WHERE task_id = $1`, cardID).Scan(&id); err != nil {
				g.t.Fatal(err)
			}
			ended := g.at(6)
			g.caseStep(cases.CaseStep{CaseID: id, Rung: 2, StartedAt: g.at(5), EndedAt: &ended, Outcome: cases.StepHandedUp})
		}, 46, nil},
		{"a rung's step past its due on a queued card", func(c *kernel.Task) { c.Status = "queued" }, func(g *digestWorld) {
			queued(g, "waits on #7")
			rungStep(cases.CaseAtHuman, 1, 45)(g)
		}, 46, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDigest(t, tc.at, tc.change)
			if tc.seed != nil {
				tc.seed(g)
			}
			if got, want := g.digest().Flags, g.clocked(tc.flags); !slices.Equal(got, want) {
				t.Fatalf("Flags = %v, want %v", got, want)
			}
		})
	}
}
