package planning_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const exportSummary = "It renders a board to a PNG at twice its size. A test exports a board of three notes and checks the image size."

// A replan that changes one card of the whiteboard's eight is one put and
// one hand-in: the draft starts as revision 1, the put stores the one
// field, and revision 2 is revision 1 but for that card's summary.
func TestAReplanOfOneCardIsOnePutAndOneHandIn(t *testing.T) {
	w := whiteboardReplan(t)
	before, _ := w.stagesStored(1)
	wantText(t, "the put", w.draft(policy.ToolPutCard, map[string]any{"key": "export", "summary": exportSummary}),
		"stored card export (changed: summary). No findings on this card.\nThe filing would pass: file it with file_replan.")
	res, err := w.stagesFile(stagesStepReplan, map[string]any{})
	if err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in: %+v, %v; want revision 2", res, err)
	}
	want := before
	want.Cards = slices.Clone(before.Cards)
	i := slices.IndexFunc(want.Cards, func(c plans.PlanCard) bool { return c.Key == "export" })
	want.Cards[i].Summary = exportSummary
	if got, _ := w.stagesStored(2); !reflect.DeepEqual(got, want) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		t.Fatalf("revision 2:\n%s\nwant\n%s", gb, wb)
	}
	if got := w.kindRows(stagesStepReplan, "card"); !slices.Equal(got, []string{"put export 0"}) {
		t.Fatalf("rows %q, want the one put", got)
	}
}

// A card, a criterion or the spec a replan leaves untouched stays: a
// hand-in that gives the summary alone stores revision 2 with revision
// 1's spec, criteria and eight cards, and a hand-in that gives nothing
// changes nothing, so it stores no revision.
func TestAReplanKeepsWhatItLeavesUntouched(t *testing.T) {
	w := whiteboardReplan(t)
	before, _ := w.stagesStored(1)
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != 1 {
		t.Fatalf("a hand-in of nothing: %+v, %v; want revision 1 as it is", res, err)
	}
	w = whiteboardReplan(t)
	const summary = "The board first, then its notes and tools, then the acceptance tests."
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{"summary": summary}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("a hand-in of the summary: %+v, %v; want revision 2", res, err)
	}
	want := before
	want.Summary = summary
	if got, _ := w.stagesStored(2); !reflect.DeepEqual(got, want) {
		t.Fatalf("revision 2 %+v\nwant %+v", got, want)
	}
}

// A draft tool called after the hand-in, before any run started a draft
// of revision 1, is refused and starts no draft, so nothing it would put
// reaches the next replan, whose run starts the draft as revision 1's copy.
func TestADraftToolAfterTheHandInStartsNoDraft(t *testing.T) {
	w := whiteboardWorld(t)
	_, _, cards := whiteboard()
	for _, c := range cards {
		w.putCard(c)
	}
	if res, err := w.stagesFile(stagesStepCards, answers.CardsAnswer{}); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v, %v", res, err)
	}
	wantRefused(t, "the list", w.draft(policy.ToolPlanList, answers.PlanList{}),
		"plan_list: the plan is filed as revision 1, this session's answer: a change to it is a replan. End the session")
	wantRefused(t, "the put", w.draft(policy.ToolPutCard, map[string]any{"key": "export", "summary": exportSummary}),
		"put_card: the plan is filed as revision 1, this session's answer: a change to it is a replan. End the session")
	if _, ok, err := w.pg.PlanDraft(context.Background(), "t-plan"); err != nil || ok {
		t.Fatalf("a draft after the refused calls: %t, %v; want none", ok, err)
	}
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "Group the notes.", "revision": 1}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	before, _ := w.stagesStored(1)
	got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "export"}).Text
	i := slices.IndexFunc(before.Cards, func(c plans.PlanCard) bool { return c.Key == "export" })
	if !strings.HasPrefix(got, "card export: drafted, 0 findings on its row.\n") || !strings.Contains(got, before.Cards[i].Summary) || strings.Contains(got, exportSummary) {
		t.Fatalf("the replan's export card:\n%s\nwant revision 1's", got)
	}
}

// replanRecordWorld is a world whose plan t-plan filed revision 1 as its
// one round: foundation, links-api, redirects, ui, docs, stats and the
// integration card, and whose cards stand so: foundation merged on main
// (#10), links-api running (#11), redirects closed (#12), ui merged and
// taken off main (#13), docs failed before it started (#15), stats queued
// and never started (#14), the integration card not filed. ana's replan
// of revision 1 is pending.
func replanRecordWorld(t *testing.T) *world {
	t.Helper()
	w := stagesWorldWith(t, nil, func(step string, part map[string]any) {
		if step != stagesStepCards {
			return
		}
		cards := part["cards"].([]any)
		part["cards"] = append(cards[:3:3], stagesCardMap(t, stagesCard("ui", "feature", "links_crud")), stagesCardMap(t, stagesCard("docs", "feature", "links_crud")),
			stagesCardMap(t, stagesCard("stats", "feature", "redirect_302")), cards[3])
	})
	w.withCompletion()
	w.stagesCardTask("foundation", 10, "done", "m-foundation")
	w.stagesCardTask("links-api", 11, "running", "")
	w.stagesCardTask("redirects", 12, "closed", "")
	w.stagesCardTask("ui", 13, "done", "m-ui")
	w.exec(`UPDATE tasks SET reverted_at = now() WHERE id = 't-ui'`)
	w.stagesCardTask("stats", 14, "queued", "")
	w.stagesCardTask("docs", 15, "failed", "")
	w.exec(`UPDATE tasks SET plan_revision = 0 WHERE id IN ('t-stats', 't-docs')`)
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "Count the clicks.", "revision": 1}); err != nil {
		t.Fatal(err)
	}
	return w
}

// The replan's draft is revision 1 without the cards that ended, which
// the list shows as rows of the record; the hand-in would refuse, as the
// closed redirects card carried redirect_302's test. Each rule of what a replan
// may change refuses at the one put or drop that would break it, storing
// nothing. What passes them files: a card that goes on from the closed
// one and carries its test and the running card's, and the drop of the
// running card that says it stops the card.
func TestAReplanRefusesAtThePutWhatItMayNotChange(t *testing.T) {
	w := replanRecordWorld(t)
	w.startRun("t-plan")
	wantText(t, "the cards' list", w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}), "Cards: 4\n"+
		`  foundation   foundation   done #10     depends on -  cites all_green                            0 findings  brief stored  "Card foundation"`+"\n"+
		`  links-api    feature      in work #11  depends on -  cites links_crud                           0 findings  brief stored  "Card links-api"`+"\n"+
		`  stats        feature      drafted #14  depends on -  cites redirect_302                         0 findings  brief stored  "Card stats"`+"\n"+
		`  integration  integration  drafted      depends on -  cites links_crud, redirect_302, all_green  0 findings  brief stored  "Card integration"`+"\n"+
		"Ended cards of the record, not in the draft. Their keys are spent:\n"+
		`  docs       #15  ended failed        "Card docs"`+"\n"+
		`  redirects  #12  ended closed        "Card redirects"`+"\n"+
		`  ui         #13  was taken off main  "Card ui"`+"\n"+
		"The filing would refuse:\n  - "+criterionNotCarried("redirect_302", "TestRedirect", "internal/links"))
	fresh := func(key, from string) draftCard {
		c := stagesCard(key, "feature", "redirect_302")
		c.Directories, c.From = []string{"internal/links"}, from
		c.Acceptance = append(c.Acceptance, answers.Item{Criterion: "links_crud", Text: "TestCreateLink in internal/links: a link is kept"})
		return c
	}
	for _, c := range []struct {
		name string
		tool string
		args any
		want string
	}{
		{"a change of the merged card", policy.ToolPutCard, map[string]any{"key": "foundation", "title": "The foundation, again"},
			"put_card: card foundation is merged and on main, so its entry stays as it is. Put a new card under a new key that changes its work"},
		{"a brief of the merged card", policy.ToolWriteBrief, answers.BriefWrite{Key: "foundation", Text: "Build the foundation again."},
			"write_brief: card foundation is merged and on main, so its entry stays as it is. Put a new card under a new key that changes its work"},
		{"an edit of the running card's brief", policy.ToolEditBrief, answers.BriefEdit{Key: "links-api", Old: "Build", New: "Make"},
			"edit_brief: card links-api started against revision 1, so its entry stays as revision 1 has it. Leave it, or plan_drop it with stops_running true to stop it"},
		{"a drop of the merged card", policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "foundation", Reason: "It is built."},
			"plan_drop: card foundation is merged and on main, so it stays in the plan. If its work must come off main, ask the human in a question of this revision"},
		{"a drop of the running card that does not say it stops the card", policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "redirects-2 takes its place."},
			"plan_drop: card links-api (#11) is in work: it started against revision 1, and a drop stops it. If the plan still needs this work, leave the card in the draft under its key. If the work must stop, call plan_drop again with stops_running true"},
		{"a change of the running card's entry", policy.ToolPutCard, map[string]any{"key": "links-api", "directories": []string{"internal/api"}},
			"put_card: card links-api started against revision 1, so its entry stays as revision 1 has it. Leave it, or plan_drop it with stops_running true to stop it"},
		{"the closed card's key", policy.ToolPutCard, stagesCard("redirects", "feature", "redirect_302"),
			`put_card: card redirects ended closed, so its key is spent. Put a new card under a new key with "from": "redirects" to go on from its work`},
		{"the key of a card that failed before it started", policy.ToolPutCard, stagesCard("docs", "feature", "links_crud"),
			"put_card: card docs ended failed before it started, so its key is spent. Put its work under a new key"},
		{"the key of the card taken off main", policy.ToolPutCard, stagesCard("ui", "feature", "links_crud"),
			`put_card: card ui was taken off main, so its key is spent. Put a new card under a new key with "from": "ui" to land it again from salvage`},
		{"a from of no card", policy.ToolPutCard, fresh("redirects-2", "nope"),
			"put_card: from nope names no card of this plan's record. Name an old card's key, or #<issue> of a card the record lists without a key"},
		{"a from of the merged card", policy.ToolPutCard, fresh("redirects-2", "foundation"),
			"put_card: from foundation, which merged: its work is on main, so leave from out and start from main"},
		{"a from of a card the draft holds", policy.ToolPutCard, fresh("redirects-2", "links-api"),
			"put_card: from links-api, which the draft still holds: plan_drop links-api first, or leave from out"},
		{"an old key with a from", policy.ToolPutCard, map[string]any{"key": "stats", "from": "redirects"},
			"put_card: card stats is a row of the plan's record, so it cannot start from another card. Put a new card under a new key with from"},
	} {
		wantRefused(t, c.name, w.draft(c.tool, c.args), c.want)
	}
	if rows := w.kindRows(stagesStepReplan, ""); len(rows) != 0 {
		t.Fatalf("rows %q: a refusal stores nothing", rows)
	}
	wantText(t, "a card that goes on from the closed one", w.draft(policy.ToolPutCard, fresh("redirects-2", "redirects")),
		"stored card redirects-2 (new). Its brief is missing: write_brief stores it. No findings on this card.\nThe filing still lacks 1 thing: plan_list shows them.")
	wantText(t, "its brief", w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "redirects-2", Text: "Build redirects-2."}),
		"stored the brief of card redirects-2 (new). No findings on this brief.\nThe filing would pass: file it with file_replan.")
	wantText(t, "the running card's drop", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "redirects-2 takes its place.", StopsRunning: true}),
		"dropped card links-api. No card's depends_on names it. Its card stops when the hand-in passes, before the plan is confirmed. put_card with key links-api alone puts it back as revision 1 files it.")
	wantRefused(t, "the dropped key back", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "title": "Card links-api, again"}),
		"put_card: card links-api started against revision 1, so its entry stays as revision 1 has it. Leave it, or plan_drop it with stops_running true to stop it")
	before, _ := w.stagesStored(1)
	res, err := w.stagesFile(stagesStepReplan, map[string]any{})
	if err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in: %+v, %v; want revision 2", res, err)
	}
	got, _ := w.stagesStored(2)
	var keys []string
	for _, c := range got.Cards {
		keys = append(keys, c.Key)
	}
	if want := []string{"foundation", "stats", "integration", "redirects-2"}; !slices.Equal(keys, want) {
		t.Fatalf("revision 2 holds %q, want %q", keys, want)
	}
	if !reflect.DeepEqual(got.Cards[0], before.Cards[0]) || got.Cards[3].Stage != "" || got.Cards[3].From != "redirects" {
		t.Fatalf("revision 2's cards %+v; want the foundation as revision 1 holds it and redirects-2 of the plan's one stage from redirects", got.Cards)
	}
	if k := w.task("t-links-api"); k.Status != "closed" {
		t.Fatalf("links-api %s; want it stopped, closed", k.Status)
	}
}

// A card that ended after the run copied the plan is judged at the
// hand-in, not first at the filing: its row shows how it ended, the list
// and the hand-in refuse it naming the drop, and once dropped the plan
// files without it.
func TestAReplanRefusesACardThatEndedAfterTheCopy(t *testing.T) {
	w := replanRecordWorld(t)
	w.startRun("t-plan")
	c := stagesCard("redirects-2", "feature", "redirect_302")
	c.Directories, c.From = []string{"internal/links"}, "redirects"
	c.Acceptance = append(c.Acceptance, answers.Item{Criterion: "links_crud", Text: "TestCreateLink in internal/links: a link is kept"})
	w.putCard(c)
	w.setStatus("t-links-api", "failed")
	const ended = `card links-api ended failed, so its key is spent: plan_drop links-api if the draft holds it, and put a new card under a new key with "from": "links-api" to go on from its work`
	got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}).Text
	if !strings.Contains(got, "\n  links-api    feature      ended failed #11  depends on -") || !strings.HasSuffix(got, "The filing would refuse:\n  - "+ended) {
		t.Fatalf("the list:\n%s", got)
	}
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || !slices.Equal(res.Findings, []string{ended}) {
		t.Fatalf("the hand-in: %+v, %v; want %q", res, err, ended)
	}
	if res := w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "It failed."}); len(res.Findings) > 0 {
		t.Fatalf("the drop: %q", res.Findings)
	}
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in after the drop: %+v, %v; want revision 2", res, err)
	}
}

// A running card that merges after its drop is on main, so the hand-in
// refuses the revision that lacks it; a put of its key alone puts it back,
// and the revision files with it as revision 1 has it.
func TestAReplanKeepsACardThatMergedAfterItsDrop(t *testing.T) {
	w := replanRecordWorld(t)
	w.startRun("t-plan")
	c := stagesCard("redirects-2", "feature", "redirect_302")
	c.Directories, c.From = []string{"internal/links"}, "redirects"
	c.Acceptance = append(c.Acceptance, answers.Item{Criterion: "links_crud", Text: "TestCreateLink in internal/links: a link is kept"})
	w.putCard(c)
	if res := w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "redirects-2 takes its place.", StopsRunning: true}); len(res.Findings) > 0 {
		t.Fatalf("the drop: %q", res.Findings)
	}
	w.setStatus("t-links-api", "merged")
	if err := w.pg.SetTaskMergeCommit(context.Background(), "t-links-api", "m-links-api"); err != nil {
		t.Fatal(err)
	}
	const lost = "Card links-api is merged and on main, so the plan keeps it. Call put_card with key links-api and no other field"
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || !slices.Equal(res.Findings, []string{lost}) {
		t.Fatalf("the hand-in: %+v, %v; want %q", res, err, lost)
	}
	if res := w.draft(policy.ToolPutCard, map[string]any{"key": "links-api"}); len(res.Findings) > 0 {
		t.Fatalf("the put: %q", res.Findings)
	}
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in with the card: %+v, %v; want revision 2", res, err)
	}
	before, _ := w.stagesStored(1)
	got, _ := w.stagesStored(2)
	entry := func(p plans.Plan) plans.PlanCard {
		return p.Cards[slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == "links-api" })]
	}
	if !reflect.DeepEqual(entry(got), entry(before)) {
		t.Fatalf("links-api in revision 2 is %+v, want %+v", entry(got), entry(before))
	}
}

// A running card whose session asks for a cut while the planner works ends
// closed: the finding names the read that shows what it asked for.
func TestAReplanShowsWhatACardThatStoppedMeanwhileAsked(t *testing.T) {
	w := replanRecordWorld(t)
	w.startRun("t-plan")
	w.setStatus("t-links-api", "closed")
	w.putTimeline("t-links-api", `{"step":"replan_stop","work":"Split the read from the write."}`+"\n")
	const ended = `card links-api ended closed, so its key is spent: plan_drop links-api if the draft holds it, and put a new card under a new key with "from": "links-api" to go on from its work. ` +
		"Its work came back to the planner with a note. Drop the card. Then read the note with plan_read of card links-api"
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}).Text; !strings.Contains(got, ended) {
		t.Fatalf("the list lacks %q:\n%s", ended, got)
	}
	if res := w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "It asked for a cut."}); len(res.Findings) > 0 {
		t.Fatalf("the drop: %q", res.Findings)
	}
	wantText(t, "the read", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}),
		"card links-api (#11) is a row of the plan's record, no card of the draft: it ended closed. Its key is spent; its record is card-11.md in your clone.\n"+
			"Its work came back to the planner with this note:\n```\nSplit the read from the write.\n```\n")
}

// The note is the card's own: a card that the replan stopped, or that a
// revision dropped, holds the factory's reason there, and the planner reads
// none.
func TestAReplanShowsNoNoteOfACardTheFactoryStopped(t *testing.T) {
	for _, by := range []string{"the replan", "a revision's drop"} {
		t.Run(by, func(t *testing.T) {
			w := replanRecordWorld(t)
			if by == "the replan" {
				if err := w.runner.Timeline().Append(t.Context(), "t-plan", "group_revert_ended", map[string]any{"stops": []string{"t-links-api"}}); err != nil {
					t.Fatal(err)
				}
			} else {
				w.reviseWithout("links-api", nil)
			}
			w.startRun("t-plan")
			w.setStatus("t-links-api", "closed")
			w.putTimeline("t-links-api", `{"step":"replan_stop","work":"stopped for the replan of plan #1"}`+"\n")
			read := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}).Text + w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}).Text
			if strings.Contains(read, "came back to the planner") || strings.Contains(read, "stopped for the replan") {
				t.Fatalf("the planner reads the factory's reason as a note:\n%s", read)
			}
		})
	}
}

// reviseWithout stores revision 2 of t-plan, revision 1 without card key
// and with takeOff in its take-off. It files no cards.
func (w *world) reviseWithout(key string, takeOff []string) {
	w.t.Helper()
	p, _ := w.stagesStored(1)
	p.Cards = slices.DeleteFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == key })
	p.TakeOffMain = takeOff
	raw, err := json.Marshal(p)
	if err != nil {
		w.t.Fatal(err)
	}
	if n, err := w.pg.AddPlanRevision(w.t.Context(), "t-plan", raw, "sha-2"); err != nil || n != 2 {
		w.t.Fatalf("revision %d, %v; want 2", n, err)
	}
}

// Revision 2 takes merged card links-api off main and never files, so the
// card is still on main: the next draft holds it as revision 1 has it.
func TestAReplanKeepsACardWhoseTakeOffNeverFiled(t *testing.T) {
	w := replanRecordWorld(t)
	w.setStatus("t-links-api", "merged")
	if err := w.pg.SetTaskMergeCommit(t.Context(), "t-links-api", "m-links-api"); err != nil {
		t.Fatal(err)
	}
	if err := w.runner.Timeline().Append(t.Context(), "t-plan", "filing", map[string]any{"revision": 1}); err != nil {
		t.Fatal(err)
	}
	w.reviseWithout("links-api", []string{"links-api"})
	w.startRun("t-plan")
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}).Text; !regexp.MustCompile(`(?m)^\s*links-api\s+\S+\s+done #11 `).MatchString(got) {
		t.Fatalf("the draft lacks links-api:\n%s", got)
	}
}

// A merged card and one in work keep their filed entry, whatever the door
// finds in it today: put back after a drop, it stores with no finding, so
// the hand-in passes. Its rung is gone from revision 1, which a new card's
// put is told of.
func TestACardPutBackAsFiledStoresWithNoFinding(t *testing.T) {
	for _, state := range []string{"merged", "running"} {
		t.Run(state, func(t *testing.T) {
			w := replanRecordWorld(t)
			w.exec(`UPDATE plan_revisions SET plan = jsonb_set(plan, '{cards}', (SELECT jsonb_agg(CASE WHEN c->>'key' = 'links-api' THEN c - 'rung' ELSE c END) FROM jsonb_array_elements(plan->'cards') c)) WHERE task_id = 't-plan'`)
			w.startRun("t-plan")
			if res := w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "Its work is not needed.", StopsRunning: true}); len(res.Findings) > 0 {
				t.Fatalf("the drop: %q", res.Findings)
			}
			if state == "merged" {
				w.setStatus("t-links-api", "merged")
				if err := w.pg.SetTaskMergeCommit(t.Context(), "t-links-api", "m-links-api"); err != nil {
					t.Fatal(err)
				}
			}
			if res := w.draft(policy.ToolPutCard, map[string]any{"key": "links-api"}); len(res.Findings) > 0 {
				t.Fatalf("the put: %q", res.Findings)
			}
			c := stagesCard("redirects-2", "feature", "redirect_302")
			c.Directories, c.From = []string{"internal/links"}, "redirects"
			w.putCard(c)
			if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
				t.Fatalf("the hand-in: %+v, %v; want revision 2", res, err)
			}
		})
	}
}

// A drafted card whose entry the draft changed and which then started
// against revision 1 is refused at the hand-in, and a put of revision 1's
// entry again files.
func TestAReplanRefusesACardThatStartedAfterItsPut(t *testing.T) {
	w := replanRecordWorld(t)
	w.startRun("t-plan")
	c := stagesCard("redirects-2", "feature", "redirect_302")
	c.Directories, c.From = []string{"internal/links"}, "redirects"
	c.Acceptance = append(c.Acceptance, answers.Item{Criterion: "links_crud", Text: "TestCreateLink in internal/links: a link is kept"})
	w.putCard(c)
	before, _ := w.stagesStored(1)
	stats := before.Cards[slices.IndexFunc(before.Cards, func(c plans.PlanCard) bool { return c.Key == "stats" })]
	if res := w.draft(policy.ToolPutCard, map[string]any{"key": "stats", "summary": "It counts the clicks of a link. A test clicks twice."}); len(res.Findings) > 0 {
		t.Fatalf("the put of stats: %q", res.Findings)
	}
	w.exec(`UPDATE tasks SET plan_revision = 1, status = 'running' WHERE id = 't-stats'`)
	const started = "card stats started against revision 1, so its entry stays as revision 1 has it: put it with that entry again, or plan_drop it with stops_running true to stop it"
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || !slices.Equal(res.Findings, []string{started}) {
		t.Fatalf("the hand-in: %+v, %v; want %q", res, err, started)
	}
	if res := w.draft(policy.ToolPutCard, map[string]any{"key": "stats", "summary": stats.Summary}); len(res.Findings) > 0 {
		t.Fatalf("the put of revision 1's entry: %q", res.Findings)
	}
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in with revision 1's entry: %+v, %v; want revision 2", res, err)
	}
}

// A card a human holds stays in the plan: its drop is refused with the
// hold, and the card stays in the draft.
func TestAReplanCannotDropAHeldCard(t *testing.T) {
	w := replanRecordWorld(t)
	w.startRun("t-plan")
	if ok, err := w.pg.SetCardHold(context.Background(), "t-links-api", kernel.CardHold{At: time.Now(), By: "ana", Reason: "the api waits for the new schema"}); err != nil || !ok {
		t.Fatalf("hold: %v, %v", ok, err)
	}
	wantRefused(t, "the held card's drop", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "Not needed."}),
		"plan_drop: card links-api (#11) is on hold: the api waits for the new schema. Only a human closes a held card, so it stays in the plan and gets the entry this revision gives it. "+
			"If the plan no longer needs it, ask in a question of this revision that the human close it or press “Release the hold” on the opened card")
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}); !strings.HasPrefix(got.Text, "card links-api: in work #11, 0 findings on its row.\n") {
		t.Fatalf("the read: %+v", got)
	}
}

// A refused hand-in loses nothing: the spec and the cards put stay in
// the draft, and a later put that fixes the one finding and a bare
// hand-in file them all.
func TestARefusedReplanKeepsItsDraft(t *testing.T) {
	w := whiteboardReplan(t)
	const summary = "The board first, then the tools, then the acceptance tests."
	_, _, cards := whiteboard()
	i := slices.IndexFunc(cards, func(c draftCard) bool { return c.Key == "export" })
	const line = " See export.go:12."
	intro := whiteboardCards[slices.IndexFunc(whiteboardCards, func(c whiteboardCard) bool { return c.key == "export" })].intro
	for _, put := range []struct {
		tool string
		args any
	}{
		{policy.ToolPutCard, map[string]any{"key": "export", "summary": exportSummary}},
		{policy.ToolPutSpec, map[string]any{"summary": summary}},
		{policy.ToolEditBrief, answers.BriefEdit{Key: "export", Old: intro, New: intro + line}},
	} {
		if res := w.draft(put.tool, put.args); len(res.Findings) > 0 {
			t.Fatalf("%s: %q", put.tool, res.Findings)
		}
	}
	const named = `plan: card export: The text names "export.go:12". Lines move with a merge. Name the function or the type, or quote a value in backticks.`
	res, err := w.stagesFile(stagesStepReplan, map[string]any{})
	if err != nil || !slices.Equal(res.Findings, []string{named}) {
		t.Fatalf("the hand-in: %+v, %v; want the line number refused", res, err)
	}
	wantRefusedRow(t, w, stagesStepReplan, res.Findings)
	if got := w.draft(policy.ToolPlanList, answers.PlanList{}).Text; !strings.HasSuffix(got, "The filing would refuse:\n  - "+named) {
		t.Fatalf("the list after the refusal:\n%s", got)
	}
	if res := w.draft(policy.ToolEditBrief, answers.BriefEdit{Key: "export", Old: line, New: ""}); len(res.Findings) > 0 {
		t.Fatalf("the fix: %q", res.Findings)
	}
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the fixed hand-in: %+v, %v; want revision 2", res, err)
	}
	got, _ := w.stagesStored(2)
	j := slices.IndexFunc(got.Cards, func(c plans.PlanCard) bool { return c.Key == "export" })
	if got.Summary != summary || got.Cards[j].Summary != exportSummary || got.Cards[j].Brief != cards[i].Brief {
		t.Fatalf("revision 2: summary %q, export %+v; want both puts and the brief", got.Summary, got.Cards[j])
	}
}

// A hand-in refused for a field file_replan does not take, as an old
// gateway's cards, stores nothing: the next hand-in files.
func TestARefusedFieldOfTheReplanDoesNotStick(t *testing.T) {
	w := whiteboardReplan(t)
	_, _, cards := whiteboard()
	raw, _ := json.Marshal(map[string]any{"summary": "The board first.", "cards": cards})
	const unknown = `file_replan: the answer does not decode: json: unknown field "cards"`
	if res, err := w.runner.FilePart(context.Background(), "t-plan", stagesStepReplan, raw); err != nil || !slices.Equal(res.Findings, []string{unknown}) {
		t.Fatalf("the hand-in with cards: %+v, %v; want %q", res, err, unknown)
	}
	const summary = "The board first, then its notes and tools, then the acceptance tests."
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{"summary": summary}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the next hand-in: %+v, %v; want revision 2", res, err)
	}
	if got, _ := w.stagesStored(2); got.Summary != summary {
		t.Fatalf("revision 2's summary %q, want %q", got.Summary, summary)
	}
}

// A cut of a card whose branch holds work needs the card that lands it:
// the hand-in without one is refused, the list says so, and a put of
// that card with the cut card in from, carrying the tests the ended cards
// carried, files. links_crud, which no card of the draft but the
// integration card cites, is the integration card's to carry; stats
// cites redirect_302 and lists no directory holding its suite, so no
// card carries it.
func TestACutsReplanNeedsTheCardThatLandsItsWork(t *testing.T) {
	w := replanRecordWorld(t)
	w.f.AddRepo(botUser+"/linkshort", map[string]string{"main.go": "package main\n"})
	w.f.Commit(botUser+"/linkshort", "factory/t-links-api", "links-api's half", map[string]string{"api.go": "package api\n"})
	w.setStatus("t-links-api", "closed")
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanCut, "card": "t-links-api", "work": "the half", "revision": 1, "stops": []string{"t-links-api"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{criterionNotCarried("redirect_302", "TestRedirect", "internal/links"),
		`the cut card #11 holds work on its branch: put the card that lands it with "from": "links-api"`}
	res, err := w.stagesFile(stagesStepReplan, map[string]any{})
	if err != nil || !slices.Equal(res.Findings, want) {
		t.Fatalf("the hand-in: %+v, %v; want %q", res, err, want)
	}
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}).Text; !strings.HasSuffix(got, "The filing would refuse:\n  - "+strings.Join(want, "\n  - ")) {
		t.Fatalf("the list:\n%s", got)
	}
	c := stagesCard("links-api-2", "feature", "links_crud")
	c.Directories, c.From = []string{"internal/links"}, "links-api"
	c.Acceptance = append(c.Acceptance, answers.Item{Criterion: "redirect_302", Text: "TestRedirect in internal/links: a slug redirects"})
	w.putCard(c)
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in with the card that lands the work: %+v, %v", res, err)
	}
}

// A revert's cards leave the draft once it passes: the list shows them
// coming off main, and neither their key nor a from of them can come back
// before the hand-in.
func TestTheRevertsCardsLeaveTheDraft(t *testing.T) {
	w := plancWorld(t)
	if ref := w.plancFiled(testPlan()); len(ref.Filed) != 4 {
		t.Fatalf("the children: %+v", ref)
	}
	w.plancMerge("links-api", "api.go", "package api\n")
	w.plancReplan(1, "the api is wrong", map[string]any{"off_main": true})
	part, _ := json.Marshal(answers.RevertAnswer{Cards: []answers.Revert{{Key: "links-api", Reason: "its work breaks the redirects"}}})
	if res, err := w.runner.FilePart(context.Background(), plancTask, "planner-revert", part); err != nil || len(res.Findings) > 0 {
		t.Fatalf("the revert: %+v, %v", res, err)
	}
	got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}).Text
	if strings.Contains(got, "  links-api ") || !strings.Contains(got, "\nComing off main after the filing: links-api (its work breaks the redirects).\n") {
		t.Fatalf("the list after the revert:\n%s", got)
	}
	wantRefused(t, "its key", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "title": "Links API"}),
		"put_card: card links-api comes off main with this replan, so the draft holds it no more and its key is spent. Put new work under a new key")
	c := stagesCard("links-api-2", "feature", "links_crud")
	c.From = "links-api"
	wantRefused(t, "a from of it", w.draft(policy.ToolPutCard, c),
		"put_card: from links-api, which this replan takes off main: its work leaves main only after the filing. Start from main, or leave from out")
}

// A replan that changes three lines of one card's brief is one edit and
// one hand-in: revision 2 is revision 1 but for those three lines of the
// export card's brief.
func TestAReplanOfThreeLinesOfABriefIsOneEdit(t *testing.T) {
	w := whiteboardReplan(t)
	before, _ := w.stagesStored(1)
	i := slices.IndexFunc(before.Cards, func(c plans.PlanCard) bool { return c.Key == "export" })
	const old = "Build the export: render the board's notes onto an image of the board's bounds and serve it as a download.\n\n" +
		"1. In internal/export, store the state through the board store's interface only, so the tests can run on the store in memory and the server on the real one.\n\n" +
		"2. In internal/export, answer every request with JSON in the shape the client already reads, and return a clear error with its status for a request it refuses."
	const changed = "Build the export: render the board's notes onto an image at twice the board's bounds and serve it as a download.\n\n" +
		"1. In internal/export, scale every note's place and size by two before it is drawn.\n\n" +
		"2. In internal/export, answer the export with a PNG whose width and height are twice the board's."
	rest, ok := strings.CutPrefix(before.Cards[i].Brief, old)
	if !ok {
		t.Fatalf("revision 1's export brief does not open with the three lines:\n%s", before.Cards[i].Brief)
	}
	wantText(t, "the edit", w.draft(policy.ToolEditBrief, answers.BriefEdit{Key: "export", Old: old, New: changed}),
		fmt.Sprintf("stored the brief of card export (changed: one passage, %d characters in place of %d). No findings on this brief.\nThe filing would pass: file it with file_replan.", len(changed), len(old)))
	res, err := w.stagesFile(stagesStepReplan, map[string]any{})
	if err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in: %+v, %v; want revision 2", res, err)
	}
	want := before
	want.Cards = slices.Clone(before.Cards)
	want.Cards[i].Brief = changed + rest
	if got, _ := w.stagesStored(2); !reflect.DeepEqual(got, want) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		t.Fatalf("revision 2:\n%s\nwant\n%s", gb, wb)
	}
	if got := w.kindRows(stagesStepReplan, ""); !slices.Equal(got, []string{"put export 0"}) {
		t.Fatalf("rows %q, want the one edit", got)
	}
}

// A revision stored before a rule came in can hold a criterion the rule
// refuses: revision 1's board_crud moved under proofs/. A replan that
// changes only the export card leaves board_crud as it is, and its
// hand-in raises the finding the filing would, so a revision a human is
// asked to confirm can be filed.
func TestAReplanJudgesWhatItLeavesUntouched(t *testing.T) {
	w := whiteboardWorld(t)
	_, _, cards := whiteboard()
	for _, c := range cards {
		w.putCard(c)
	}
	if res, err := w.stagesFile(stagesStepCards, answers.CardsAnswer{}); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v, %v", res, err)
	}
	if _, err := w.pg.DB().ExecContext(context.Background(), `UPDATE plan_revisions SET plan = jsonb_set(plan, '{criteria}',
			(SELECT jsonb_agg(CASE WHEN c->>'id' = 'board_crud' THEN jsonb_set(c, '{suite}', '"./proofs/board_crud"') ELSE c END ORDER BY o)
				FROM jsonb_array_elements(plan->'criteria') WITH ORDINALITY e(c, o)))
		WHERE task_id = 't-plan' AND revision = 1`); err != nil {
		t.Fatal(err)
	}
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "The export renders at twice the size.", "revision": 1}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	if res := w.draft(policy.ToolPutCard, map[string]any{"key": "export", "summary": exportSummary}); len(res.Findings) > 0 {
		t.Fatalf("the put: %q", res.Findings)
	}
	const found = `plan: criterion board_crud: suite "./proofs/board_crud" lies in a proofs directory, where the prover writes the extra promises' tests, which no card may list: ` +
		"name the package whose code the test checks, such as ./internal/board; the card that cites this criterion lists it and writes the test there"
	res, err := w.stagesFile(stagesStepReplan, map[string]any{})
	if err != nil || !slices.Contains(res.Findings, found) || res.Revision != 0 {
		t.Fatalf("the hand-in: %+v, %v; want refused with the finding on board_crud", res, err)
	}
	if n := slices.Index(res.Findings, found); slices.Contains(res.Findings[n+1:], found) {
		t.Fatalf("the hand-in names the finding twice: %q", res.Findings)
	}
}

// A replan's planner reads the plan's extra promises and changes none:
// plan_list lists each with its state and claim but a proposal no
// decision reached, which never was one, plan_read shows one
// whole, and a read of one as a criterion names where it is. Each is
// named holdout-<idx>, never by its own id, which may name its hidden
// test, and a read by its own id finds none. The hand-in carries what of
// the ask the replan leaves undone, which the revision keeps and its
// comment and confirmation show the human.
func TestAReplanReadsTheExtraPromisesAndSaysWhatItLeftUndone(t *testing.T) {
	w := whiteboardReplan(t)
	ctx := context.Background()
	if _, err := w.pg.PutPlanProofs(ctx, "t-plan", 1, []gateresults.PlanProof{
		{Idx: 1, Round: 1, ID: "label_round_trip", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofOkayed,
			Claim: "A label holding a double quote is stored and read back as the same label", Inputs: `a note labelled a"b`, Expected: `the label a"b`},
		{Idx: 2, Round: 1, ID: "edge_pair", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed,
			Claim: "An edge a to b and b to a both draw", Inputs: "edges a-b and b-a", Expected: "two arrows"},
		{Idx: 3, Round: 1, ID: "empty_board", Origin: gateresults.ProofOriginHoldout, State: gateresults.ProofProposed,
			Claim: "An empty board saves", Inputs: "a board with no note", Expected: "200"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE plan_proofs SET state = 'dropped', drop_reason = 'no decision came before a newer revision' WHERE task_id = 't-plan' AND idx = 3`); err != nil {
		t.Fatal(err)
	}
	wantText(t, "the list of extra promises", w.draft(policy.ToolPlanList, answers.PlanList{Of: "extra_promises"}),
		"Extra promises: 2, kept or dropped by the human on the plan's card. A kept one runs at the gate beside your criteria: cut cards that make it pass, and write no criterion that repeats it. "+
			"No tool of yours changes one. plan_read of extra_promise shows one whole.\n"+
			"  holdout 1  kept"+strings.Repeat(" ", 17)+"\"A label holding a double quote is stored and read back as the same label\"\n"+
			"  holdout 2  waits for the human  \"An edge a to b and b to a both draw\"\n")
	wantText(t, "one extra promise", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "extra_promise", ID: "holdout 1"}),
		"extra promise holdout 1: kept, the human's: no tool of yours changes it.\n"+
			"claim: A label holding a double quote is stored and read back as the same label\ninputs: a note labelled a\"b\nexpected: the label a\"b\n")
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: "holdout 1"}); !slices.Equal(got.Findings,
		[]string{"plan_read: holdout 1 is an extra promise of the plan, no criterion: plan_read of extra_promise shows it"}) {
		t.Fatalf("a read of the extra promise as a criterion: %+v", got)
	}
	wantRefused(t, "a read by its own id", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "extra_promise", ID: "label_round_trip"}),
		"plan_read: the plan holds no extra promise label_round_trip. plan_list of extra_promises names them")
	for _, got := range []factoryd.AnswerFiled{w.draft(policy.ToolPlanList, answers.PlanList{}), w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "extra_promise"})} {
		if strings.Contains(got.Text, "label_round_trip") || strings.Contains(got.Text, "edge_pair") || !strings.Contains(got.Text, "holdout 2") {
			t.Fatalf("a read names an extra promise by its own id, or not at all:\n%s", got.Text)
		}
	}
	if res := w.draft(policy.ToolPutCard, map[string]any{"key": "export", "summary": exportSummary}); len(res.Findings) > 0 {
		t.Fatalf("the put: %q", res.Findings)
	}
	const undone = "Extra promise holdout-1 is the human's to drop on the plan's card: I changed nothing of it."
	res, err := w.stagesFile(stagesStepReplan, map[string]any{"not_done": undone})
	if err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in: %+v, %v; want revision 2", res, err)
	}
	p, _ := w.stagesStored(2)
	if p.NotDone != undone {
		t.Fatalf("revision 2 leaves undone %q, want %q", p.NotDone, undone)
	}
	if q := factoryd.ConfirmationQuestion(2, p, nil); !strings.Contains(q, "\nLeft undone of the ask: "+undone+"\n") {
		t.Fatalf("the confirmation question lacks what is left undone:\n%s", q)
	}
	if _, err := w.requestPlan("t-plan", 2); err != nil {
		t.Fatal(err)
	}
	comments := w.f.Issue(repo, 1).Comments
	if len(comments) == 0 || !strings.Contains(comments[len(comments)-1].Body, "\n\nLeft undone of the ask: "+undone+"\n\n") {
		t.Fatalf("the plan's comment lacks what is left undone: %+v", comments)
	}
}
