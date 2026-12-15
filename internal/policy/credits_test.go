package policy_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// z.ai's own worked example: 1,000,000 prompt tokens of which 900,000 came from the cache, and
// 20,000 output tokens are 270 credits. A cached share beyond the prompt never gives a negative input.
func TestCredits(t *testing.T) {
	r, _ := policy.CreditRateOf("zai/glm-5.3")
	if got := r.Credits(1000000, 900000, 20000); got != 270 {
		t.Errorf("glm-5.3 credits = %g, want 270", got)
	}
	if got := r.Credits(20000, 0, 0); got != 13.8 { // 20,000 fresh input
		t.Errorf("credits of fresh input = %g, want 13.8", got)
	}
	flash, _ := policy.CreditRateOf("zai/glm-5.3-flash")
	if got := flash.Credits(2300, 10000, 3000); got != 2.5288 { // the whole prompt cached: (2300×0.56 + 3000×8) / 10000
		t.Errorf("flash credits = %g, want 2.5288", got)
	}
	if got := r.Credits(0, 0, 0); got != 0 {
		t.Errorf("credits of nothing = %g, want 0", got)
	}
}
