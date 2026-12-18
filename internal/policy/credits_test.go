package policy_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const ratedInfo = `{"data":[
 {"model_name":"big","litellm_params":{"model":"acme/large"},"model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6,"credit_input":6.9,"credit_cached":"1.7","credit_output":24}},
 {"model_name":"small","litellm_params":{"model":"acme/small"},"model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6,"credit_input":2.3,"credit_cached":0.56,"credit_output":8}},
 {"model_name":"plain","litellm_params":{"model":"other/plain"},"model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6}},
 {"model_name":"bad","litellm_params":{"model":"other/bad"},"model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6,"credit_input":"many","credit_cached":1,"credit_output":2}},
 {"model_name":"half","litellm_params":{"model":"other/half"},"model_info":{"input_cost_per_token":1e-6,"output_cost_per_token":4e-6,"credit_input":1}}]}`

func creditBook(t *testing.T, body string) *policy.PriceBook {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
	t.Cleanup(srv.Close)
	return &policy.PriceBook{BaseURL: srv.URL, MasterKey: "mk"}
}

func TestCreditRateOfReadsModelInfo(t *testing.T) {
	b := creditBook(t, ratedInfo)
	ctx := context.Background()
	for _, tc := range []struct {
		deployment string
		want       policy.CreditRate
		ok         bool
	}{
		{"acme/large", policy.CreditRate{Input: 6.9, Cached: 1.7, Output: 24}, true},
		{"acme/small", policy.CreditRate{Input: 2.3, Cached: 0.56, Output: 8}, true},
		{"other/plain", policy.CreditRate{}, false},
		{"other/bad", policy.CreditRate{}, false},
		{"other/half", policy.CreditRate{}, false},
		{"unknown/model", policy.CreditRate{}, false},
	} {
		got, ok, err := b.CreditRateOf(ctx, tc.deployment)
		if err != nil || ok != tc.ok || got != tc.want {
			t.Errorf("CreditRateOf(%q) = (%+v, %v, %v), want (%+v, %v, nil)", tc.deployment, got, ok, err, tc.want, tc.ok)
		}
	}
}

func TestCreditRateOfFailsWithoutTable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	b := &policy.PriceBook{BaseURL: srv.URL, MasterKey: "mk"}
	if _, _, err := b.CreditRateOf(context.Background(), "acme/large"); err == nil {
		t.Fatal("a rate without any table succeeded")
	}
}

// z.ai's own worked example: 1,000,000 prompt tokens of which 900,000 came from the cache, and
// 20,000 output tokens are 270 credits at the rates read above. A cached share beyond the prompt never gives a negative input.
func TestCredits(t *testing.T) {
	b := creditBook(t, ratedInfo)
	ctx := context.Background()
	r, _, _ := b.CreditRateOf(ctx, "acme/large")
	if got := r.Credits(1000000, 900000, 20000); got != 270 {
		t.Errorf("credits = %g, want 270", got)
	}
	if got := r.Credits(20000, 0, 0); got != 13.8 { // 20,000 fresh input
		t.Errorf("credits of fresh input = %g, want 13.8", got)
	}
	small, _, _ := b.CreditRateOf(ctx, "acme/small")
	if got := small.Credits(2300, 10000, 3000); got != 2.5288 { // the whole prompt cached: (2300×0.56 + 3000×8) / 10000
		t.Errorf("small credits = %g, want 2.5288", got)
	}
	if got := r.Credits(0, 0, 0); got != 0 {
		t.Errorf("credits of nothing = %g, want 0", got)
	}
}
