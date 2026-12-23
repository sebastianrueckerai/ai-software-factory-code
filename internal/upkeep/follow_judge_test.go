package upkeep_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

func followAlertAt(source, namespace string, at time.Time, extra map[string]any) alerts.Alert {
	d := map[string]any{"namespace": namespace, "starts_at": at.UTC().Format(time.RFC3339)}
	for k, v := range extra {
		d[k] = v
	}
	return alerts.Alert{Kind: alerts.AlertSigNoz, Source: source, RaisedAt: at, Detail: d}
}

// Each check of the judgment fails it with its own text. A red chain is
// TestAMergedMoveWhoseJudgmentFailsIsRevertedAndOneCardTellsIt's, and which
// state of a status or run is red or pending is the chain poller's.
func TestAJudgmentThatFindsAFaultNamesWhatFailedWithItsText(t *testing.T) {
	for name, tc := range map[string]struct {
		setup  func(r *followRig, landed upkeep.FollowLanded)
		status []followStatus
		want   func(merge string) string
	}{
		"a status that stays pending": {status: []followStatus{{"flux/flux-system", "success", ""}, {"flux/platform", "pending", ""}}, want: func(m string) string {
			return "the chain is not green on the merge commit " + m + " within 30m0s: required context flux/platform: pending"
		}},
		"a dependency probe": {status: followFluxGreen, setup: func(r *followRig, _ upkeep.FollowLanded) { r.setProbe("openbao: sealed") },
			want: func(string) string { return "a dependency does not answer: openbao: sealed" }},
		"the model call": {status: followFluxGreen, setup: func(r *followRig, _ upkeep.FollowLanded) { r.gateway.Store(503) },
			want: func(string) string { return "the small model class does not answer through the gateway: " }},
		"an alert in the settle time": {status: followFluxGreen, setup: func(r *followRig, landed upkeep.FollowLanded) {
			r.alerts.set(followAlertAt("5xx rate above 5 %", "platform", landed.At.Add(5*time.Minute), map[string]any{"summary": "5xx at 7 %"}))
		}, want: func(string) string {
			return "the alert “5xx rate above 5 %” of namespace platform fired after the merge: 5xx at 7 %"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r, in := followOpened(t, followBehind())
			r.statuses(tc.status, nil)
			var during func(upkeep.FollowLanded)
			if tc.setup != nil {
				during = func(landed upkeep.FollowLanded) { tc.setup(r, landed) }
			}
			v, landed := followJudge(t, r, in, during)
			want := tc.want(textutil.ShortSHA(landed.Commit))
			if v.Ok || !strings.HasPrefix(v.Why, want) {
				t.Fatalf("verdict = %+v, want %q", v, want)
			}
		})
	}
}

// A dependency that did not answer just before the merge is no fault of the
// move; one that answered then and does not after is, and the move goes back.
func TestTheJudgmentHoldsAgainstTheMoveOnlyADependencyThatAnsweredBeforeTheMerge(t *testing.T) {
	const store = "object storage: context deadline exceeded"
	for name, tc := range map[string]struct {
		before   []string
		outcome  string
		step     string
		returned bool
	}{
		"down before and after": {before: []string{store}, outcome: "done",
			step: "the dependencies that answered before the merge answer (object storage did not answer before it either, which is no fault of the move) and the small model class answers."},
		"down after only": {outcome: "failed", returned: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, in := followOpened(t, followBehind())
			r.setProbe(tc.before...)
			r.fj.After("POST /api/v1/repos/"+followRepo+"/pulls/{n}/merge", func(req *http.Request, status int) {
				if n, err := strconv.ParseInt(req.PathValue("n"), 10, 64); err == nil && status < 300 {
					r.afterMerge(n)
					r.setProbe(store)
				}
			})
			r.report(in.Head, followStatus{followCheck, "success", ""})
			followMove(t, r, in)
			if run := r.lastRun(); run.Outcome != tc.outcome {
				t.Fatalf("run = %+v, want %s", run, tc.outcome)
			}
			back := r.fj.Issue(followRepo, 2)
			if got := back != nil && back.Pull != nil && back.Pull.Merged; got != tc.returned {
				t.Fatalf("the return merged = %v, want %v", got, tc.returned)
			}
			if tc.step != "" && !slices.Contains(r.stepEvents(), tc.step) {
				t.Fatalf("steps = %q, want %q", r.stepEvents(), tc.step)
			}
			if tc.returned {
				_, text, _ := r.failureCard()
				followWant(t, text, "The move failed: a dependency does not answer: "+store,
					"The factory returned the move: pull request #2 reverted the merge ")
			}
		})
	}
}

// A firing a rollout's window held is the alert intake's to judge, as on a
// roll's watch: held at the judgment's first read and judged noise at the
// next, the move holds; held and then filed as a card's issue, it fails.
func TestTheJudgmentWaitsForTheIntakesJudgmentOfAHeldFiring(t *testing.T) {
	held := func(at time.Time, verdict string, issue any) alerts.Alert {
		a := followAlertAt("5xx rate above 5 %", "platform", at, map[string]any{"summary": "5xx at 30 %", "roll_window": "HelmRelease platform/litellm"})
		a.Verdict = verdict
		if issue != nil {
			a.Detail["issue"] = issue
		}
		return a
	}
	for name, tc := range map[string]struct {
		verdict string
		issue   any
		want    string
	}{
		"judged noise": {verdict: alerts.VerdictNoise},
		"filed":        {issue: 41, want: "the alert “5xx rate above 5 %” of namespace platform fired after the merge: 5xx at 30 %"},
	} {
		t.Run(name, func(t *testing.T) {
			r, in := followOpened(t, followBehind())
			r.statuses(followFluxGreen, nil)
			v, _ := followJudge(t, r, in, func(landed upkeep.FollowLanded) {
				at := landed.At.Add(5 * time.Minute)
				r.alerts.mu.Lock()
				r.alerts.rows, r.alerts.then = []alerts.Alert{held(at, "", nil)}, []alerts.Alert{held(at, tc.verdict, tc.issue)}
				r.alerts.mu.Unlock()
			})
			if v.Ok != (tc.want == "") || v.Why != tc.want {
				t.Fatalf("verdict = %+v, want ok %v and %q", v, tc.want == "", tc.want)
			}
			if r.alerts.reads < 2 {
				t.Fatalf("%d reads, want the judgment to read the intake's judgment after the held firing", r.alerts.reads)
			}
		})
	}
}
