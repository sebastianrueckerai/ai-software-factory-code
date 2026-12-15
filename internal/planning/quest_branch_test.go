package planning_test

import (
	"context"

	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A revision's card that continues an old card goes on with its raises:
// sessions, agent time and the raised ceiling, a card_extended row naming
// the old card, its issue and no pool. One whose ceiling stays at the
// policy's passes none on, and a card for a human inherits nothing.
func TestRequestPlanCarriesTheRaisesOfTheCardItContinues(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ceiling  float64
		dirs     []string
		inherit  bool
		ceiling_ float64
	}{
		{"a raised ceiling", 9, nil, true, 9},
		{"the policy's ceiling", 5, nil, true, 0},
		{"the branch is gone", 9, nil, true, 9},
		{"a card for a human", 9, []string{".forgejo/workflows/pr.yml"}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := roundsContinuing(t, tc.ceiling)
			ui2 := w.roundsContinueFromUi(t, tc.dirs)
			if ui2.Usage.RaisedSessions != map[bool]int{true: 1, false: 0}[tc.inherit] ||
				ui2.Usage.RaisedTime != map[bool]time.Duration{true: 30 * time.Minute, false: 0}[tc.inherit] ||
				ui2.CeilingEUR != tc.ceiling_ {
				t.Errorf("the new card: %d sessions, %s of agent time, ceiling %.2f; want %d sessions, %s, ceiling %.2f",
					ui2.Usage.RaisedSessions, ui2.Usage.RaisedTime, ui2.CeilingEUR,
					map[bool]int{true: 1, false: 0}[tc.inherit], map[bool]time.Duration{true: 30 * time.Minute, false: 0}[tc.inherit], tc.ceiling_)
			}
			rows, err := w.pg.TaskEvents(context.Background(), ui2.ID, 100)
			if err != nil {
				t.Fatal(err)
			}
			var extended []kernel.Event
			for _, e := range rows {
				if e.Kind == kernel.EventCardExtended {
					extended = append(extended, e)
				}
			}
			if !tc.inherit {
				if len(extended) != 0 {
					t.Errorf("card_extended rows %+v, want none for a card for a human", extended)
				}
				return
			}
			old := w.cardsByKey()["ui"]
			issue, _ := extended[0].Detail["inherited_issue"].(float64)
			if len(extended) != 1 || extended[0].Detail["inherited_from"] != old.ID ||
				extended[0].Detail["pool"] != false || issue != 31 {
				t.Errorf("card_extended rows %+v, want one naming the old card (#31) with pool false", extended)
			}
		})
	}
}
