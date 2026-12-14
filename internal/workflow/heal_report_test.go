package workflow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The heal pass ends each open report task whose card is gone as closed,
// with that reason, and sends issue_closed to each run that did not
// complete. It ends no final report task, no work card a plan cut, no
// report task of a living card and no prover a replan may take up.
func TestHealPassEndsTheOpenReportTasksOfAnEndedCard(t *testing.T) {
	g := newCardWorld(t, nil)
	ctx := context.Background()
	card := func(t kernel.Task) kernel.Task {
		t.Kind, t.Repository = "agent", "sf/app"
		t.Track = cmpOr(t.Track, policy.TrackDirect)
		return t
	}
	parents := []kernel.Task{
		{ID: "p-root", Status: "running"},
		{ID: "p-card", Parent: "p-root", Status: "running"},
		{ID: "p-failed", Parent: "p-root", Status: "running"},
		{ID: "p-plan", Parent: "p-root", Status: "running"},
		{ID: "p-done", Parent: "p-root", Status: "running"},
		{ID: "p-fplan", Parent: "p-root", Status: "running"},
		{ID: "p-failed2", Parent: "p-root", Status: "running"},
		{ID: "t-failed2", Parent: "p-failed2", Status: "failed"},
		{ID: "t-card", Parent: "p-card", Status: "closed"},
		{ID: "t-card-screen", Status: "done", Source: factoryd.SourceAlert, Parent: "t-card"},
		{ID: "t-failed", Parent: "p-failed", Status: "failed"},
		{ID: "t-plan", Parent: "p-plan", Status: "closed", Track: policy.TrackPlan},
		{ID: "t-done-plan", Parent: "p-done", Status: "done", Track: policy.TrackPlan},
		{ID: "t-failed-plan", Parent: "p-fplan", Status: "failed", Track: policy.TrackPlan},
	}
	reports := []kernel.Task{
		{ID: "t-frozen", Status: "running", Source: factoryd.SourceScreening, Parent: "t-card"},
		{ID: "t-screen", Status: "queued", Source: factoryd.SourceScreening, Parent: "t-failed"},
		{ID: "t-closing", Status: "closing", Source: factoryd.SourceScreening, Parent: "t-failed2"},
		{ID: "t-prove", Status: "waiting-human", Source: factoryd.SourceProver, Parent: "t-plan"},
		{ID: "t-cut", Status: "running", Parent: "t-plan"},
		{ID: "t-live-screen", Status: "running", Source: factoryd.SourceScreening, Parent: cardID},
		{ID: "t-done-prove", Status: "running", Source: factoryd.SourceProver, Parent: "t-done-plan"},
		{ID: "t-failed-prove", Status: "running", Source: factoryd.SourceProver, Parent: "t-failed-plan"},
	}
	for _, c := range append(parents, reports...) {
		g.task(card(c))
	}
	// the cards that ended, ended: a final row carries its finished_at
	for _, id := range []string{"t-card", "t-card-screen", "t-failed", "t-failed2", "t-plan", "t-done-plan", "t-failed-plan"} {
		var from string
		if err := g.pg.DB().QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = $1`, id).Scan(&from); err != nil {
			t.Fatal(err)
		}
		if !kernel.Final(from) {
			if err := g.pg.EndClosed(ctx, id, []string{from}, "closed by hand"); err != nil {
				t.Fatal(err)
			}
		}
	}
	wf := &healWorkflows{}
	in := &factoryd.Intake{Store: g.pg, Forgejo: g.f, Workflows: wf, BotUser: g.fj.BotUser}
	comp := &factoryd.Completion{Store: g.pg, Forgejo: g.f,
		LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: keyListHub(t).URL, MasterKey: "mk"}}
	gone := func(_ context.Context, id string) (bool, error) { return id == "t-screen" || id == "t-closing", nil }
	factoryd.HealPass(ctx, g.pg, wf, in, comp, gone, nil)
	for _, id := range []string{"t-frozen", "t-screen", "t-closing", "t-prove"} {
		c, _, _ := g.pg.Task(ctx, id)
		if c.Status != "closed" || !strings.HasPrefix(c.ClosingReason, factoryd.ReasonCardGone) {
			t.Fatalf("%s stands %s for %q, want it closed as its card is gone", id, c.Status, c.ClosingReason)
		}
	}
	for id, want := range map[string]string{"t-card-screen": "done", "t-cut": "running", "t-live-screen": "running", "t-done-prove": "running", "t-failed-prove": "running"} {
		if got, _, _ := g.pg.Task(ctx, id); got.Status != want {
			t.Fatalf("%s stands %s, want it left %s", id, got.Status, want)
		}
	}
	var closes []string
	for _, s := range wf.signals {
		if strings.HasSuffix(s, " "+factoryd.SignalIssueClosed) {
			closes = append(closes, s)
		}
	}
	slices.Sort(closes)
	want := []string{"t-frozen issue_closed", "t-prove issue_closed"}
	if !slices.Equal(closes, want) {
		t.Fatalf("the heal pass sent the closes %q, want %q: one to each run that did not complete", closes, want)
	}
	ran := func(id string) bool {
		return slices.Contains([]string{"t-frozen", "t-screen", "t-closing", "t-prove"}, id)
	}
	if slices.ContainsFunc(wf.started, ran) {
		t.Fatalf("the heal pass started %q, want no run for a report task it ends", wf.started)
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// keyListHub is a LiteLLM admin whose key list is empty, as the cards
// here hold no key.
func keyListHub(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/key/list") {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
}
