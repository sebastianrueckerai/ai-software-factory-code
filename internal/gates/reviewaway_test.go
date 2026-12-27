package gates_test

import (
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// door is the gateway's transport, answered in the test's bubble.
type door func(*http.Request) (*http.Response, error)

func (d door) RoundTrip(r *http.Request) (*http.Response, error) { return d(r) }

func answered(status int, decision, body string, unsent bool) *http.Response {
	h := http.Header{}
	if unsent {
		h.Set(gateway.HeaderUnsent, "1")
	}
	if decision != "" {
		h.Set(gateway.HeaderDecision, decision)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

// A review's call that was never sent, by the gateway's word or by none, is asked
// again after 0, 10, 30, 70, 130, 190, 250 and 310 s, and 5 minutes later its
// answer is the call's. A model away for good ends the call at 6 minutes, 9
// tries after the first. So does a provider's error that nothing is booked for.
// A call that may have run is paid, so it goes once more alone. A refusal ends
// the call.
func TestAReviewCallWaitsForAModelThatIsAway(t *testing.T) {
	const met = `{"choices":[{"message":{"tool_calls":[{"type":"function","function":{"name":"answer","arguments":"{\"verdict\":\"met\",\"reason\":\"calm\"}"}}]}}]}`
	const down = `{"error":{"message":"down"}}`
	refused := func() (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	for name, tc := range map[string]struct {
		away  func() (*http.Response, error)
		back  time.Duration
		calls int
		took  time.Duration
		err   string
	}{
		"no gateway":              {refused, 5 * time.Minute, 9, 310 * time.Second, ""},
		"no LiteLLM":              {func() (*http.Response, error) { return answered(502, "error_upstream", down, true), nil }, 5 * time.Minute, 9, 310 * time.Second, ""},
		"sent and cut":            {func() (*http.Response, error) { return answered(502, "error_upstream", down, false), nil }, time.Hour, 2, 0, "error_upstream"},
		"no price in the table":   {func() (*http.Response, error) { return answered(503, "error_price", down, false), nil }, time.Hour, 2, 0, "error_price"},
		"the provider's 503":      {func() (*http.Response, error) { return answered(503, "", down, true), nil }, 5 * time.Minute, 9, 310 * time.Second, ""},
		"no price and no JSON":    {func() (*http.Response, error) { return answered(502, "", "Bad Gateway", true), nil }, time.Hour, 10, 6 * time.Minute, "Bad Gateway"},
		"a priced 503":            {func() (*http.Response, error) { return answered(503, "", down, false), nil }, time.Hour, 2, 0, "status 503"},
		"no gateway for good":     {refused, time.Hour, 10, 6 * time.Minute, "connection refused"},
		"a refusal of the policy": {func() (*http.Response, error) { return answered(403, policy.RefusedPremiumCap, down, false), nil }, time.Hour, 1, 0, policy.RefusedPremiumCap},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			sup := r.gateway.supervisor()
			sup.Patience = factoryd.ModelPatience
			runner, err := factoryd.NewRunner(r.cfg, r.pg, nil, r.f, nil, r.objects, sup)
			if err != nil {
				t.Fatal(err)
			}
			call, err := factoryd.JudgementCall(proofJudged("calm", "Is it calm?"), factoryd.GateArtifact{Criterion: "calm", Content: proofSizes})
			if err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				began, calls := time.Now(), 0
				sup.HTTP = &http.Client{Transport: door(func(*http.Request) (*http.Response, error) {
					if calls++; time.Since(began) < tc.back {
						return tc.away()
					}
					return answered(200, "", met, false), nil
				})}
				res, err := runner.CallAll(t.Context(), r.task, policy.Big, time.Minute, time.Time{}, []factoryd.ReviewCall{call})
				if err != nil {
					t.Fatal(err)
				}
				got := ""
				if res[0].Err != nil {
					got = res[0].Err.Error()
				}
				if calls != tc.calls || time.Since(began) != tc.took || (got == "") != (tc.err == "") || !strings.Contains(got, tc.err) {
					t.Fatalf("%d calls in %s, error %q; want %d in %s and %q", calls, time.Since(began), got, tc.calls, tc.took, tc.err)
				}
				if tc.err == "" && !strings.Contains(res[0].Content, `"met"`) {
					t.Fatalf("answer %q, want the verdict met", res[0].Content)
				}
			})
		})
	}
}
