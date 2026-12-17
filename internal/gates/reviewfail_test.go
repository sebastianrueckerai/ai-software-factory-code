package gates_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

func TestAReviewThatCannotAnswerIsANoteOnThePullRequestAndTheCard(t *testing.T) {
	const invalid = "model review answer invalid: step model-review on card t1: no answer of its shape after 3 calls, the last on premium: "
	for name, tc := range map[string]struct {
		replies []reply
		note    string
		calls   int
	}{
		"invalid answer": {[]reply{{args: "LGTM"}, {args: "LGTM"}, {args: "LGTM"}}, invalid + "not one JSON object", 3},
		"refused_budget": {[]reply{{status: 402, body: `{"error":{"message":"task headroom 0.000000 EUR","type":"budget_exceeded"}}`}, {status: 402, body: `{"error":{"message":"task headroom 0.000000 EUR","type":"budget_exceeded"}}`}},
			"model review refused by the gateway (refused_budget): task headroom 0.000000 EUR", 2},
		"upstream error":    {nil, "model review failed: status 502", 2},
		"cut on every rung": {[]reply{{content: `{"`, finish: "length"}, {content: `{"`, finish: "length"}, {content: `{"`, finish: "length"}}, invalid + "cut at the output limit", 3},
	} {
		t.Run(name, func(t *testing.T) {
			r := g1ReviewRig(t, "d")
			g1Front(r, 0)
			r.gateway.reply(tc.replies...)
			rv, err := g1Review(r, gateresults.GateResults{})
			if err != nil {
				t.Fatal(err)
			}
			if rv.Verdict != "" || !strings.HasPrefix(rv.Note, tc.note) {
				t.Fatalf("review = %+v, want a note starting %q", rv, tc.note)
			}
			calls := r.gateway.asked()
			if len(calls) != tc.calls || calls[0].purpose != "review" {
				t.Fatalf("calls = %d, want %d review calls", len(calls), tc.calls)
			}
			if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], tc.note) {
				t.Fatalf("comments = %q", c)
			}
			if step := r.timelineStep("model_review"); !strings.HasPrefix(fmt.Sprint(step["note"]), tc.note) {
				t.Fatalf("model_review step = %v", step)
			}
		})
	}
}
