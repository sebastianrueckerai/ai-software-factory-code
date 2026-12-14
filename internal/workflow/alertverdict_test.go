package workflow_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A card that ends with its pull request merged judges the SigNoz alert it
// fixed real; one that ends because the alert's issue was closed unmerged
// judges it noise; one whose merge state is unknown, or that gave up, judges it nothing.
func TestTheEndOfAnAlertsCardJudgesItsAlert(t *testing.T) {
	for _, tc := range []struct{ final, reason, want string }{
		{"done", "pull request merged", factoryd.VerdictReal},
		{"failed", factoryd.ReasonIssueClosed + " without merge", factoryd.VerdictNoise},
		{"failed", factoryd.ReasonIssueClosed + factoryd.ReasonMergeUnknown + ": boom", factoryd.VerdictUnjudged},
		{"failed", "attempts exhausted", factoryd.VerdictUnjudged},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			g := newCardWorld(t, nil)
			if _, err := g.pg.InsertAlert(context.Background(), factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "5xx", TaskID: cardID, Fingerprint: "fp1"}); err != nil {
				t.Fatal(err)
			}
			if _, err := g.runActErr(factoryd.ActivityFinish, cardID, tc.final, tc.reason); err != nil {
				t.Fatalf("Finish: %v", err)
			}
			var got string
			if err := g.pg.DB().QueryRowContext(context.Background(), `SELECT COALESCE(verdict, '') FROM alerts WHERE task_id = $1`, cardID).Scan(&got); err != nil || got != tc.want {
				t.Fatalf("verdict %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
