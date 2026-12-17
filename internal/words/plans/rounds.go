package plans

import (
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// ClosablePlan tells whether card t is a plan the console's Close takes:
// one at rest, done, failed or closed. A plan with open criteria holds
// production whatever its status, until an approver's Close.
func ClosablePlan(t kernel.Task) bool {
	return t.Track == policy.TrackPlan && (t.Status == "done" || t.Status == "failed" || t.Status == "closed")
}

// OpenCriteriaPhrase counts n open criteria in words: "1 open criterion",
// "3 open criteria".
func OpenCriteriaPhrase(n int) string {
	if n == 1 {
		return "1 open criterion"
	}
	return fmt.Sprintf("%d open criteria", n)
}
