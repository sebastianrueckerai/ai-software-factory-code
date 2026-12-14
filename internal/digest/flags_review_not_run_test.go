package digest_test

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"

	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const flagAuditRefused = "the audit call was refused by the gateway (refused_budget): the card's budget is spent"

// flagNotRun runs the activity the workflow calls when a review or an audit failed for want of a model.
func flagNotRun(g *digestWorld, kind string, round int, reason string) {
	g.t.Helper()
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{BackgroundActivityContext: context.Background()})
	g.r.RegisterActivities(env)
	if _, err := env.ExecuteActivity(factoryd.ActivityRecordNotRun, cardID, kind, int64(9), "c1", round, reason); err != nil {
		g.t.Fatalf("RecordNotRun %s: %v", kind, err)
	}
}

func flagFlags(t *testing.T, g *digestWorld, want ...factoryd.DigestFlag) {
	t.Helper()
	if got := g.digest().Flags; !slices.Equal(got, want) {
		t.Fatalf("Flags = %v, want %v", got, want)
	}
}

// A review or an audit that failed for want of a model leaves its did-not-run row through
// the workflow's activity; the digest flags each, and a later row that ran clears its stage.
func TestTheNotRunActivitysRowFlagsTheInReviewCard(t *testing.T) {
	g := newDigest(t, 40, func(c *kernel.Task) { c.Status, c.Gate = "in-review", factoryd.GateChecks })
	g.event(10, factoryd.EventSessionPushed, factoryd.FactoryDecider, map[string]any{"session": "s-1", "attempt": 1})
	flagNotRun(g, policy.StageReview, 1, "litellm down")
	flagFlags(t, g, factoryd.DigestFlag{Name: "review_refused_not_run", Detail: "review: litellm down"})
	flagNotRun(g, policy.StageAudit, 2, "the audit failed: sandbox down")
	both := []factoryd.DigestFlag{{Name: "review_refused_not_run", Detail: "audit: the audit failed: sandbox down"},
		{Name: "review_refused_not_run", Detail: "review: litellm down"}}
	flagFlags(t, g, both...)
	g.event(50, factoryd.EventModelReview, factoryd.FactoryDecider, map[string]any{"commit": "c1", "round": 2, "verdict": "approve", "reviewed": true})
	flagFlags(t, g, both[:1]...)
	g.event(51, factoryd.EventGateAudit, factoryd.FactoryDecider, map[string]any{"commit": "c1", "ran": true, "verdict": factoryd.AuditClear})
	flagFlags(t, g)
}

// The newest model_review and gate_audit rows since the newest push each flag the in-review card
// when they did not run. A later row that ran clears its stage's, a push clears both, and a card
// out of review carries neither.
func TestReviewRefusedNotRunReadsBothRows(t *testing.T) {
	g := newDigest(t, 60, func(c *kernel.Task) { c.Status, c.Gate = "in-review", factoryd.GateChecks })
	g.event(10, factoryd.EventSessionPushed, factoryd.FactoryDecider, map[string]any{"session": "s-1", "attempt": 1})
	g.event(20, factoryd.EventModelReview, factoryd.FactoryDecider, map[string]any{"commit": "c1", "round": 1, "verdict": "", "reviewed": false,
		"reason": "model review not run: the gateway refused the call"})
	g.event(21, factoryd.EventGateAudit, factoryd.FactoryDecider, map[string]any{"commit": "c1", "ran": false, "verdict": "", "reason": flagAuditRefused})
	both := []factoryd.DigestFlag{{Name: "review_refused_not_run", Detail: "audit: " + flagAuditRefused},
		{Name: "review_refused_not_run", Detail: "review: the gateway refused the call"}}
	flagFlags(t, g, both...)

	g.line(55, "session_start", map[string]any{"session": "s-2", "model": "factory/small", "attempt": 2})
	exec(t, g.pg, `UPDATE tasks SET status = 'running', gate = '' WHERE id = $1`, cardID)
	flagFlags(t, g)
	exec(t, g.pg, `UPDATE tasks SET status = 'in-review', gate = $2 WHERE id = $1`, cardID, factoryd.GateChecks)

	g.event(30, factoryd.EventModelReview, factoryd.FactoryDecider, map[string]any{"commit": "c1", "round": 2, "verdict": "approve", "reviewed": true})
	flagFlags(t, g, both[:1]...)
	g.event(31, factoryd.EventGateAudit, factoryd.FactoryDecider, map[string]any{"commit": "c1", "ran": true, "verdict": factoryd.AuditClear})
	flagFlags(t, g)
	g.event(32, factoryd.EventGateAudit, factoryd.FactoryDecider, map[string]any{"commit": "c1", "ran": false, "verdict": "", "reason": flagAuditRefused})
	flagFlags(t, g, both[:1]...)
	g.event(40, factoryd.EventSessionPushed, factoryd.FactoryDecider, map[string]any{"session": "s-2", "attempt": 2})
	flagFlags(t, g)
}

// No wait passed its bound. The runner's clock is the real clock, a few seconds past the minute, so a
// wait "at" its bound is already over it: the cases stand one minute inside the bound, and the
// strict comparison at the bound itself is not checked.
func TestNoFlagInsideTheBound(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*kernel.Task)
		seed   func(g *digestWorld)
		now    int
	}{
		{"queued 1 h of 2 h", func(c *kernel.Task) { c.Status = "queued" }, func(g *digestWorld) {
			since := g.at(60)
			flagQueue(g, cardID, "waits on #7", &since, nil, nil)
		}, 120},
		{"queued 1 h 59 m of 2 h", func(c *kernel.Task) { c.Status = "queued" }, func(g *digestWorld) {
			since := g.at(60)
			flagQueue(g, cardID, "waits on #7", &since, nil, nil)
		}, 179},
		{"a run quiet 20 m of 30 m", nil, func(g *digestWorld) {
			g.line(40, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
		}, 60},
		{"a dependency wait of 47 h of 48 h", func(c *kernel.Task) { c.Status = "waiting-deps" }, nil, 47 * 60},
		{"a gate of 5 h of 6 h", func(c *kernel.Task) { c.Status, c.Gate = "in-review", factoryd.GateChecks }, nil, 5 * 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDigest(t, tc.now, tc.change)
			if tc.seed != nil {
				tc.seed(g)
			}
			flagFlags(t, g)
		})
	}
}
