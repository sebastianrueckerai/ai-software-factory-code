package gates_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func g1Models(r *rig) []string {
	var out []string
	for _, c := range r.gateway.asked() {
		out = append(out, c.model)
	}
	return out
}

func g1ReviewEvents(t *testing.T, r *rig) []kernel.Event {
	t.Helper()
	events, err := r.pg.TaskEventsOfKind(t.Context(), r.task, factoryd.EventModelReview, 10)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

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
			rv, err := g1Review(r, factoryd.GateResults{})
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

func TestAnAnswerNoRungMakesAVerdictIsTheNoteAndOneNotReviewedFact(t *testing.T) {
	cut := `{"verdict": "approve", "summary": "Roadmap 280 delivered as briefed: ...`
	r := g1ReviewRig(t, g1Makefile)
	r.gateway.answer(cut, cut, cut)
	rv, err := g1Review(r, factoryd.GateResults{})
	if err != nil {
		t.Fatal(err)
	}
	want := "model review answer invalid: step model-review on card t1: no answer of its shape after 3 calls, the last on premium: not one JSON object: unexpected EOF"
	if rv.Verdict != "" || rv.Note != want || !slices.Equal(g1Models(r), []string{"big", "big", "premium"}) {
		t.Fatalf("review = %+v on %v, want the note %q after big, big, premium", rv, g1Models(r), want)
	}
	rows := g1ReviewEvents(t, r)
	if len(rows) != 1 || rows[0].Detail["reviewed"] != false || rows[0].Detail["verdict"] != "" {
		t.Fatalf("model_review rows = %+v, want the not-run row", rows)
	}
}
