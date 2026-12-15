package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The time in the stage counts from the card's newest status row when
// that row is the newest event (C8): a card re-run after review shows
// the time since it ran again, not since its first admission.
func TestStageAgeFromTheNewestStatusRow(t *testing.T) {
	r, ev := newRigWithEvents(t)
	admitted := time.Now().Add(-3 * time.Hour)
	r.tasks.set("", kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: "sf/code", Objective: "run again",
		CreatedAt: admitted.Add(-time.Hour), AdmittedAt: &admitted})
	if _, err := ev.Record(context.Background(), kernel.Event{Repository: "sf/code", TaskID: "t-run", Kind: kernel.EventTaskStatus, Actor: kernel.FactoryDecider,
		Via: kernel.ViaFactoryd, At: time.Now().Add(-20 * time.Minute), Detail: map[string]any{"status": "running", "gate": ""}}); err != nil {
		t.Fatal(err)
	}
	ck, _ := r.loggedIn(t)
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if face := faceOf(t, body, "t-run"); !strings.Contains(face, `<span class="st st-running"><i class="dot" aria-hidden="true"></i>building</span> 20 min</span>`) {
		t.Errorf("the face lacks the time in its stage:\n%s", face)
	}
	if drawer := r.do(httptest.NewRequest(http.MethodGet, "/cards/t-run/drawer?tab=overview", nil), ck).Body.String(); !strings.Contains(drawer, `building</span></span> <span class="it">20 min</span>`) {
		t.Errorf("the drawer counts the stage from the admission, not the newest status row:\n%s", drawer)
	}
}

// The page's policy allows no inline style (style-src 'self'), so a
// template must set nothing by a style attribute: a width set that way is
// dropped, and the gauge it drew stayed empty.
func TestNoInlineStyle(t *testing.T) {
	r := newRig(t)
	r.tasks.set("", kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: "sf/code", Objective: "spends", BudgetEUR: 10, SpentEUR: 5.1})
	ck, _ := r.loggedIn(t)
	for _, page := range []string{"/", "/cards/t-run/drawer?tab=overview", "/costs", "/tasks/t-run/timeline"} {
		body := r.do(httptest.NewRequest(http.MethodGet, page, nil), ck).Body.String()
		if strings.Contains(body, ` style="`) {
			t.Errorf("%s sets a style attribute, which the policy drops", page)
		}
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	if !strings.Contains(body, `<span class="gauge"><meter min="0" max="100" value="`) {
		t.Errorf("the strip's gauge is not a meter")
	}
}
