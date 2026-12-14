package upkeep_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func followAlertAt(source, namespace string, at time.Time, extra map[string]any) factoryd.Alert {
	d := map[string]any{"namespace": namespace, "starts_at": at.UTC().Format(time.RFC3339)}
	for k, v := range extra {
		d[k] = v
	}
	return factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: source, Detail: d}
}

func TestAJudgmentThatFindsAFaultNamesWhatFailedWithItsText(t *testing.T) {
	for name, tc := range map[string]struct {
		setup  func(r *followRig, landed factoryd.FollowLanded)
		status []followStatus
		want   func(merge string) string
	}{
		"a failed status": {status: followFluxRed, want: func(m string) string {
			return "the chain is red on the merge commit " + m + ": required context flux/flux-system: failure (HelmRelease platform/litellm: upgrade retries exhausted)"
		}},
		"an errored status": {status: []followStatus{{"flux/flux-system", "success", ""}, {"flux/platform", "error", "health check failed"}}, want: func(m string) string {
			return "the chain is red on the merge commit " + m + ": required context flux/platform: error (health check failed)"
		}},
		"a status that never reports": {status: []followStatus{{"flux/flux-system", "success", ""}}, want: func(m string) string {
			return "the chain is not green on the merge commit " + m + " within 30m0s: required context flux/platform: not reported"
		}},
		"a status that stays pending": {status: []followStatus{{"flux/flux-system", "success", ""}, {"flux/platform", "pending", ""}}, want: func(m string) string {
			return "the chain is not green on the merge commit " + m + " within 30m0s: required context flux/platform: pending"
		}},
		"a push run that never ends": {status: followFluxGreen,
			setup: func(r *followRig, landed factoryd.FollowLanded) {
				r.fj.AddRun(followRepo, forgetest.Run{Index: 12, CommitSHA: landed.Commit, PrettyRef: "main", Event: "push", TriggerEvent: "push", Status: "running"})
			},
			want: func(m string) string {
				return "the chain is not green on the merge commit " + m + " within 30m0s: CI run 12 running (https://git.example/sf/ai-software-factory-infra/actions/runs/12)"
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

func TestAModelThatStopsAnsweringDuringTheSettleTimeFailsTheJudgment(t *testing.T) {
	r, in := followOpened(t, followBehind())
	v, _ := followJudge(t, r, in, func(factoryd.FollowLanded) {
		go func() {
			time.Sleep(5 * time.Minute)
			r.gateway.Store(503)
		}()
	})
	want := "after the 10m0s of settling, the small model class does not answer through the gateway: "
	if v.Ok || !strings.HasPrefix(v.Why, want) {
		t.Fatalf("verdict = %+v, want %q", v, want)
	}
}

func TestAModelAnswerOfNoShapeIsAskedTwiceOnTheSmallClassAndFailsTheJudgment(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.setModelArgs(`{"ok":"yes"}`)
	v, _ := followJudge(t, r, in, nil)
	want := "the small model class does not answer through the gateway: step follow-liveness on card "
	calls := r.modelCalls()
	if v.Ok || !strings.HasPrefix(v.Why, want) || !strings.HasSuffix(v.Why, ": no answer of its shape after 2 calls, the last on small: ok: not true or false") || len(calls) != 2 || calls[0] != calls[1] {
		t.Fatalf("verdict = %+v after calls %v, want %q after two on one class", v, calls, want)
	}
}

func TestAlertsOfAnotherTimeNamespaceOrNoiseDoNotCountButAHeldRowDoes(t *testing.T) {
	r, in := followOpened(t, followBehind())
	v, _ := followJudge(t, r, in, func(landed factoryd.FollowLanded) {
		r.alerts.set(
			followAlertAt("before the merge", "platform", landed.At.Add(-time.Minute), nil),
			followAlertAt("another namespace", "factory", landed.At.Add(time.Minute), nil),
			func() factoryd.Alert {
				a := followAlertAt("noise", "platform", landed.At.Add(time.Minute), nil)
				a.Verdict = factoryd.VerdictNoise
				return a
			}())
	})
	if !v.Ok {
		t.Fatalf("verdict = %+v, want a good move", v)
	}
	r, in = followOpened(t, followBehind())
	v, _ = followJudge(t, r, in, func(landed factoryd.FollowLanded) {
		r.alerts.set(followAlertAt("restarts", "forgejo", landed.At.Add(time.Minute), map[string]any{"roll_window": true, "summary": "pods restart"}))
	})
	if v.Ok || !strings.Contains(v.Why, "“restarts” of namespace forgejo") {
		t.Fatalf("verdict = %+v, want the held alert named", v)
	}
}

func TestAJudgmentReadsTheLaterCommitsOfMainThatHoldTheMerge(t *testing.T) {
	for name, tc := range map[string]struct {
		status []followStatus
		want   func(merge, later string) string // "" is a good move
	}{
		"success on a later commit": {followFluxGreen, func(string, string) string { return "" }},
		"failure on a later commit": {[]followStatus{{"flux/flux-system", "failure", "not ready"}, {"flux/platform", "success", ""}}, func(m, l string) string {
			return "the chain is red on commit " + l + " after the merge commit " + m + ": required context flux/flux-system: failure (not ready)"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r, in := followOpened(t, followBehind())
			r.statuses(nil, nil)
			var later string
			v, landed := followJudge(t, r, in, func(factoryd.FollowLanded) {
				later = r.fj.Commit(followRepo, "main", "later", map[string]string{"later.txt": "x\n"})
				r.report(later, tc.status...)
			})
			want := tc.want(textutil.ShortSHA(landed.Commit), textutil.ShortSHA(later))
			if (want == "") != v.Ok || !strings.HasPrefix(v.Why, want) {
				t.Fatalf("verdict = %+v, want %q", v, want)
			}
		})
	}
}

func TestAHeadOfMainThatLacksTheMergeCountsForNothing(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.statuses(nil, nil)
	v, landed := followJudge(t, r, in, func(factoryd.FollowLanded) {
		r.fj.SetBranch(followRepo, "main", r.main)
		r.report(r.main, followFluxGreen...)
	})
	want := "the chain is not green on the merge commit " + textutil.ShortSHA(landed.Commit) + " within 30m0s: required context flux/flux-system: not reported; required context flux/platform: not reported"
	if v.Ok || !strings.HasPrefix(v.Why, want) {
		t.Fatalf("verdict = %+v, want %q", v, want)
	}
}

func TestAStatusThatTurnsGreenWithinTheCapMakesAGoodMove(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.statuses([]followStatus{{"flux/flux-system", "success", ""}, {"flux/platform", "pending", ""}}, nil)
	v, _ := followJudge(t, r, in, func(landed factoryd.FollowLanded) {
		go func() {
			time.Sleep(2 * time.Minute)
			r.report(landed.Commit, followStatus{"flux/platform", "success", ""})
		}()
	})
	if !v.Ok {
		t.Fatalf("verdict = %+v, want a good move once Flux reports", v)
	}
}

func TestAGreenLaterCommitMakesTheMoveGoodWhateverTheMergeCommitsOwnRunSaid(t *testing.T) {
	r, in := followOpened(t, followBehind())
	r.statuses(nil, nil)
	v, _ := followJudge(t, r, in, func(landed factoryd.FollowLanded) {
		r.fj.AddRun(followRepo, forgetest.Run{Index: 12, CommitSHA: landed.Commit, PrettyRef: "main", Event: "push", TriggerEvent: "push", Status: "failure"})
		later := r.fj.Commit(followRepo, "main", "later", map[string]string{"later.txt": "x\n"})
		r.fj.AddRun(followRepo, forgetest.Run{Index: 14, CommitSHA: later, PrettyRef: "main", Event: "push", TriggerEvent: "push", Status: "success"})
		r.report(later, followFluxGreen...)
	})
	if !v.Ok {
		t.Fatalf("verdict = %+v, want a good move", v)
	}
}
