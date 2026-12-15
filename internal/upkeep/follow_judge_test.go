package upkeep_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func followAlertAt(source, namespace string, at time.Time, extra map[string]any) factoryd.Alert {
	d := map[string]any{"namespace": namespace, "starts_at": at.UTC().Format(time.RFC3339)}
	for k, v := range extra {
		d[k] = v
	}
	return factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: source, Detail: d}
}

// Each check of the judgment fails it with its own text. A red chain is
// TestAMergedMoveWhoseJudgmentFailsIsRevertedAndOneCardTellsIt's, and which
// state of a status or run is red or pending is the chain poller's.
func TestAJudgmentThatFindsAFaultNamesWhatFailedWithItsText(t *testing.T) {
	for name, tc := range map[string]struct {
		setup  func(r *followRig, landed factoryd.FollowLanded)
		status []followStatus
		want   func(merge string) string
	}{
		"a status that stays pending": {status: []followStatus{{"flux/flux-system", "success", ""}, {"flux/platform", "pending", ""}}, want: func(m string) string {
			return "the chain is not green on the merge commit " + m + " within 30m0s: required context flux/platform: pending"
		}},
		"a dependency probe": {status: followFluxGreen, setup: func(r *followRig, _ factoryd.FollowLanded) { r.setProbe("openbao: sealed") },
			want: func(string) string { return "a dependency does not answer: openbao: sealed" }},
		"the model call": {status: followFluxGreen, setup: func(r *followRig, _ factoryd.FollowLanded) { r.gateway.Store(503) },
			want: func(string) string { return "the small model class does not answer through the gateway: " }},
		"an alert in the settle time": {status: followFluxGreen, setup: func(r *followRig, landed factoryd.FollowLanded) {
			r.alerts.set(followAlertAt("5xx rate above 5 %", "platform", landed.At.Add(5*time.Minute), map[string]any{"summary": "5xx at 7 %"}))
		}, want: func(string) string {
			return "the alert “5xx rate above 5 %” of namespace platform fired after the merge: 5xx at 7 %"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r, in := followOpened(t, followBehind())
			r.statuses(tc.status, nil)
			var during func(factoryd.FollowLanded)
			if tc.setup != nil {
				during = func(landed factoryd.FollowLanded) { tc.setup(r, landed) }
			}
			v, landed := followJudge(t, r, in, during)
			want := tc.want(textutil.ShortSHA(landed.Commit))
			if v.Ok || !strings.HasPrefix(v.Why, want) {
				t.Fatalf("verdict = %+v, want %q", v, want)
			}
		})
	}
}
