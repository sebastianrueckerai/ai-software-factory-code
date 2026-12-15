package digest_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A plan request is answered by the plan cases of its own revision, read
// from the case's facts or its state key: a case of another revision and a
// case that names none answer no request.
func TestAPlanRequestIsAnsweredByItsRevisionsCases(t *testing.T) {
	q := factoryd.ApprovalRequest{ID: 4, Kind: factoryd.ApprovalPlan, Spec: []byte(`{"revision":2}`)}
	for _, tc := range []struct {
		name string
		c    factoryd.Case
		want bool
	}{
		{"a question whose facts name the revision", factoryd.Case{Kind: factoryd.CasePlanQuestion, Facts: map[string]any{"revision": 2.0}}, true},
		{"a confirmation whose state key names the revision", factoryd.Case{Kind: factoryd.CasePlanConfirmation, StateKey: "b2@r2"}, true},
		{"a question of the revision before", factoryd.Case{Kind: factoryd.CasePlanQuestion, Facts: map[string]any{"revision": 1.0}}, false},
		{"a question that names no revision", factoryd.Case{Kind: factoryd.CasePlanQuestion, StateKey: "a1"}, false},
	} {
		if got := factoryd.RequestAnswers(q, tc.c); got != tc.want {
			t.Errorf("%s: RequestAnswers = %v, want %v", tc.name, got, tc.want)
		}
	}
}
