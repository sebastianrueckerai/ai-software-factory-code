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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// flagNotRun runs the activity the workflow calls when a review or an audit failed for want of a model.
func flagNotRun(g *digestWorld, kind string, round int, reason string) {
	g.t.Helper()
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{BackgroundActivityContext: context.Background()})
	g.r.RegisterActivities(env)
	if _, err := env.ExecuteActivity(stepnames.ActivityRecordNotRun, cardID, kind, int64(9), "c1", round, reason); err != nil {
		g.t.Fatalf("RecordNotRun %s: %v", kind, err)
	}
}

func flagFlags(t *testing.T, g *digestWorld, want ...carddigest.DigestFlag) {
	t.Helper()
	if got := g.digest().Flags; !slices.Equal(got, want) {
		t.Fatalf("Flags = %v, want %v", got, want)
	}
}

// A review or an audit that failed for want of a model leaves its did-not-run row through
// the workflow's activity; the digest flags each, and a later row that ran clears its stage.
func TestTheNotRunActivitysRowFlagsTheInReviewCard(t *testing.T) {
	g := newDigest(t, 40, func(c *kernel.Task) { c.Status, c.Gate = "in-review", gateresults.GateChecks })
	g.event(10, kernel.EventSessionPushed, kernel.FactoryDecider, map[string]any{"session": "s-1", "attempt": 1})
	flagNotRun(g, policy.StageReview, 1, "litellm down")
	flagFlags(t, g, carddigest.DigestFlag{Name: "review_refused_not_run", Detail: "review: litellm down"})
	flagNotRun(g, policy.StageAudit, 2, "the audit failed: sandbox down")
	both := []carddigest.DigestFlag{{Name: "review_refused_not_run", Detail: "audit: the audit failed: sandbox down"},
		{Name: "review_refused_not_run", Detail: "review: litellm down"}}
	flagFlags(t, g, both...)
	g.event(50, kernel.EventModelReview, kernel.FactoryDecider, map[string]any{"commit": "c1", "round": 2, "verdict": "approve", "reviewed": true})
	flagFlags(t, g, both[:1]...)
	g.event(51, kernel.EventGateAudit, kernel.FactoryDecider, map[string]any{"commit": "c1", "ran": true, "verdict": gateresults.AuditClear})
	flagFlags(t, g)
}
