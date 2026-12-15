package planning_test

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// A revision that takes links-api off main while its criteria still cite
// links_crud, which links-api met, is refused at the filing with that one
// finding.
func TestFilePartRefusesTakeOffOfWhatTheRevisionRelies(t *testing.T) {
	_, res := plancDrop(t, true, "links-api")
	want := []string{"the revision takes links-api off main, and links-api met links_crud that this revision's criteria still cite: its work leaves main, so the criteria lose their proof. Keep links-api's key and leave it out of the cards to take off main, or file links_crud again, each under a new id with replaces"}
	if res.Revision != 0 || !slices.Equal(res.Findings, want) {
		t.Fatalf("the filing: %+v, want it refused with %q", res, want)
	}
}

// A revision takes off main, once filed, the merged cards it names in
// take_off_main: one revert pull request holds their merges, the queue
// pauses for it on a plain revert card, and the integration card its own
// card supersedes stays on main. A filing run again resumes the revert and
// files no second card.
func TestRequestPlanDropsMergedCards(t *testing.T) {
	w := plancTakeOffAPI(t)
	api, integration := w.plancCards()["links-api"], w.plancCards()["integration"]
	w.plancFileRevision2()
	pause, ok, err := w.pg.QueuePause(context.Background(), "linkshort/linkshort")
	if err != nil || !ok {
		t.Fatalf("pause: %v, %t", err, ok)
	}
	if pause.Plan != plancTask || !slices.Equal(pause.Reverts, []string{api.ID}) || !slices.Equal(w.plancRevertCards(), []string{pause.RevertTask}) {
		t.Fatalf("pause %+v, revert cards %q; want the plan's of links-api alone on a plain revert card", pause, w.plancRevertCards())
	}
	pulls := w.plancOpenPulls()
	if len(pulls) != 1 || !strings.Contains(pulls[0], "\n\nWhy: plan revision 2 drops them: links-api: its work breaks the redirects\n\n") {
		t.Fatalf("pull requests %q, want the revision's why", pulls)
	}
	if k := w.task(integration.ID); k.RevertedAt != nil || slices.Contains(pause.Reverts, integration.ID) {
		t.Fatalf("the integration card %+v, want it on main", k)
	}
	w.plancFileRevision2()
	if len(w.plancRevertCards()) != 1 || len(w.plancOpenPulls()) != 1 {
		t.Fatalf("after a run again: revert cards %q, pull requests %q; want one of each", w.plancRevertCards(), w.plancOpenPulls())
	}
}
