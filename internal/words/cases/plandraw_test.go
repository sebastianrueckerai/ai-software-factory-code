package cases_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
