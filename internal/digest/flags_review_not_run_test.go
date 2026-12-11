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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const u2AuditRefused = "the audit call was refused by the gateway (refused_budget): the card's budget is spent"

// u2NotRun runs the activity the workflow calls when a review or an audit failed for want of a model.
func u2NotRun(g *digestWorld, kind string, round int, reason string) {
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

func u2Flags(t *testing.T, g *digestWorld, want ...factoryd.DigestFlag) {
	t.Helper()
	if got := g.digest().Flags; !slices.Equal(got, want) {
		t.Fatalf("Flags = %v, want %v", got, want)
	}
}

// A review or an audit that failed for want of a model leaves its did-not-run row through
// the workflow's activity; the digest flags each, and a later row that ran clears its stage.
func TestTheNotRunActivitysRowFlagsTheInReviewCard(t *testing.T) {
	g := newDigest(t, 40, func(c *factoryd.Task) { c.Status, c.Gate = "in-review", factoryd.GateChecks })
	g.event(10, factoryd.EventSessionPushed, factoryd.FactoryDecider, map[string]any{"session": "s-1", "attempt": 1})
	u2NotRun(g, policy.StageReview, 1, "litellm down")
	u2Flags(t, g, factoryd.DigestFlag{Name: "review_refused_not_run", Detail: "review: litellm down"})
	u2NotRun(g, policy.StageAudit, 2, "the audit failed: sandbox down")
	both := []factoryd.DigestFlag{{Name: "review_refused_not_run", Detail: "audit: the audit failed: sandbox down"},
		{Name: "review_refused_not_run", Detail: "review: litellm down"}}
	u2Flags(t, g, both...)
	g.event(50, factoryd.EventModelReview, factoryd.FactoryDecider, map[string]any{"commit": "c1", "round": 2, "verdict": "approve", "reviewed": true})
	u2Flags(t, g, both[:1]...)
	g.event(51, factoryd.EventGateAudit, factoryd.FactoryDecider, map[string]any{"commit": "c1", "ran": true, "verdict": factoryd.AuditClear})
	u2Flags(t, g)
}

// The newest model_review and gate_audit rows since the newest push each flag the in-review card
// when they did not run. A later row that ran clears its stage's, a push clears both, and a card
// out of review carries neither.
func TestReviewRefusedNotRunReadsBothRows(t *testing.T) {
	g := newDigest(t, 60, func(c *factoryd.Task) { c.Status, c.Gate = "in-review", factoryd.GateChecks })
	g.event(10, factoryd.EventSessionPushed, factoryd.FactoryDecider, map[string]any{"session": "s-1", "attempt": 1})
	g.event(20, factoryd.EventModelReview, factoryd.FactoryDecider, map[string]any{"commit": "c1", "round": 1, "verdict": "", "reviewed": false,
		"reason": "model review not run: the gateway refused the call"})
	g.event(21, factoryd.EventGateAudit, factoryd.FactoryDecider, map[string]any{"commit": "c1", "ran": false, "verdict": "", "reason": u2AuditRefused})
	both := []factoryd.DigestFlag{{Name: "review_refused_not_run", Detail: "audit: " + u2AuditRefused},
		{Name: "review_refused_not_run", Detail: "review: the gateway refused the call"}}
	u2Flags(t, g, both...)

	g.line(55, "session_start", map[string]any{"session": "s-2", "model": "factory/small", "attempt": 2})
	exec(t, g.pg, `UPDATE tasks SET status = 'running', gate = '' WHERE id = $1`, cardID)
	u2Flags(t, g)
	exec(t, g.pg, `UPDATE tasks SET status = 'in-review', gate = $2 WHERE id = $1`, cardID, factoryd.GateChecks)

	g.event(30, factoryd.EventModelReview, factoryd.FactoryDecider, map[string]any{"commit": "c1", "round": 2, "verdict": "approve", "reviewed": true})
	u2Flags(t, g, both[:1]...)
	g.event(31, factoryd.EventGateAudit, factoryd.FactoryDecider, map[string]any{"commit": "c1", "ran": true, "verdict": factoryd.AuditClear})
	u2Flags(t, g)
	g.event(32, factoryd.EventGateAudit, factoryd.FactoryDecider, map[string]any{"commit": "c1", "ran": false, "verdict": "", "reason": u2AuditRefused})
	u2Flags(t, g, both[:1]...)
	g.event(40, factoryd.EventSessionPushed, factoryd.FactoryDecider, map[string]any{"session": "s-2", "attempt": 2})
	u2Flags(t, g)
}

// No wait passed its bound: each is inside it or at it.
func TestNoFlagInsideTheBound(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*factoryd.Task)
		seed   func(g *digestWorld)
		now    int
	}{
		{"queued 1 h of 2 h", func(c *factoryd.Task) { c.Status = "queued" }, func(g *digestWorld) {
			since := g.at(60)
			u2Queue(g, cardID, "waits on #7", &since, nil, nil)
		}, 120},
		{"queued 1 h 59 m of 2 h", func(c *factoryd.Task) { c.Status = "queued" }, func(g *digestWorld) {
			since := g.at(60)
			u2Queue(g, cardID, "waits on #7", &since, nil, nil)
		}, 179},
		{"a run quiet 20 m of 30 m", nil, func(g *digestWorld) {
			g.line(40, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
		}, 60},
		{"a dependency wait of 47 h of 48 h", func(c *factoryd.Task) { c.Status = "waiting-deps" }, nil, 47 * 60},
		{"a gate of 5 h of 6 h", func(c *factoryd.Task) { c.Status, c.Gate = "in-review", factoryd.GateChecks }, nil, 5 * 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDigest(t, tc.now, tc.change)
			if tc.seed != nil {
				tc.seed(g)
			}
			u2Flags(t, g)
		})
	}
}
