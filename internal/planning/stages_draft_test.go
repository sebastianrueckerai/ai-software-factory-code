package planning_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The spec step stores the plan's stages, one call each: a put names the
// stage's own findings, a position moves it, the list shows the stages in
// build order with the stage the run cuts, the read gives one back as
// put_stage takes it, and a drop takes one out. The hand-in refuses a
// stage that builds on a later one and a plan of two without order_why.
// The first revision cuts the first stage and stamps it on the plan, its
// cards and its criteria; the second stage stays ahead. A process without
// an integration card stores none, and its refusal says so.
func TestAStageIsPutMovedReadListedAndDropped(t *testing.T) {
	one := stagesStart(t, nil)
	one.shape(policy.PlanShape{MinCards: 1, MaxCards: 3})
	wantRefused(t, "a stage of a process without an integration card", one.draft(policy.ToolPutStage, answers.StagePut{ID: "links", Title: "Links", Summary: "Short links."}),
		"put_stage: this process's plans have no integration card, so a plan is one block of work and has no stages. Store none")

	w := stagesStart(t, nil)
	w.draft(policy.ToolPutSpec, map[string]any{"outcome": shortOutcome, "summary": shortSummary, "rules_off": []string{}})
	wantText(t, "the first stage", w.draft(policy.ToolPutStage, answers.StagePut{ID: "links", Title: "Links and redirects", Summary: "Short links that redirect."}),
		"stored stage links (new). No findings on this stage.\nThe filing would pass: file it with file_spec.")
	const noTitle = "plan: stage stats: title empty: say what the stage builds in at most 70 characters"
	wantText(t, "a stage with no title", w.draft(policy.ToolPutStage, map[string]any{"id": "stats", "summary": "A link's clicks, counted."}),
		"stored stage stats (new). 1 finding on this stage:\n- "+noTitle+"\nPut stats again with the fields that fix them.\nThe filing still lacks 2 things: plan_list shows them.")
	wantText(t, "the title, after and the first place", w.draft(policy.ToolPutStage, map[string]any{"id": "stats", "title": "Click stats", "after": []string{"links"}, "position": 1}),
		"stored stage stats (changed: after, position, title). No findings on this stage.\nThe filing still lacks 2 things: plan_list shows them.")
	const (
		later    = "file_spec: stage stats builds on links, which is no stage before it: name an earlier stage in after, or give stats a position after links"
		orderWhy = "file_spec: the plan has 2 stages and no order_why: put_spec order_why with one sentence on why stage stats comes first"
	)
	wantText(t, "the list", w.draft(policy.ToolPlanList, answers.PlanList{}),
		"The plan draft. This run's cards step plans stage stats, 1 of 2.\n"+
			"Spec: outcome set (66 characters), glossary 0, deploy no, rules off none, summary 74 characters. plan_read spec shows it whole.\n"+
			"Stages: 2, in build order\n"+
			`  stats  next   builds on links  0 findings  "Click stats"`+"\n"+
			`  links  ahead  builds on -      0 findings  "Links and redirects"`+"\n"+
			"The filing would refuse:\n  - "+later+"\n  - "+orderWhy)
	wantText(t, "the read", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "stage", ID: "stats"}),
		"stage stats: next, 0 findings.\n```json\n{\n"+
			`  "id": "stats",`+"\n"+
			`  "title": "Click stats",`+"\n"+
			`  "summary": "A link's clicks, counted.",`+"\n"+
			`  "after": [`+"\n"+
			`    "links"`+"\n"+
			`  ]`+"\n"+
			"}\n```\n")
	if res := w.handIn(stagesStepSpec, map[string]any{}); !slices.Equal(res.Findings, []string{later, orderWhy}) {
		t.Fatalf("the hand-in of two stages: %+v", res)
	}
	wantText(t, "the second place", w.draft(policy.ToolPutStage, map[string]any{"id": "stats", "position": 2}),
		"stored stage stats (changed: position). No findings on this stage.\nThe filing still lacks 1 thing: plan_list shows them.")
	w.draft(policy.ToolPutSpec, map[string]any{"order_why": "The stats count the clicks the links serve."})
	w.draft(policy.ToolPutStage, answers.StagePut{ID: "docs", Title: "Docs", Summary: "A page on short links."})
	wantText(t, "the drop", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "docs", Reason: "The links stage documents itself."}),
		"dropped stage docs. No stage builds on it.")
	if res := w.handIn(stagesStepSpec, map[string]any{}); len(res.Findings) > 0 {
		t.Fatalf("the hand-in of two stages in order: %+v", res)
	}
	if res, err := w.stagesFile(stagesStepCrit, stagesCriteria()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("the criteria: %+v, %v", res, err)
	}
	// the cards step cuts the first stage now
	if got := w.draft(policy.ToolPlanList, answers.PlanList{}).Text; !strings.HasPrefix(got, "The plan draft. This run plans stage links, 1 of 2.\n") ||
		!strings.Contains(got, "Stages: 2, in build order\n"+
			`  links  running  builds on -      0 findings  "Links and redirects"`+"\n"+
			`  stats  ahead    builds on links  0 findings  "Click stats"`+"\n") {
		t.Fatalf("the list at the cards step:\n%s", got)
	}
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "stage", ID: "links"}).Text; !strings.HasPrefix(got, "stage links: running, 0 findings.\n") {
		t.Fatalf("the read at the cards step:\n%s", got)
	}
	for _, c := range []draftCard{stagesFoundation(), stagesCard("links-api", "feature", "links_crud"), stagesCard("redirects", "feature", "redirect_302", "links-api"), stagesIntegration()} {
		w.putCard(c)
	}
	if res := w.handIn(stagesStepCards, map[string]any{}); len(res.Findings) > 0 || res.Revision != 1 {
		t.Fatalf("the cards' hand-in: %+v", res)
	}
	p, _ := w.stagesStored(1)
	var ids []string
	for _, st := range p.Stages {
		ids = append(ids, st.ID)
	}
	if !slices.Equal(ids, []string{"links", "stats"}) || p.Stage != "links" || p.OrderWhy == "" {
		t.Fatalf("revision 1: stages %+v, stage %q, order_why %q; want links cut, then stats ahead", p.Stages, p.Stage, p.OrderWhy)
	}
	for _, c := range p.Cards {
		if c.Stage != "links" {
			t.Fatalf("card %s of stage %q, want links", c.Key, c.Stage)
		}
	}
	for _, c := range p.Criteria {
		if c.Stage != "links" {
			t.Fatalf("criterion %s of stage %q, want links", c.ID, c.Stage)
		}
	}
}

// A plan of one named stage stores the revision a plan with no stage
// stores, but for the stage and its stamps, and files its cards with the
// same edges in the same order.
func TestAPlanOfOneStageStoresThePlanOfNone(t *testing.T) {
	none, _ := stagesWorld(t).stagesStored(1)
	one, _ := stagesWorldWith(t, nil, func(step string, part map[string]any) {
		if step == stagesStepSpec {
			part["stages"] = []answers.StagePut{{ID: "links", Title: "Links and redirects", Summary: "Short links that redirect."}}
		}
	}).stagesStored(1)
	if one.Stage != "links" || len(one.Stages) != 1 {
		t.Fatalf("the plan of one stage: stage %q, stages %+v", one.Stage, one.Stages)
	}
	if !reflect.DeepEqual(plans.PlanEdges(one), plans.PlanEdges(none)) {
		t.Fatalf("edges %v, want %v", plans.PlanEdges(one), plans.PlanEdges(none))
	}
	one.Stage, one.Stages = "", nil
	for i := range one.Cards {
		one.Cards[i].Stage = ""
	}
	for i := range one.Criteria {
		one.Criteria[i].Stage = ""
	}
	if a, b := planJSON(t, one), planJSON(t, none); a != b {
		t.Fatalf("the plan of one stage without its stamps:\n%s\nwant the plan of none:\n%s", a, b)
	}
}

func planJSON(t *testing.T, p plans.Plan) string {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// stagesAhead is a world whose plan t-plan stored revision 1 with three
// stages, links done, stats running and share ahead, and whose replan of
// it is pending, its draft started.
func stagesAhead(t *testing.T) *world {
	t.Helper()
	w := stagesStart(t, nil)
	p := twoStages()
	p.Stages = append(p.Stages, plans.Stage{ID: "share", Title: "Share a link", Summary: "A link can be shared.", After: []string{"stats"}})
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, "sha-stages"); err != nil {
		t.Fatal(err)
	}
	if err := w.runner.Timeline().Append(ctx, "t-plan", stagesReplanStep, map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "Add the docs.", "revision": 1}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	return w
}

// Once a plan has a revision, a done stage and the running one stay as
// they are, and a stage ahead moves only behind the running one: put_stage
// and plan_drop refuse with the fitting action. A new stage lands last, a
// position moves it among the stages ahead, and a stage ahead drops.
func TestADoneAndTheRunningStageStayAsTheyAre(t *testing.T) {
	w := stagesAhead(t)
	const (
		done    = "stage links is done: its work is on the record. Put a new stage after the running one"
		running = "stage stats is running: its cards are cut now. Change its cards, or put a new stage after it"
	)
	for name, c := range map[string]struct {
		tool string
		args any
		want string
	}{
		"a change of the done stage":        {policy.ToolPutStage, map[string]any{"id": "links", "title": "Links"}, "put_stage: " + done},
		"a change of the running stage":     {policy.ToolPutStage, map[string]any{"id": "stats", "summary": "Clicks."}, "put_stage: " + running},
		"a stage ahead moved before it":     {policy.ToolPutStage, map[string]any{"id": "share", "position": 2}, "put_stage: position 2 lies before stage stats, which runs now. Give a position after 2"},
		"a new stage put first":             {policy.ToolPutStage, answers.StagePut{ID: "docs", Title: "Docs", Summary: "Docs.", Position: 1}, "put_stage: position 1 lies before stage stats, which runs now. Give a position after 2"},
		"a drop of the done stage":          {policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "links", Reason: "Done."}, "plan_drop: " + done},
		"a drop of the running stage":       {policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "stats", Reason: "Not needed."}, "plan_drop: " + running},
		"an id out of pattern":              {policy.ToolPutStage, map[string]any{"id": "Docs"}, `put_stage: id "Docs": lowercase letters, digits and dashes, 2 to 32. Choose another id`},
		"a drop of a stage the draft lacks": {policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "docs", Reason: "Not needed."}, "plan_drop: the draft holds no stage docs. plan_list names the stages it holds"},
	} {
		wantRefused(t, name, w.draft(c.tool, c.args), c.want)
	}
	if got := w.draft(policy.ToolPutStage, answers.StagePut{ID: "docs", Title: "Docs of the links", Summary: "A page that explains short links."}); !strings.HasPrefix(got.Text, "stored stage docs (new). No findings on this stage.\n") {
		t.Fatalf("a new stage: %+v", got)
	}
	const head = "Stages: 4, in build order\n" +
		`  links  done     builds on -      0 findings  "Links and redirects"` + "\n" +
		`  stats  running  builds on links  0 findings  "Click stats"` + "\n"
	const share = `  share  ahead    builds on stats  0 findings  "Share a link"` + "\n"
	const docs = `  docs   ahead    builds on -      0 findings  "Docs of the links"` + "\n"
	const tail = "The filing would pass."
	wantText(t, "the new stage last", w.draft(policy.ToolPlanList, answers.PlanList{Of: "stages"}), head+share+docs+tail)
	if got := w.draft(policy.ToolPutStage, map[string]any{"id": "docs", "position": 3}); !strings.HasPrefix(got.Text, "stored stage docs (changed: position). No findings on this stage.\n") {
		t.Fatalf("the move: %+v", got)
	}
	wantText(t, "the new stage third", w.draft(policy.ToolPlanList, answers.PlanList{Of: "stages"}), head+docs+share+tail)
	wantText(t, "the drop of a stage ahead", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "share", Reason: "The docs say how to share."}),
		"dropped stage share. No stage builds on it. put_stage with id share alone puts it back as revision 1 holds it.")
}

// A stage ahead goes back to the filed revision by its id alone, as a
// criterion and a card do: the read shows the filed stage while the
// draft's differs, and once the draft no longer holds it, and a put of
// the id alone brings it back in its filed place.
func TestAStageAheadGoesBackToTheFiledRevisionByItsIDAlone(t *testing.T) {
	w := stagesAhead(t)
	const filed = "```json\n{\n  \"id\": \"share\",\n  \"title\": \"Share a link\",\n  \"summary\": \"A link can be shared.\",\n  \"after\": [\n    \"stats\"\n  ]\n}\n```\n"
	if got := w.draft(policy.ToolPutStage, map[string]any{"id": "share", "title": "Share a board"}).Text; !strings.HasPrefix(got, "stored stage share (changed: title). No findings on this stage.\n") {
		t.Fatalf("the change: %s", got)
	}
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "stage", ID: "share"}).Text; !strings.HasSuffix(got, "Revision 1 files it otherwise:\n"+filed) {
		t.Fatalf("the read of the changed stage:\n%s", got)
	}
	wantText(t, "the drop", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "share", Reason: "The change is withdrawn."}),
		"dropped stage share. No stage builds on it. put_stage with id share alone puts it back as revision 1 holds it.")
	wantText(t, "the read of the dropped stage", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "stage", ID: "share"}),
		"stage share leaves the plan with the filing. put_stage with its id alone puts it back as revision 1 holds it:\n"+filed)
	if got := w.draft(policy.ToolPutStage, map[string]any{"id": "share"}).Text; !strings.HasPrefix(got, "stored stage share (back as revision 1 holds it). No findings on this stage.\n") {
		t.Fatalf("share back: %s", got)
	}
	wantText(t, "the stages", w.draft(policy.ToolPlanList, answers.PlanList{Of: "stages"}), "Stages: 3, in build order\n"+
		`  links  done     builds on -      0 findings  "Links and redirects"`+"\n"+
		`  stats  running  builds on links  0 findings  "Click stats"`+"\n"+
		`  share  ahead    builds on stats  0 findings  "Share a link"`+"\n"+
		"The filing would pass.")
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "stage", ID: "share"}).Text; strings.Contains(got, "Revision 1") {
		t.Fatalf("the read of the stage as filed names the revision:\n%s", got)
	}
}

// stagesTurn is a world whose plan t-plan filed stage links of two as
// revision 1, whose four cards merged, and whose turn of stage stats is
// pending: the run's path is the criteria step, then the cards step, at
// bounds of 2 cards and 2 criteria a stage.
func stagesTurn(t *testing.T) *world {
	t.Helper()
	w := stagesWorldWith(t, nil, func(step string, part map[string]any) {
		if step == stagesStepSpec {
			part["order_why"] = "The stats count the clicks the links serve."
			part["stages"] = []answers.StagePut{{ID: "links", Title: "Links and redirects", Summary: "Short links that redirect."},
				{ID: "stats", Title: "Click stats", Summary: "A link's clicks, counted.", After: []string{"links"}}}
		}
	})
	w.withCompletion()
	w.stagesMergeFirstStage()
	w.shape(policy.PlanShape{MinCards: 1, MaxCards: 2, MaxCriteria: 2, Foundation: true, Integration: true})
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanStage, "revision": 1, "stage": "stats"}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	return w
}

// A stage's turn adds to the plan's criteria and cuts its own cards on
// the plan as it stands: the earlier stage's cards are done rows that
// stay as they are, the bounds count the stage's own cards and criteria
// alone, a criterion is replaced under a new id and another retired, and
// factoryd writes the stage's integration card's items for the criteria
// the stage brought in. The revision files the stage's cards alone.
func TestAStageTurnReplacesOneCriterionRetiresOneAndCutsItsOwnCards(t *testing.T) {
	w := stagesTurn(t)
	if got := w.draft(policy.ToolPlanList, answers.PlanList{}).Text; !strings.HasPrefix(got, "The plan draft, a copy of revision 1. This run's cards step plans stage stats, 2 of 2.\n") {
		t.Fatalf("the turn's list:\n%s", got)
	}
	wantText(t, "the replacement", w.draft(policy.ToolPutCriterion, answers.Criterion{ID: "links_crud_v2", Kind: "test", Promise: "A link made through the API is kept with its clicks.",
		Claim: "a link created through the API is stored with zero clicks", Inputs: "POST /api/links with a url", Expected: "201 and the row with clicks 0", Suite: "internal/links", Name: "TestCreateLink", Replaces: "links_crud"}),
		"stored criterion links_crud_v2 (new). It replaces links_crud, which leaves the draft's criteria. No findings on this criterion.\nThe filing would pass: file it with file_criteria.")
	wantText(t, "the retirement", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "criterion", ID: "redirect_302", Reason: "The stats prove the redirects."}),
		"dropped criterion redirect_302. Merged cards keep their citation as history: redirects, integration. put_criterion with id redirect_302 alone puts it back as revision 1 holds it.")
	stats := answers.Criterion{ID: "stats_count", Kind: "test", Promise: "A link shows how often it was followed.", Claim: "a link's stats count its redirects",
		Inputs: "two redirects of /abc", Expected: "clicks 2", Suite: "internal/stats", Name: "TestStats"}
	if got := w.draft(policy.ToolPutCriterion, stats); !strings.HasPrefix(got.Text, "stored criterion stats_count (new). ") {
		t.Fatalf("the stage's own criterion: %+v", got)
	}
	wantRefused(t, "a third criterion of the stage", w.draft(policy.ToolPutCriterion, answers.Criterion{ID: "stats_reset", Kind: "invariant", Promise: "Stats stay.", Suite: "internal/stats"}),
		"put_criterion: stage stats adds or replaces 2 criteria, its bound. Leave this one to a later stage with put_stage, or plan_drop one it adds or replaces")
	wantRefused(t, "a change of the running stage at the criteria step", w.draft(policy.ToolPutStage, map[string]any{"id": "stats", "summary": "Clicks."}),
		"put_stage: stage stats is running: its cards are cut now. Put a new stage after it")
	if res := w.handIn(stagesStepCrit, map[string]any{}); len(res.Findings) > 0 {
		t.Fatalf("the criteria's hand-in: %+v", res)
	}
	wantRefused(t, "a change of a done card", w.draft(policy.ToolPutCard, map[string]any{"key": "redirects", "title": "Redirects, faster"}),
		"put_card: card redirects is merged and on main, so its entry stays as it is. Put a new card under a new key that changes its work")
	card := stagesCard("stats", "feature", "stats_count")
	card.Directories = []string{"internal/stats", "internal/links"}
	card.Acceptance = append(card.Acceptance, answers.Item{Criterion: "links_crud_v2", Text: "TestCreateLink in internal/links: a new link has clicks 0"})
	integration := stagesCard("integration-stats", "integration", "")
	integration.Acceptance = []answers.Item{{Criterion: "stats_count", Text: "TestStats passes"}}
	wantRefused(t, "an integration card with items", w.draft(policy.ToolPutCard, integration),
		"put_card: factoryd writes the integration card's acceptance items, one per criterion stage stats adds or replaces. Leave acceptance out")
	integration.Acceptance, integration.Directories = nil, []string{"acceptance/", "internal/stats"}
	for _, c := range []draftCard{card, integration} {
		w.putCard(c)
	}
	wantRefused(t, "a third card of the stage", w.draft(policy.ToolPutCard, stagesCard("docs", "feature", "stats_count")),
		"put_card: stage stats holds 2 cards, its bound. Drop a card that has not started with plan_drop, or put the work into a card that the draft holds.")
	if res := w.handIn(stagesStepCards, map[string]any{}); len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the cards' hand-in: %+v", res)
	}
	before, _ := w.stagesStored(1)
	got, _ := w.stagesStored(2)
	if got.Stage != "stats" || len(got.Cards) != 6 || !reflect.DeepEqual(got.Cards[:4], before.Cards) || got.Cards[4].Stage != "stats" || got.Cards[5].Stage != "stats" {
		t.Fatalf("revision 2: stage %q, cards %+v; want stage links' four as they are, then stats and its integration card of stage stats", got.Stage, got.Cards)
	}
	var ids []string
	for _, c := range got.Criteria {
		ids = append(ids, c.ID+"@"+c.Stage)
	}
	if want := []string{"links_crud_v2@stats", "all_green@links", "stats_count@stats"}; !slices.Equal(ids, want) {
		t.Fatalf("revision 2's criteria %q, want %q: the replacement in its old place, redirect_302 retired", ids, want)
	}
	if want := map[string]string{"links_crud": "links_crud_v2", "redirect_302": ""}; !maps.Equal(got.Replaced, want) {
		t.Fatalf("revision 2 replaced %v, want %v", got.Replaced, want)
	}
	if api := got.Cards[1]; api.Key != "links-api" || api.Acceptance[0].Criterion != "links_crud" || !got.Cites(api, "links_crud_v2") {
		t.Fatalf("stage links' card %s cites %+v; want links_crud as filed, which works on links_crud_v2", api.Key, api.Acceptance)
	}
	items := []plans.PlanItem{
		{Criterion: "links_crud_v2", Text: "a link created through the API is stored with zero clicks: POST /api/links with a url: 201 and the row with clicks 0: internal/links: TestCreateLink"},
		{Criterion: "stats_count", Text: "a link's stats count its redirects: two redirects of /abc: clicks 2: internal/stats: TestStats"},
	}
	if !reflect.DeepEqual(got.Cards[5].Acceptance, items) {
		t.Fatalf("stage stats' integration card holds %+v, want the items of its stage's two criteria", got.Cards[5].Acceptance)
	}
	w.confirmSpec("t-plan", 2)
	ref := w.mustRequest("t-plan", 2)
	if len(ref.Filed) != 2 {
		t.Fatalf("revision 2 filed %v, want the stage's two cards alone", ref.Filed)
	}
	note := fmt.Sprintf("Stage 2 of 2, Click stats, planned at revision 2: #%d, #%d. It is the last stage.", ref.Filed[0], ref.Filed[1])
	if !slices.ContainsFunc(w.f.Issue(repo, 1).Comments, func(c forgetest.Comment) bool { return c.Body == note }) {
		t.Fatalf("the plan's issue lacks %q", note)
	}
}

// A human's met verdict on a human criterion stands at the next stage
// while no card of that stage cites the criterion: no gate judges a human
// criterion, and a stage that does not work on it shows the human nothing
// new. A criterion a card of the stage cites is the human's to judge
// again, and a test criterion is the gate's to run again. A criterion a
// human waived at the end of the stage before retires. The criteria rows
// of the turn show each verdict that stands, and the stage of its card.
func TestAHumansMetVerdictStandsAtTheNextStageThatLeavesItsCriterionAlone(t *testing.T) {
	ctx := context.Background()
	w := stagesWorldWith(t, nil, func(step string, part map[string]any) {
		switch step {
		case stagesStepSpec:
			part["order_why"] = "The stats count the clicks the links serve."
			part["stages"] = []answers.StagePut{{ID: "links", Title: "Links and redirects", Summary: "Short links that redirect."},
				{ID: "stats", Title: "Click stats", Summary: "A link's clicks, counted.", After: []string{"links"}}}
		case stagesStepCrit:
			part["criteria"] = append(part["criteria"].([]any),
				map[string]any{"id": "looks_plain", "kind": "human", "promise": "The links page reads plainly.", "claim": "the links page reads plainly", "evidence": "the links page"},
				map[string]any{"id": "counts_shown", "kind": "human", "promise": "A link's page shows its count.", "claim": "a link's page shows its count", "evidence": "a link's page"})
		case stagesStepCards:
			api := part["cards"].([]any)[1].(map[string]any)
			api["acceptance"] = append(api["acceptance"].([]any),
				map[string]any{"criterion": "looks_plain", "text": "the links page reads plainly"},
				map[string]any{"criterion": "counts_shown", "text": "a link's page shows its count"})
		}
	})
	w.withCompletion()
	w.stagesMergeFirstStage()
	met := []gateresults.CriterionVerdict{{Criterion: "looks_plain", Verdict: "met", Evidence: "reads plainly", Kind: "human"},
		{Criterion: "counts_shown", Verdict: "met", Evidence: "shows the count", Kind: "human"},
		{Criterion: "links_crud", Verdict: "met", Evidence: "looked fine", Kind: "test"}}
	if err := w.pg.PutCriteriaVerdicts(ctx, "t-integration", factoryd.CriteriaSourceApprover, "ana", met); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.PutCriteriaVerdicts(ctx, "t-integration", factoryd.CriteriaSourceApprover, "bo",
		[]gateresults.CriterionVerdict{{Criterion: "redirect_302", Verdict: "waived", Evidence: "the redirects move to the stats", Kind: "test"}}); err != nil {
		t.Fatal(err)
	}
	if err := w.runner.Timeline().Append(ctx, "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanStage, "revision": 1, "stage": "stats"}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	list := w.draft(policy.ToolPlanList, answers.PlanList{Of: "criteria"}).Text
	for id, want := range map[string]string{"links_crud": "met at stage links", "looks_plain": "met at stage links", "all_green": `green."`} {
		if i := strings.Index(list, "  "+id+" "); i < 0 || !strings.HasSuffix(strings.SplitN(list[i:], "\n", 2)[0], want) {
			t.Fatalf("the criteria rows lack %s ending %q:\n%s", id, want, list)
		}
	}
	if res := w.handIn(stagesStepCrit, map[string]any{}); len(res.Findings) > 0 {
		t.Fatalf("the criteria's hand-in: %+v", res)
	}
	page := stagesCard("stats", "feature", "counts_shown")
	page.Directories = []string{"internal/stats"}
	integration := stagesCard("integration-stats", "integration", "")
	integration.Acceptance, integration.Directories = nil, []string{"acceptance/", "internal/stats"}
	for _, c := range []draftCard{page, integration} {
		w.putCard(c)
	}
	if res := w.handIn(stagesStepCards, map[string]any{}); len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the cards' hand-in: %+v", res)
	}
	got, _ := w.stagesStored(2)
	var ids []string
	for _, c := range got.Criteria {
		ids = append(ids, c.ID)
	}
	if want := []string{"links_crud", "all_green", "looks_plain", "counts_shown"}; !slices.Equal(ids, want) {
		t.Fatalf("revision 2's criteria %q, want %q: redirect_302, waived at the end of stage links, retired", ids, want)
	}
	w.confirmSpec("t-plan", 2)
	if ref := w.mustRequest("t-plan", 2); len(ref.Filed) != 2 {
		t.Fatalf("revision 2 filed %v, want the stage's two cards", ref.Filed)
	}
	var home string
	if err := w.pg.DB().QueryRowContext(ctx, `SELECT id FROM tasks WHERE parent_task = 't-plan' AND plan_key = 'integration-stats'`).Scan(&home); err != nil {
		t.Fatal(err)
	}
	rows, err := w.pg.CriteriaVerdicts(ctx, home)
	if err != nil || len(rows) != 1 || rows[0].Criterion != "looks_plain" || rows[0].Verdict != "met" || rows[0].Evidence != "reads plainly" ||
		rows[0].Source != factoryd.CriteriaSourceApprover || rows[0].DecidedBy != "ana" {
		t.Fatalf("stage stats' integration card holds %+v (%v); want looks_plain met by ana alone", rows, err)
	}
}

// A stage turn that drops a stage ahead changes the spec, as a changed
// criterion does: its revision asks the human's confirmation again. A
// turn that changes neither asks none.
func TestAStageTurnThatDropsAStageAsksTheConfirmation(t *testing.T) {
	for _, drop := range []bool{false, true} {
		t.Run(fmt.Sprintf("drop %v", drop), func(t *testing.T) {
			ctx := context.Background()
			w := stagesWorldWith(t, nil, func(step string, part map[string]any) {
				if step == stagesStepSpec {
					part["order_why"] = "The stats count the clicks the links serve."
					part["stages"] = []answers.StagePut{{ID: "links", Title: "Links and redirects", Summary: "Short links that redirect."},
						{ID: "stats", Title: "Click stats", Summary: "A link's clicks, counted.", After: []string{"links"}},
						{ID: "docs", Title: "Docs", Summary: "A page on short links.", After: []string{"stats"}}}
				}
			})
			w.confirmSpec("t-plan", 1)
			w.withCompletion()
			w.stagesMergeFirstStage()
			if err := w.runner.Timeline().Append(ctx, "t-plan", stagesReplanStep,
				map[string]any{"origin": kernel.ReplanStage, "revision": 1, "stage": "stats"}); err != nil {
				t.Fatal(err)
			}
			w.startRun("t-plan")
			if drop {
				w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "docs", Reason: "The stats page documents itself."})
			}
			if res := w.handIn(stagesStepCrit, map[string]any{}); len(res.Findings) > 0 {
				t.Fatalf("the criteria's hand-in: %+v", res)
			}
			page := stagesCard("stats", "feature", "links_crud")
			page.Directories = []string{"internal/stats"}
			integration := stagesCard("integration-stats", "integration", "")
			integration.Acceptance, integration.Directories = nil, []string{"acceptance/", "internal/stats"}
			for _, c := range []draftCard{page, integration} {
				w.putCard(c)
			}
			if res := w.handIn(stagesStepCards, map[string]any{}); len(res.Findings) > 0 || res.Revision != 2 {
				t.Fatalf("the cards' hand-in: %+v", res)
			}
			_, _ = w.requestPlan("t-plan", 2)
			if _, asked, err := w.pg.ConfirmationIndex(ctx, "t-plan", 2); err != nil || asked != drop {
				t.Fatalf("revision 2 asks a confirmation: %v (%v); want %v", asked, err, drop)
			}
		})
	}
}

// The integration card's items are factoryd's: one per criterion its stage
// brings in. A started integration card whose items cite those criteria
// keeps them as it started, though a planner wrote their texts before
// factoryd did; a replan that brings in another criterion while it runs
// is the finding that names its drop.
func TestAStartedIntegrationCardKeepsItsItemsWhileItsCriteriaStay(t *testing.T) {
	for _, add := range []bool{false, true} {
		t.Run(fmt.Sprintf("add %v", add), func(t *testing.T) {
			ctx := context.Background()
			w := stagesWorld(t)
			w.exec(`UPDATE plan_revisions SET plan = jsonb_set(plan, '{cards,3,acceptance}',
				'[{"criterion":"links_crud","text":"go test ./acceptance passes"},{"criterion":"redirect_302","text":"a slug redirects"},{"criterion":"all_green","text":"bash check passes"}]')
				WHERE task_id = 't-plan' AND revision = 1`)
			w.stagesCardTask("integration", 13, "running", "")
			if err := w.runner.Timeline().Append(ctx, "t-plan", stagesReplanStep,
				map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "Say it plainly.", "revision": 1}); err != nil {
				t.Fatal(err)
			}
			w.startRun("t-plan")
			w.draft(policy.ToolPutSpec, map[string]any{"summary": "Links and redirects, said plainly."})
			want := []string(nil)
			if add {
				w.draft(policy.ToolPutCriterion, answers.Criterion{ID: "links_list", Kind: "invariant", Promise: "The links list stays.", Suite: "internal/links"})
				w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "acceptance": []answers.Item{
					{Criterion: "links_crud", Text: "TestOflinks-api in internal/links: it works"}, {Criterion: "links_list", Text: "the list stays"}}})
				want = []string{"plan: the criteria of the plan changed, and its integration card integration started against revision 1: plan_drop integration with stops_running true to stop it, and put a new integration card"}
			}
			res, err := w.stagesFile(stagesStepReplan, map[string]any{})
			if err != nil || !slices.Equal(res.Findings, want) {
				t.Fatalf("the hand-in: %+v, %v; want findings %q", res, err, want)
			}
			if !add {
				got, _ := w.stagesStored(2)
				if items := got.Cards[3].Acceptance; len(items) != 3 || items[0].Text != "go test ./acceptance passes" {
					t.Fatalf("revision 2's integration card holds %+v, want the items it started on", items)
				}
			}
		})
	}
}
