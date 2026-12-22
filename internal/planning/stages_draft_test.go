package planning_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The spec step stores the plan's stages, one call each: a put names the
// stage's own findings, a position moves it, the list shows the stages in
// build order with the stage the run cuts, the read gives one back as
// put_stage takes it, and a drop takes one out. The hand-in refuses a
// stage that builds on a later one, a plan of two without order_why, and
// a second stage. The first revision cuts its one stage and stamps it on
// the plan, its cards and its criteria.
func TestAStageIsPutMovedReadListedAndDropped(t *testing.T) {
	w := stagesStart(t, nil)
	w.draft(policy.ToolPutSpec, map[string]any{"outcome": shortOutcome, "summary": shortSummary, "rules_off": []string{}})
	wantText(t, "the first stage", w.draft(policy.ToolPutStage, answers.StagePut{ID: "links", Title: "Links and redirects", Summary: "Short links that redirect."}),
		"stored stage links (new). No findings on this stage.\nThe hand-in would pass: hand it in with file_spec.")
	const noTitle = "plan: stage stats: title empty: say what the stage builds in at most 70 characters"
	wantText(t, "a stage with no title", w.draft(policy.ToolPutStage, map[string]any{"id": "stats", "summary": "A link's clicks, counted."}),
		"stored stage stats (new). 1 finding on this stage:\n- "+noTitle+"\nPut stats again with the fields that fix them.\nThe hand-in still lacks 3 things: plan_list shows them.")
	wantText(t, "the title, after and the first place", w.draft(policy.ToolPutStage, map[string]any{"id": "stats", "title": "Click stats", "after": []string{"links"}, "position": 1}),
		"stored stage stats (changed: after, position, title). No findings on this stage.\nThe hand-in still lacks 3 things: plan_list shows them.")
	const (
		later    = "file_spec: stage stats builds on links, which is no stage before it: name an earlier stage in after, or give stats a position after links"
		orderWhy = "file_spec: the plan has 2 stages and no order_why: put_spec order_why with one sentence on why stage stats comes first"
		oneStage = "file_spec: this factory runs one stage per plan until stage turns are built: fold the stages into one"
	)
	wantText(t, "the list", w.draft(policy.ToolPlanList, answers.PlanList{}),
		"The plan draft. This run cuts stage stats, 1 of 2.\n"+
			"Spec: outcome set (66 characters), glossary 0, deploy no, rules off none, summary 74 characters. plan_read spec shows it whole.\n"+
			"Stages: 2, in build order\n"+
			`  stats  running  builds on links  0 findings  "Click stats"`+"\n"+
			`  links  ahead    builds on -      0 findings  "Links and redirects"`+"\n"+
			"The hand-in would refuse:\n  - "+later+"\n  - "+orderWhy+"\n  - "+oneStage)
	wantText(t, "the read", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "stage", ID: "stats"}),
		"stage stats: running, 0 findings.\n```json\n{\n"+
			`  "id": "stats",`+"\n"+
			`  "title": "Click stats",`+"\n"+
			`  "summary": "A link's clicks, counted.",`+"\n"+
			`  "after": [`+"\n"+
			`    "links"`+"\n"+
			`  ]`+"\n"+
			"}\n```\n")
	if res := w.handIn(stagesStepSpec, map[string]any{}); !slices.Equal(res.Findings, []string{later, orderWhy, oneStage}) {
		t.Fatalf("the hand-in of two stages: %+v", res)
	}
	wantText(t, "the drop", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "stats", Reason: "The links stage holds the stats."}),
		"dropped stage stats. No stage builds on it.")
	if res := w.handIn(stagesStepSpec, map[string]any{}); len(res.Findings) > 0 {
		t.Fatalf("the hand-in of one stage: %+v", res)
	}
	if res, err := w.stagesFile(stagesStepCrit, stagesCriteria()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("the criteria: %+v, %v", res, err)
	}
	for _, c := range []draftCard{stagesFoundation(), stagesCard("links-api", "feature", "links_crud"), stagesCard("redirects", "feature", "redirect_302", "links-api"), stagesIntegration()} {
		w.putCard(c)
	}
	if res := w.handIn(stagesStepCards, map[string]any{}); len(res.Findings) > 0 || res.Revision != 1 {
		t.Fatalf("the cards' hand-in: %+v", res)
	}
	p, _ := w.stagesStored(1)
	if len(p.Stages) != 1 || p.Stages[0].ID != "links" || p.Stage != "links" {
		t.Fatalf("revision 1: stages %+v, stage %q; want links alone, cut", p.Stages, p.Stage)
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
	const tail = "The hand-in would refuse:\n  - plan: this factory runs one stage per plan until stage turns are built: fold the stages into one"
	wantText(t, "the new stage last", w.draft(policy.ToolPlanList, answers.PlanList{Of: "stages"}), head+share+docs+tail)
	if got := w.draft(policy.ToolPutStage, map[string]any{"id": "docs", "position": 3}); !strings.HasPrefix(got.Text, "stored stage docs (changed: position). No findings on this stage.\n") {
		t.Fatalf("the move: %+v", got)
	}
	wantText(t, "the new stage third", w.draft(policy.ToolPlanList, answers.PlanList{Of: "stages"}), head+docs+share+tail)
	wantText(t, "the drop of a stage ahead", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "stage", ID: "share", Reason: "The docs say how to share."}),
		"dropped stage share. No stage builds on it.")
}
