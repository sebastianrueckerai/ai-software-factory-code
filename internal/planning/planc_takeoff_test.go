package planning_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// A filing retried after its revert's pause began, before the revert's
// card filed, files that card under the pause's id, once.
func TestRequestPlanOfADropRetriedFilesTheRevertCardOnce(t *testing.T) {
	w := plancTakeOffAPI(t)
	api := w.plancCards()["links-api"]
	own := factoryd.QueuePause{Project: "linkshort/linkshort", Since: time.Now(), Plan: plancTask, Reverts: []string{api.ID}, RevertTask: "t-rv"}
	if ok, err := w.pg.PauseQueueForRevert(context.Background(), own); err != nil || !ok {
		t.Fatalf("the pause: %t, %v", ok, err)
	}
	for range 2 {
		w.plancFileRevision2()
	}
	if got := w.plancRevertCards(); !slices.Equal(got, []string{"t-rv"}) || len(w.plancOpenPulls()) != 1 {
		t.Fatalf("revert cards %q, pull requests %q; want t-rv filed once", got, w.plancOpenPulls())
	}
	p, _, _ := w.pg.QueuePause(context.Background(), "linkshort/linkshort")
	if p.Plan != own.Plan || p.RevertTask != own.RevertTask || !slices.Equal(p.Reverts, own.Reverts) {
		t.Fatalf("pause = %+v, want it as it stood", p)
	}
}

// A revision whose revert a standing pause refuses files its cards all the
// same; the plan is told that the dropped cards stay on main.
func TestRequestPlanOfADropUnderAPauseKeepsTheCardsOnMain(t *testing.T) {
	w := plancTakeOffAPI(t)
	api := w.plancCards()["links-api"]
	red := factoryd.QueuePause{Project: "linkshort/linkshort", RunID: 58, SHA: "c1c1", Since: time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC), FixTask: "fix1"}
	if ok, err := w.pg.PauseQueue(context.Background(), red); err != nil || !ok {
		t.Fatalf("the pause: %t, %v", ok, err)
	}
	w.plancFileRevision2()
	p, _, _ := w.pg.QueuePause(context.Background(), "linkshort/linkshort")
	if p.RunID != 58 || p.FixTask != "fix1" || p.Plan != "" || w.task(api.ID).RevertedAt != nil || len(w.plancOpenPulls()) != 0 {
		t.Fatalf("pause %+v, pulls %q; want no revert and the pause as it stood", p, w.plancOpenPulls())
	}
	want := fmt.Sprintf("Revision 2 drops 1 merged card (#%d: its work breaks the redirects), and it stays on main. The merge queue of linkshort/linkshort is paused: "+
		"main is red since 2026-11-07T10:00:00Z. Replan without taking work off main, or wait until the queue goes on.", api.IssueNumber)
	if !slices.Contains(w.issueCommentsOn(1), want) {
		t.Fatalf("the plan's comments %q, want %q", w.issueCommentsOn(1), want)
	}
}

// A merged card on main that the revision leaves out of its cards without
// naming it in take_off_main stays on main: the revision files, and no work
// comes off main.
func TestRequestPlanKeepsAMergedOmissionOnMain(t *testing.T) {
	w, res := plancDrop(t, false)
	if res.Revision != 2 || len(res.Findings) != 0 {
		t.Fatalf("revision 2: %+v, want it filed", res)
	}
	w.plancFileRevision2()
	if k := w.plancCards()["links-api"]; k.RevertedAt != nil || len(w.plancOpenPulls()) != 0 || len(w.plancRevertCards()) != 0 {
		t.Fatalf("links-api %+v, pulls %q; want it on main and nothing off main", k, w.plancOpenPulls())
	}
	if _, ok, _ := w.pg.QueuePause(context.Background(), "linkshort/linkshort"); ok {
		t.Fatal("the queue paused for a revision that takes nothing off main")
	}
}

// A card whose from names a card taken off main files with no base stamp
// and no branch copied, and its issue says to land the work again from the
// salvage branch.
func TestRequestPlanLandsAgainFromSalvage(t *testing.T) {
	w := plancWorld(t)
	if ref := w.plancFiled(plancPlan()); len(ref.Filed) != 4 {
		t.Fatalf("the children: %+v", ref)
	}
	merge := w.plancMerge("links-api", "api.go", "package api\n")
	api := w.plancCards()["links-api"]
	w.plancSet(api.ID, "sha = 'a0', reverted_at = now() - interval '1 hour'")
	w.plancReplan(1, "land it again", nil)
	p := plancPlan()
	p.Cards[1].Key, p.Cards[1].From = "links-api-2", "links-api"
	p.Cards[2].DependsOn = []string{"links-api-2"}
	if res, err := w.plancFileReplan(p); err != nil || res.Revision != 2 {
		t.Fatalf("revision 2: %+v, %v", res, err)
	}
	w.plancFileRevision2()
	again := w.plancCards()["links-api-2"]
	line := fmt.Sprintf("Lands again the work of #%d (links-api), which was taken off main: apply its changes from the salvage branch, salvage in your clone "+
		"(git diff %s^1 %s shows them), make it build green, and land it.", api.IssueNumber, merge, merge)
	body := w.f.Issue(repo, again.IssueNumber).Body
	if again.SHA != "" || !strings.Contains(body, "\n"+line+"\n") {
		t.Fatalf("links-api-2 at %q, its issue:\n%s\nwant no base stamp and the line %q", again.SHA, body, line)
	}
	for _, b := range w.f.Branches(repo) {
		if strings.HasPrefix(b, "factory/"+again.ID) {
			t.Fatalf("branches %q, want no branch copied", w.f.Branches(repo))
		}
	}
}
