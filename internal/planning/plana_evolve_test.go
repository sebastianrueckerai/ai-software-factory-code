package planning_test

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// evolveReplan is whiteboardReplan with card key merged on main: the
// replan may not change its entry.
func evolveReplan(t *testing.T, key string) *world {
	t.Helper()
	w := whiteboardReplan(t)
	w.stagesCardTask(key, w.f.AddIssue(repo, "alice", "Card "+key, "Build "+key+".").Number, "done", "m-"+key)
	return w
}

// integrationWritesExport lists internal/export on the integration card,
// which then carries a replacement of export_png: the merged export
// card's citation of export_png is history and writes no new test.
func (w *world) integrationWritesExport() {
	w.t.Helper()
	if res := w.draft(policy.ToolPutCard, map[string]any{"key": "integration", "directories": []string{"acceptance/", "internal/board", "internal/export"}}); len(res.Findings) > 0 {
		w.t.Fatalf("the integration card with internal/export: %q", res.Findings)
	}
}

// exportAt is export_png changed to a scale: the export at that size.
func exportAt(id, replaces, expected, name string) answers.Criterion {
	return answers.Criterion{ID: id, Kind: "test", Promise: "A board exports at a larger size.", Claim: "the export renders the board larger",
		Inputs: "a board of three notes, 800 by 600", Expected: expected, Suite: "internal/export", Name: name, Replaces: replaces}
}

// handInRevision hands the replan in and wants revision n stored.
func (w *world) handInRevision(n int) plans.Plan {
	w.t.Helper()
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != n {
		w.t.Fatalf("the hand-in: %+v, %v; want revision %d", res, err, n)
	}
	p, _ := w.stagesStored(n)
	return p
}

// wantHandInRefused hands the replan in and wants exactly findings.
func (w *world) wantHandInRefused(findings ...string) {
	w.t.Helper()
	res, err := w.stagesFile(stagesStepReplan, map[string]any{})
	if err != nil || res.Revision != 0 || !slices.Equal(res.Findings, findings) {
		w.t.Fatalf("the hand-in: %+v, %v; want refused with %q", res, err, findings)
	}
}

// wantCardAsFiled wants card key of p to hold the entry revision 1 gave it.
func (w *world) wantCardAsFiled(p plans.Plan, key string) plans.PlanCard {
	w.t.Helper()
	first, _ := w.stagesStored(1)
	i, j := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == key }), slices.IndexFunc(first.Cards, func(c plans.PlanCard) bool { return c.Key == key })
	if i < 0 || j < 0 || !reflect.DeepEqual(p.Cards[i], first.Cards[j]) {
		w.t.Fatalf("card %s: %+v; want its entry of revision 1", key, p.Cards)
	}
	return p.Cards[i]
}

// A replan replaces a criterion that a merged card cites: the merged
// card's entry stays as filed, its citation is history and reads as the
// replacement, and factoryd writes the integration card's items, so its
// sixth cites the replacement. The merged card writes no new test, so
// the hand-in is refused until a card carries it: here the integration
// card, which no other card's citation of export_png_2x keeps from it.
// The revision files its cards.
func TestAReplacedCriterionThatAMergedCardCitesFiles(t *testing.T) {
	w := evolveReplan(t, "export")
	if res := w.draft(policy.ToolPutCriterion, exportAt("export_png_2x", "export_png", "a PNG of 1600 by 1200", "TestExportPNGDouble")); len(res.Findings) > 0 {
		t.Fatalf("the replacement: %q", res.Findings)
	}
	w.wantHandInRefused(criterionNotCarried("export_png_2x", "TestExportPNGDouble", "internal/export"))
	w.integrationWritesExport()
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: "export_png_2x"}).Text; !strings.HasPrefix(got, "criterion export_png_2x: cited by export, integration, 0 findings.\n") {
		t.Fatalf("the read of the replacement:\n%s", got)
	}
	p := w.handInRevision(2)
	export := w.wantCardAsFiled(p, "export")
	if export.Acceptance[0].Criterion != "export_png" || !maps.Equal(p.Replaced, map[string]string{"export_png": "export_png_2x"}) {
		t.Fatalf("export cites %q, replaced %v; want export_png as filed and export_png -> export_png_2x", export.Acceptance[0].Criterion, p.Replaced)
	}
	if current, known := p.Current("export_png"); current != "export_png_2x" || !known || !p.Cites(export, "export_png_2x") || p.Cites(export, "export_png") {
		t.Fatalf("export_png reads as %q, %t; want export_png_2x, which the export card works on", current, known)
	}
	if integration := p.Cards[len(p.Cards)-1]; integration.Key != "integration" || len(integration.Acceptance) != 10 || integration.Acceptance[5].Criterion != "export_png_2x" {
		t.Fatalf("the integration card's items %+v; want 10, the sixth citing export_png_2x", integration.Acceptance)
	}
	if b, err := w.pg.CardBrief(context.Background(), "t-export"); err != nil || len(b.Criteria) != 1 || b.Criteria[0].ID != "export_png_2x" {
		t.Fatalf("the export card's brief: criteria %+v, %v; want export_png_2x", b.Criteria, err)
	}
	w.mustRequest("t-plan", 2)
	w.stagesConfirm(2)
	if ref := w.mustRequest("t-plan", 2); len(ref.Refused) > 0 || len(ref.Filed) != 8 {
		t.Fatalf("the filing of revision 2: %+v; want the issues of its 8 cards", ref)
	}
}

// A feature card in work that cites a replaced criterion keeps its entry,
// so the hand-in tells it to stop and go on under a new key, and no card
// carries the replacement's test yet. The integration card, not started,
// takes items factoryd writes.
func TestACardInWorkThatCitesAReplacedCriterionIsToldToStop(t *testing.T) {
	w := whiteboardReplan(t)
	w.stagesCardTask("export", w.f.AddIssue(repo, "alice", "Card export", "Build export.").Number, "running", "")
	if res := w.draft(policy.ToolPutCriterion, exportAt("export_png_2x", "export_png", "a PNG of 1600 by 1200", "TestExportPNGDouble")); len(res.Findings) > 0 {
		t.Fatalf("the replacement: %q", res.Findings)
	}
	w.wantHandInRefused(criterionNotCarried("export_png_2x", "TestExportPNGDouble", "internal/export"),
		"card export: acceptance item 1 cites export_png, and export_png_2x replaces it. The card started against revision 1, so its entry stays: plan_drop export with stops_running true to stop it, and put its work under a new key citing export_png_2x")
}

// A replan retires a criterion that a merged card cites alone: the merged
// card's entry stays, its citation is history that works on no criterion,
// and the integration card's items, which factoryd writes, leave it.
func TestARetiredCriterionThatAMergedCardCitesFiles(t *testing.T) {
	w := evolveReplan(t, "notes")
	wantText(t, "the retirement", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "criterion", ID: "sticky_colors", Reason: "The palette is gone."}),
		"dropped criterion sticky_colors. Merged cards keep their citation as history: notes. put_criterion with id sticky_colors alone puts it back as revision 1 holds it.")
	p := w.handInRevision(2)
	notes := w.wantCardAsFiled(p, "notes")
	if current, known := p.Current("sticky_colors"); current != "" || !known || !maps.Equal(p.Replaced, map[string]string{"sticky_colors": ""}) {
		t.Fatalf("sticky_colors reads as %q, %t, replaced %v; want a criterion the plan retired", current, known, p.Replaced)
	}
	for _, c := range p.Criteria {
		if p.Cites(notes, c.ID) {
			t.Fatalf("the notes card works on %s; want no criterion", c.ID)
		}
	}
	if integration := p.Cards[len(p.Cards)-1]; len(integration.Acceptance) != 9 || slices.ContainsFunc(integration.Acceptance, func(it plans.PlanItem) bool { return it.Criterion == "sticky_colors" }) {
		t.Fatalf("the integration card's items %+v; want 9, none citing sticky_colors", integration.Acceptance)
	}
	w.mustRequest("t-plan", 2)
	w.stagesConfirm(2)
	if ref := w.mustRequest("t-plan", 2); len(ref.Refused) > 0 || len(ref.Filed) != 8 {
		t.Fatalf("the filing of revision 2: %+v; want the issues of its 8 cards", ref)
	}
}

// A criterion replaced twice, over two replans, reads through both: the
// merged card's citation of the first id works on the third.
func TestACriterionReplacedTwiceReadsThroughTheChain(t *testing.T) {
	w := evolveReplan(t, "export")
	if res := w.draft(policy.ToolPutCriterion, exportAt("export_png_2x", "export_png", "a PNG of 1600 by 1200", "TestExportPNGDouble")); len(res.Findings) > 0 {
		t.Fatalf("the first replacement: %q", res.Findings)
	}
	w.integrationWritesExport()
	w.handInRevision(2)
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "Three times the size.", "revision": 2}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	if res := w.draft(policy.ToolPutCriterion, exportAt("export_png_3x", "export_png_2x", "a PNG of 2400 by 1800", "TestExportPNGTriple")); len(res.Findings) > 0 {
		t.Fatalf("the second replacement: %q", res.Findings)
	}
	p := w.handInRevision(3)
	export := w.wantCardAsFiled(p, "export")
	if want := map[string]string{"export_png": "export_png_2x", "export_png_2x": "export_png_3x"}; !maps.Equal(p.Replaced, want) {
		t.Fatalf("replaced %v, want %v", p.Replaced, want)
	}
	if current, _ := p.Current("export_png"); current != "export_png_3x" || !p.Cites(export, "export_png_3x") {
		t.Fatalf("export_png reads as %q; want export_png_3x", current)
	}
}

// A draft goes back to the filed revision item by item without a field
// typed again: a put of a filed criterion's id alone puts it back as the
// revision holds it and takes back its replacement, a put of a dropped
// card's key alone puts back its row and its brief, and the reads show
// the filed item while the draft's differs. The hand-in of the draft that
// results stores no revision: the newest is the answer.
func TestADraftGoesBackToTheFiledRevisionByIDsAlone(t *testing.T) {
	w := evolveReplan(t, "export")
	first, _ := w.stagesStored(1)
	if res := w.draft(policy.ToolPutCriterion, exportAt("export_png_2x", "export_png", "a PNG of 1600 by 1200", "TestExportPNGDouble")); len(res.Findings) > 0 {
		t.Fatalf("the replacement: %q", res.Findings)
	}
	wantRefused(t, "export_png retyped wrong", w.draft(policy.ToolPutCriterion, map[string]any{"id": "export_png", "kind": "test", "expected": "a PNG"}),
		`put_criterion: an id never changes its meaning: revision 1 holds export_png with another definition. Put it under a new id with "replaces": "export_png", or put the id alone to put it back as revision 1 holds it`)
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: "export_png"}).Text; !strings.HasPrefix(got,
		"criterion export_png leaves the plan's criteria with the filing: replaced by export_png_2x. put_criterion with its id alone puts it back as revision 1 holds it:\n```json\n{\n  \"id\": \"export_png\",") ||
		!strings.Contains(got, `"expected": "a PNG of 800 by 600",`) {
		t.Fatalf("the read of export_png:\n%s", got)
	}
	if got := w.draft(policy.ToolPutCriterion, map[string]any{"id": "export_png"}).Text; !strings.HasPrefix(got,
		"stored criterion export_png (back as revision 1 holds it). export_png_2x, which replaced it, leaves the draft's criteria. No findings on this criterion.\n") {
		t.Fatalf("export_png back:\n%s", got)
	}
	w.putCard(draftCard{Card: answers.Card{Key: "sync", Title: "Live sync, again"}})
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "sync"}).Text; !strings.Contains(got,
		"Revision 1 files its row otherwise:\n```json\n{\n  \"key\": \"sync\",\n  \"role\": \"feature\",\n  \"title\": \"Live sync between two clients\",") ||
		!strings.HasSuffix(got, "To take the draft's change back, plan_drop card sync, then put_card with its key alone.\n") || strings.Contains(got, "files another brief") {
		t.Fatalf("the read of the changed card:\n%s", got)
	}
	wantText(t, "the drop of the changed card", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "sync", Reason: "The change is withdrawn."}),
		"dropped card sync. No card's depends_on names it. put_card with key sync alone puts it back as revision 1 files it.")
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "sync"}).Text; !strings.HasPrefix(got,
		"card sync leaves the plan with the filing. put_card with its key alone puts it back with its brief, as revision 1 files it:\n```json\n{\n  \"key\": \"sync\",") {
		t.Fatalf("the read of the dropped card:\n%s", got)
	}
	if got := w.draft(policy.ToolPutCard, map[string]any{"key": "sync"}).Text; !strings.HasPrefix(got, "stored card sync (back as revision 1 holds it). No findings on this card.\n") {
		t.Fatalf("sync back:\n%s", got)
	}
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "sync"}).Text; strings.Contains(got, "Revision 1") {
		t.Fatalf("the read of the card as filed names the revision:\n%s", got)
	}
	if p := w.handInRevision(1); !reflect.DeepEqual(p, first) {
		t.Fatalf("the hand-in stored %+v; want revision 1 as filed", p)
	}
}

// A replan whose draft is the filed revision again ends on that
// revision: the hand-in stores none, its filing keeps the plan's four
// cards and files no new one, which ends the plan card done, and the
// plan's issue and its replan row say it changed nothing, asked by the
// human's later message to the planner, which replaced the replan's note.
// The foundation card, which the pending replan kept from starting, starts
// with the filing.
func TestAnUnchangedReplanEndsOnTheFiledRevision(t *testing.T) {
	w := stagesWorld(t)
	w.mustRequest("t-plan", 1)
	w.stagesConfirm(1)
	before := w.mustRequest("t-plan", 1)
	if len(before.Filed) != 4 {
		t.Fatalf("revision 1 filed %+v; want its 4 cards", before)
	}
	cards := w.cardsByKey()
	w.cfg.Workflows = factoryd.BoundedWorkflows{Workflows: w.wf, Store: w.pg, Timelines: w.objects, Policy: func() policy.Tree { return w.version.Tree }}
	w.withCompletion()
	w.setStatus("t-plan", "running")
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "Keep it as it is.", "revision": 1}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	steered := time.Date(2030, 1, 2, 3, 4, 0, 0, time.UTC)
	if _, err := w.pg.Record(context.Background(), kernel.Event{Repository: repo, TaskID: "t-plan", IssueNumber: 1, Kind: kernel.EventCardSteered,
		Actor: "sebastian", Via: kernel.ViaConsole, At: steered, Detail: map[string]any{"text": "I withdraw my change. Keep revision 1 as it was filed."}}); err != nil {
		t.Fatal(err)
	}
	w.handInRevision(1)
	ref := w.mustRequest("t-plan", 1)
	if len(ref.Refused) > 0 || !slices.Equal(ref.Filed, before.Filed) {
		t.Fatalf("the filing after the replan: %+v; want revision 1's issues %v", ref, before.Filed)
	}
	if after := w.cardsByKey(); !maps.EqualFunc(after, cards, func(a, b kernel.Task) bool { return a.ID == b.ID }) {
		t.Fatalf("the cards after the replan %v; want %v", keysOf(after), keysOf(cards))
	}
	if k := w.cardsByKey()["foundation"]; k.AdmittedAt == nil {
		t.Fatalf("the foundation card waits after the filing: %q", k.QueueReason)
	}
	comments := w.issueCommentsOn(1)
	if want := "Replanned at revision 1: changed nothing, kept 4.\nAsked by sebastian at 2030-01-02 03:04 UTC: I withdraw my change. Keep revision 1 as it was filed."; !slices.Contains(comments, want) {
		t.Fatalf("the plan's comments %q; want %q", comments, want)
	}
	rows, err := w.pg.TaskEventsOfKind(context.Background(), "t-plan", kernel.EventPlanReplanned, 10)
	rows = slices.DeleteFunc(rows, func(e kernel.Event) bool { return e.Detail["key"] != nil }) // a card's own row of the filing
	if err != nil || len(rows) != 1 || rows[0].Detail["by"] != "sebastian" || rows[0].Detail["comment"] != "I withdraw my change. Keep revision 1 as it was filed." {
		t.Fatalf("the replan's plan_replanned rows %+v, %v; want one naming sebastian's message as its cause", rows, err)
	}
}

// The drop of a replacement leaves the criterion it replaced retired,
// names the card whose citation of that one worked on the replacement,
// and names the put that brings that one back.
func TestTheDropOfAReplacementRetiresWhatItReplaced(t *testing.T) {
	w := whiteboardReplan(t)
	if res := w.draft(policy.ToolPutCriterion, exportAt("export_png_2x", "export_png", "a PNG of 1600 by 1200", "TestExportPNGDouble")); len(res.Findings) > 0 {
		t.Fatalf("the replacement: %q", res.Findings)
	}
	wantText(t, "the drop of the replacement", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "criterion", ID: "export_png_2x", Reason: "The size stays."}),
		"dropped criterion export_png_2x. Cards that cite it: export. Criterion export_png, which it replaced, is now retired. put_criterion with id export_png alone puts it back as revision 1 holds it.")
}

// A replan's read of the spec shows the filed spec while the draft's
// differs, so a change to it can be put back field by field.
func TestTheReadOfAChangedSpecShowsTheFiledOne(t *testing.T) {
	w := whiteboardReplan(t)
	spec, _, _ := whiteboard()
	if res := w.draft(policy.ToolPutSpec, map[string]any{"outcome": "A board."}); len(res.Findings) > 0 {
		t.Fatalf("the change: %q", res.Findings)
	}
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "spec"}).Text; !strings.Contains(got,
		"Revision 1 files it otherwise:\n```json\n{\n  \"outcome\": \""+spec.Spec.Outcome+"\",") {
		t.Fatalf("the read of the changed spec:\n%s", got)
	}
	if res := w.draft(policy.ToolPutSpec, map[string]any{"outcome": spec.Spec.Outcome}); len(res.Findings) > 0 {
		t.Fatalf("the change back: %q", res.Findings)
	}
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "spec"}).Text; strings.Contains(got, "Revision 1") {
		t.Fatalf("the read of the spec as filed names the revision:\n%s", got)
	}
	w.handInRevision(1)
}
