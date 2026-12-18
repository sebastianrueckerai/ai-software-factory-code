package session_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// A card whose structure rule refused it past its one correction starts no
// session: its start is the stop that opens the architect's case, and no
// pod runs.
func TestASessionStartsNotWhileTheArchitectsCaseIsDue(t *testing.T) {
	w := newWorldStore(t, worldOpts{architect: true})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	refusal := []codehealth.StructureRefusal{{Rule: "structure/engine-importers", Text: "structure/engine-importers: a imports b"}}
	for range 2 {
		if err := codehealth.NewStore(w.pg.DB()).AddRefusals(context.Background(), "t1", repo, "session", "", time.Now(), refusal); err != nil {
			t.Fatal(err)
		}
	}
	res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 2, Model: "factory/small"})
	if err != nil {
		t.Fatal(err)
	}
	want := "structure/engine-importers refused this card 2 times.\n\nstructure/engine-importers: a imports b"
	if res.Outcome != activityio.OutcomeEscalate || res.Kind != casekinds.CaseArchitecture || res.Reason != want || !res.StartFailed {
		t.Errorf("result %+v, want the architect's stop", res)
	}
	if len(w.pods) != 0 {
		t.Errorf("pods %v started", w.pods)
	}
}
