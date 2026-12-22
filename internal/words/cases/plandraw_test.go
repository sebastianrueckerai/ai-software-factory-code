package cases_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A planner's draw buys a stored part as it buys a filed revision: the
// spec or the criteria stored after the draw is progress, so the draw did
// not buy nothing. The timeline is newest first.
func TestAPlannersStoredPartCountsAsWhatItsDrawBought(t *testing.T) {
	at := time.Date(2026, 12, 22, 0, 38, 0, 0, time.UTC)
	draw := kernel.Event{Kind: kernel.EventCardExtended, At: at, Detail: map[string]any{
		"pool": true, "sessions": float64(2), "head": "", "checks": "", "from_sessions": float64(4)}}
	part := kernel.Event{Kind: kernel.EventPlanPart, At: at.Add(5 * time.Minute), Detail: map[string]any{"step": "planner-criteria"}}
	for _, c := range []struct {
		name   string
		events []kernel.Event
		want   bool
	}{
		{"a part stored after the draw", []kernel.Event{part, draw}, true},
		{"a part stored before the draw", []kernel.Event{draw, part}, false},
		{"nothing after the draw", []kernel.Event{draw}, false},
	} {
		var f cases.CaseFacts
		f.EventFacts(c.events)
		if f.LastDrawAt == nil {
			t.Fatalf("%s: no draw read", c.name)
		}
		if f.RevisedSinceDraw != c.want {
			t.Errorf("%s: RevisedSinceDraw = %v, want %v", c.name, f.RevisedSinceDraw, c.want)
		}
	}
}

// A draw that bought nothing refuses the next draw on every rung but the
// human's: rung 2 meets the guard's words, a human gives the room and the
// answer's line says the last grant bought nothing, at its time.
func TestADrawThatBoughtNothingRefusesTheRungsButNotAHuman(t *testing.T) {
	at := time.Date(2026, 12, 22, 6, 40, 0, 0, time.UTC)
	f := cases.CaseFacts{Kind: casekinds.CaseSessionCap, Attempts: 3, SessionCap: 3, AgentTimeS: 1800, AgentTimeCapS: 3600,
		BudgetEUR: 10, SpentEUR: 3, CeilingEUR: 20, Head: "abc1234", Checks: "red", Findings: []string{"f1"},
		LastDrawAt: &at, DrawHead: "abc1234", DrawChecks: "red", DrawFindings: []string{"f1"}, DrawFromSessions: 2,
		CardDrawLeft: policy.Draw{Sessions: 9, AgentTime: 9 * time.Hour, EUR: 99}, PoolLeft: policy.Draw{Sessions: 9, AgentTime: 9 * time.Hour, EUR: 99}}
	extend, _ := cases.ActionByName(cases.ActExtend)
	room := cases.Resolution{Action: cases.ActExtend, Args: map[string]any{"sessions": 1, "money": false}}
	const refused = "the last draw at 06:40 UTC bought nothing, with no push since and the head, the checks and the findings unchanged: hand over, start a successor, replan or close"
	if got := extend.Refusal(f, 2, room); got != refused {
		t.Errorf("rung 2: %q, want %q", got, refused)
	}
	if got := extend.Refusal(f, 3, room); got != "" {
		t.Errorf("rung 3: %q, want no refusal", got)
	}
	const line = "The last grant at 06:40 UTC bought nothing, with no push since and the head, the checks and the findings unchanged."
	if got := cases.BoughtNothingLine(cases.Facts{CaseFacts: f}); got != line {
		t.Errorf("the human's line: %q, want %q", got, line)
	}
	f.PushedSinceDraw = true
	if got := extend.Refusal(f, 2, room); got != "" {
		t.Errorf("rung 2 after a push: %q, want no refusal", got)
	}
	if got := cases.BoughtNothingLine(cases.Facts{CaseFacts: f}); got != "" {
		t.Errorf("the human's line after a push: %q, want none", got)
	}
}

// A draft item a planner stored or dropped after the draw is progress
// too, and the facts count them: the items before the draw are none of
// its. The timeline is newest first.
func TestAPlannersDraftItemsCountAsWhatItsDrawBought(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	draw := kernel.Event{Kind: kernel.EventCardFunded, At: at, Detail: map[string]any{
		"pool": true, "agent_time_s": float64(1800), "head": "", "checks": "", "from_sessions": float64(1)}}
	item := func(op string, min int) kernel.Event {
		return kernel.Event{Kind: kernel.EventPlanItem, At: at.Add(time.Duration(min) * time.Minute), Detail: map[string]any{"op": op, "kind": "card"}}
	}
	for _, c := range []struct {
		name    string
		events  []kernel.Event
		revised bool
		items   int
	}{
		{"a put and a drop after the draw", []kernel.Event{item("drop", 3), item("put", 2), draw, item("put", -1)}, true, 2},
		{"a put before the draw", []kernel.Event{draw, item("put", -1)}, false, 0},
	} {
		var f cases.CaseFacts
		f.EventFacts(c.events)
		if f.RevisedSinceDraw != c.revised || f.ItemsSinceDraw != c.items || f.TimeDraw == nil || f.TimeDraw.Items != c.items {
			t.Errorf("%s: revised %v, items %d, time draw %+v; want %v, %d", c.name, f.RevisedSinceDraw, f.ItemsSinceDraw, f.TimeDraw, c.revised, c.items)
		}
	}
}
