package session_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// The audit card's first session waits on its audit, which reads the rule
// file on main: a read that fails fails the start, so the activity tries
// again, and no session runs without the audit's brief.
func TestAnAuditCardWhoseAuditCannotBeReadStartsNoSession(t *testing.T) {
	w := newWorldStore(t, worldOpts{architect: true})
	w.task(kernel.Task{ID: "p1", Status: "done", Objective: "Split the engine.", Repository: repo, BudgetEUR: 2, Track: policy.TrackPlan})
	w.task(kernel.Task{ID: "a1", Status: "running", Objective: "Architecture audit: Split the engine", Repository: repo, SHA: "abc123", BudgetEUR: 2,
		Track: policy.TrackDirect, Source: kernel.SourceArchitect, Parent: "p1"})
	w.fj.Fail("GET /api/v1/repos/"+repo+"/raw/architecture/layers.json", http.StatusInternalServerError, `{"message":"Forgejo is down"}`)
	res, err := w.run(activityio.SessionInput{TaskID: "a1", Attempt: 1, Model: "factory/small"})
	if err == nil || !strings.Contains(err.Error(), "the architect's audit") {
		t.Errorf("result %+v, error %v, want the start to fail on the audit's read", res, err)
	}
	if len(w.pods) != 0 {
		t.Errorf("pods %v started", w.pods)
	}
}
