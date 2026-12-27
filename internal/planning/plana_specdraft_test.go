package planning_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const (
	shortOutcome = "A link shortener: links with slugs that redirect and count clicks."
	shortSummary = "The foundation first, then links and redirects, then the acceptance tests."
	noRulesOff   = "file_spec: the spec names no rules_off: put_spec rules_off with the structure rules this plan breaks on purpose, or all, or an empty list for a plan that changes no architecture"
	noOutcome    = "plan: the spec has no outcome: give it in a few sentences. The humans confirm the spec before the criteria are fixed"
)

// handIn hands t-plan's step in with args, as its session's filing tool
// does.
func (w *world) handIn(step string, args any) plans.PlanResult {
	w.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		w.t.Fatal(err)
	}
	res, err := w.runner.FilePart(context.Background(), "t-plan", step, raw)
	if err != nil {
		w.t.Fatalf("%s: %v", step, err)
	}
	return res
}

// The spec is stored by put_spec, a field a call: a put of some fields
// keeps the others, the list shows the spec's row and what its hand-in
// lacks, the read gives it back as put_spec takes it, and a put that
// changes nothing writes no row. The hand-in refuses a spec whose put
// found a fault and one that names no rules_off, and the passed hand-in
// keeps its questions for the plan.
func TestTheSpecIsPutFieldByFieldAndHandedIn(t *testing.T) {
	w := stagesStart(t, nil)
	wantRefused(t, "a hand-in of no spec", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "spec"}), "plan_read: the draft holds no spec. put_spec stores it")
	if res := w.handIn(stagesStepSpec, map[string]any{}); !slices.Equal(res.Findings, []string{"file_spec: the draft holds no spec: put_spec stores it"}) {
		t.Fatalf("a hand-in of no spec: %+v", res)
	}
	wantText(t, "the first put", w.draft(policy.ToolPutSpec, map[string]any{"outcome": shortOutcome, "summary": shortSummary}),
		"stored spec (new). No findings on this spec.\nThe filing still lacks 1 thing: plan_list shows them.")
	wantText(t, "the list", w.draft(policy.ToolPlanList, answers.PlanList{}),
		"The plan draft.\nSpec: outcome set (66 characters), glossary 0, deploy no, rules off not given, summary 74 characters. plan_read spec shows it whole.\n"+
			"Stages: none, so the plan is one block of work. put_stage stores one.\n"+
			"The filing would refuse:\n  - "+noRulesOff)
	glossary := []string{"slug: the short key a link gets", "click: one redirect served"}
	wantText(t, "the glossary and rules_off", w.draft(policy.ToolPutSpec, map[string]any{"glossary": glossary, "rules_off": []string{}}),
		"stored spec (changed: glossary, rules_off). No findings on this spec.\nThe filing would pass: file it with file_spec.")
	wantText(t, "an empty outcome", w.draft(policy.ToolPutSpec, map[string]any{"outcome": ""}),
		"stored spec (changed: outcome). 1 finding on this spec:\n- "+noOutcome+"\nPut it again with the fields that fix them.\nThe filing still lacks 1 thing: plan_list shows them.")
	if res := w.handIn(stagesStepSpec, map[string]any{}); !slices.Equal(res.Findings, []string{noOutcome}) {
		t.Fatalf("the hand-in of a spec without outcome: %+v", res)
	}
	if rows, err := w.pg.TaskEventsOfKind(context.Background(), "t-plan", kernel.EventPlanRefused, 5); err != nil || len(rows) != 2 || fmt.Sprint(rows[0].Detail["findings"]) != fmt.Sprint([]string{noOutcome}) {
		t.Fatalf("plan_refused rows %+v, %v; want the two refused hand-ins, the outcome's last", rows, err)
	}
	wantText(t, "the outcome again", w.draft(policy.ToolPutSpec, map[string]any{"outcome": shortOutcome}),
		"stored spec (changed: outcome). No findings on this spec.\nThe filing would pass: file it with file_spec.")
	wantText(t, "the same outcome", w.draft(policy.ToolPutSpec, map[string]any{"outcome": shortOutcome}),
		"spec is unchanged: it holds every field given. No findings on this spec.\nThe filing would pass: file it with file_spec.")
	wantText(t, "the read", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "spec"}),
		"The spec, in the form of put_spec, 0 findings.\n```json\n{\n"+
			`  "outcome": "`+shortOutcome+`",`+"\n"+
			`  "glossary": [`+"\n"+
			`    "slug: the short key a link gets",`+"\n"+
			`    "click: one redirect served"`+"\n"+
			`  ],`+"\n"+
			`  "deploy": false,`+"\n"+
			`  "rules_off": [],`+"\n"+
			`  "summary": "`+shortSummary+`"`+"\n"+
			"}\n```\n")
	for name, c := range map[string]struct {
		args any
		want string
	}{
		"an unknown field": {map[string]any{"spec": map[string]any{"outcome": "x"}},
			`put_spec: the arguments do not decode: json: unknown field "spec". Give the fields by put_spec's schema`},
		"a glossary that is no list": {map[string]any{"glossary": "slug"},
			"put_spec: the arguments do not decode: json: cannot unmarshal string into Go struct field SpecPut.SpecBody.glossary of type []string. Give the fields by put_spec's schema"},
		"a put of a criterion": {map[string]any{"id": "links_crud"}, "put_criterion: the run is at its spec step, which this tool does not serve: use that step's tools, and file with file_spec"},
	} {
		tool := policy.ToolPutSpec
		if name == "a put of a criterion" {
			tool = policy.ToolPutCriterion
		}
		wantRefused(t, name, w.draft(tool, c.args), c.want)
	}
	if got, want := w.kindRows(stagesStepSpec, "spec"), []string{"put spec 0", "put spec 1", "put spec 0", "put spec 0"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q: an unchanged put and a refusal write none", got, want)
	}
	q := questQuestions()[1]
	if res := w.handIn(stagesStepSpec, map[string]any{"questions": []plans.PlanQuestion{q}}); len(res.Findings) > 0 {
		t.Fatalf("the hand-in: %+v", res)
	}
	wantRefused(t, "a put after the hand-in", w.draft(policy.ToolPutSpec, map[string]any{"outcome": "Another."}),
		"put_spec: the run is at its criteria step, which this tool does not serve: use that step's tools, and file with file_criteria")
	for _, c := range stagesCriteria().Criteria {
		w.draft(policy.ToolPutCriterion, c)
	}
	if res := w.handIn(stagesStepCrit, map[string]any{}); len(res.Findings) > 0 {
		t.Fatalf("the criteria's hand-in: %+v", res)
	}
	for _, c := range []draftCard{stagesFoundation(), stagesCard("links-api", "feature", "links_crud"), stagesCard("redirects", "feature", "redirect_302", "links-api"), stagesIntegration()} {
		w.putCard(c)
	}
	if res := w.handIn(stagesStepCards, map[string]any{}); len(res.Findings) > 0 || res.Revision != 1 {
		t.Fatalf("the cards' hand-in: %+v", res)
	}
	p, _ := w.stagesStored(1)
	if want := (plans.Spec{Outcome: shortOutcome, Glossary: glossary, RulesOff: []string{}}); p.Spec == nil || fmt.Sprint(*p.Spec) != fmt.Sprint(want) || p.Summary != shortSummary ||
		len(p.Questions) != 1 || p.Questions[0].Text != q.Text {
		t.Fatalf("revision 1: spec %+v, summary %q, questions %+v; want the spec put, its summary and the spec step's question", p.Spec, p.Summary, p.Questions)
	}
}

// A criterion is stored by its own call: a put with some fields keeps the
// others, the put names the findings of the criterion alone, the list
// shows each criterion's row and what the hand-in lacks, the reads give
// one criterion or all as put_criterion takes them, and a drop takes one
// out. Each stored put and drop is a row.
func TestACriterionIsPutChangedReadListedAndDropped(t *testing.T) {
	w := stagesStart(t, nil)
	if res, err := w.stagesFile(stagesStepSpec, stagesSpec()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	links := stagesCriteria().Criteria[0]
	wantText(t, "links_crud", w.draft(policy.ToolPutCriterion, links),
		"stored criterion links_crud (new). No findings on this criterion.\nThe filing would pass: file it with file_criteria.")
	const fields = "plan: criterion redirect_302: kind test names its claim, its inputs, its expected numbers, its suite and its test's name"
	wantText(t, "redirect_302 without its fields", w.draft(policy.ToolPutCriterion, map[string]any{"id": "redirect_302", "kind": "test", "promise": "A short link sends its visitor on.", "claim": "a slug redirects"}),
		"stored criterion redirect_302 (new). 1 finding on this criterion:\n- "+fields+"\nPut redirect_302 again with the fields that fix them.\nThe filing still lacks 1 thing: plan_list shows them.")
	wantText(t, "redirect_302's fields", w.draft(policy.ToolPutCriterion, map[string]any{"id": "redirect_302", "inputs": "GET /abc", "expected": "302", "suite": "internal/links", "name": "TestRedirect"}),
		"stored criterion redirect_302 (changed: expected, inputs, name, suite). No findings on this criterion.\nThe filing would pass: file it with file_criteria.")
	const (
		outside   = `plan: criterion all_green: suite "../up": a package path inside the repository, with no .. segment`
		noPromise = "plan: criterion all_green: promise empty: write the claim in plain words for a human who did not read the plan"
	)
	wantText(t, "all_green", w.draft(policy.ToolPutCriterion, map[string]any{"id": "all_green", "kind": "invariant", "suite": "../up"}),
		"stored criterion all_green (new). 2 findings on this criterion:\n- "+outside+"\n- "+noPromise+"\nPut all_green again with the fields that fix them.\nThe filing still lacks 2 things: plan_list shows them.")
	wantText(t, "the list", w.draft(policy.ToolPlanList, answers.PlanList{}),
		"The plan draft.\nSpec: outcome set (66 characters), glossary 2, deploy no, rules off none, summary 74 characters. plan_read spec shows it whole.\n"+
			"Stages: none, so the plan is one block of work. put_stage stores one.\nCriteria: 3\n"+
			`  links_crud    test       cited by -  0 findings  "A link made through the API is kept."`+"\n"+
			`  redirect_302  test       cited by -  0 findings  "A short link sends its visitor on."`+"\n"+
			`  all_green     invariant  cited by -  2 findings  "The tests in ../up stay green."`+"\n"+
			"The filing would refuse:\n  - "+outside+"\n  - "+noPromise)
	one := "criterion links_crud: cited by -, 0 findings.\n```json\n{\n" +
		`  "id": "links_crud",` + "\n" +
		`  "kind": "test",` + "\n" +
		`  "promise": "A link made through the API is kept.",` + "\n" +
		`  "claim": "a link created through the API is stored",` + "\n" +
		`  "inputs": "POST /api/links with a url",` + "\n" +
		`  "expected": "201 and the row in the store",` + "\n" +
		`  "suite": "internal/links",` + "\n" +
		`  "name": "TestCreateLink"` + "\n" +
		"}\n```\n"
	wantText(t, "the read of one", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: "links_crud"}), one)
	all := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion"}).Text
	for _, want := range []string{one, "criterion redirect_302: cited by -, 0 findings.\n", "criterion all_green: cited by -, 2 findings.\n", "```\nFindings:\n- " + outside + "\n- " + noPromise + "\n"} {
		if !strings.Contains(all, want) {
			t.Fatalf("the read of every criterion lacks %q:\n%s", want, all)
		}
	}
	for name, c := range map[string]struct {
		tool string
		args any
		want string
	}{
		"a read of no criterion":   {policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: "nope"}, "plan_read: the draft holds no criterion nope. plan_list names the criteria it holds"},
		"a drop without a reason":  {policy.ToolPlanDrop, answers.PlanDrop{Of: "criterion", ID: "all_green"}, "plan_drop: the reason is empty, longer than 300 characters or more than one line: give one line on what makes all_green needless"},
		"a drop of no criterion":   {policy.ToolPlanDrop, answers.PlanDrop{Of: "criterion", ID: "nope", Reason: "Gone."}, "plan_drop: the draft holds no criterion nope. plan_list names the criteria it holds"},
		"a drop of a card":         {policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "Gone."}, `plan_drop: of "card": the criteria step drops no cards. Give of stage or of criterion`},
		"a put of a card":          {policy.ToolPutCard, stagesFoundation(), "put_card: the run is at its criteria step, which this tool does not serve: use that step's tools, and file with file_criteria"},
		"a put of the spec":        {policy.ToolPutSpec, map[string]any{"outcome": "x"}, "put_spec: the run is at its criteria step, which this tool does not serve: use that step's tools, and file with file_criteria"},
		"an unknown field":         {policy.ToolPutCriterion, map[string]any{"id": "x_y", "cards": []string{}}, `put_criterion: the arguments do not decode: json: unknown field "cards". Give the fields by put_criterion's schema`},
		"a capital in the id":      {policy.ToolPutCriterion, map[string]any{"id": "Links"}, `put_criterion: id "Links": snake_case, 2 to 32. Choose another id`},
		"no id":                    {policy.ToolPutCriterion, map[string]any{"kind": "test"}, `put_criterion: id "": snake_case, 2 to 32. Choose another id`},
		"a replaces on a new plan": {policy.ToolPutCriterion, map[string]any{"id": "links_v2", "replaces": "links_crud"}, "put_criterion: replaces links_crud, which is no current criterion of the plan. Name the id of a criterion the plan's newest revision holds, or leave replaces out"},
	} {
		wantRefused(t, name, w.draft(c.tool, c.args), c.want)
	}
	wantText(t, "the drop", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "criterion", ID: "all_green", Reason: "The suite is no package."}),
		"dropped criterion all_green. No card cites it.")
	if got, want := w.kindRows(stagesStepCrit, "criterion"), []string{"drop all_green 0", "put all_green 2", "put redirect_302 0", "put redirect_302 1", "put links_crud 0"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	if res := w.handIn(stagesStepCrit, map[string]any{}); len(res.Findings) > 0 {
		t.Fatalf("the hand-in: %+v", res)
	}
	wantRefused(t, "a put after the hand-in", w.draft(policy.ToolPutCriterion, links), "put_criterion: the run is at its cards step, which this tool does not serve: use that step's tools, and file with file_cards")
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "criteria"}).Text; !strings.HasPrefix(got, "Criteria: 2\n  links_crud    test  cited by -  0 findings") {
		t.Fatalf("the cards step's list of the criteria:\n%s", got)
	}
}

// A put that changes a criterion's kind keeps the fields of its old kind,
// and the put names each one the new kind does not use, a test's name
// among them, until a put empties it.
func TestAKindChangeNamesEveryFieldOfTheOldKind(t *testing.T) {
	w := stagesStart(t, nil)
	if res, err := w.stagesFile(stagesStepSpec, stagesSpec()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	w.draft(policy.ToolPutCriterion, stagesCriteria().Criteria[0])
	wantText(t, "test to human", w.draft(policy.ToolPutCriterion, map[string]any{"id": "links_crud", "kind": "human", "evidence": "the stored link on the list page"}),
		"stored criterion links_crud (changed: evidence, kind). 1 finding on this criterion:\n"+
			"- plan: criterion links_crud: kind human does not use inputs, expected, suite or name, which this criterion sets: empty them, or give the criterion the kind that uses them\n"+
			"Put links_crud again with the fields that fix them.\nThe filing still lacks 1 thing: plan_list shows them.")
	wantText(t, "the name left", w.draft(policy.ToolPutCriterion, map[string]any{"id": "links_crud", "inputs": "", "expected": "", "suite": ""}),
		"stored criterion links_crud (changed: expected, inputs, suite). 1 finding on this criterion:\n"+
			"- plan: criterion links_crud: kind human does not use name, which this criterion sets: empty it, or give the criterion the kind that uses it\n"+
			"Put links_crud again with the fields that fix them.\nThe filing still lacks 1 thing: plan_list shows them.")
	wantText(t, "the name emptied", w.draft(policy.ToolPutCriterion, map[string]any{"id": "links_crud", "name": ""}),
		"stored criterion links_crud (changed: name). No findings on this criterion.\nThe filing would pass: file it with file_criteria.")
}

// humanRefused is put_criterion's refusal of kind human at full auto, at
// the criteria step and with the replan's way to say what it leaves out.
const (
	humanRefused = "put_criterion: kind human: this project runs at full auto, where no human checks a criterion. " +
		"State what a test in the sandbox can show, under another kind. " +
		"What only a browser, a device or an outside service could show is no criterion of this plan: leave it out"
	humanRefusedReplan = humanRefused + ", and name it in file_replan's not_done"
)

// Below full auto a put of kind human is stored. At full auto a put that
// sets kind human is refused and stores nothing, for a new criterion and
// for one the draft holds as human; a put that changes another field of
// that one sets no kind and is stored, and so is a criterion of kind test.
func TestAtFullAutoAPutThatSetsKindHumanIsRefused(t *testing.T) {
	w := stagesStart(t, nil)
	if res, err := w.stagesFile(stagesStepSpec, stagesSpec()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	shot := func(id string) map[string]any {
		return map[string]any{"id": id, "kind": "human", "promise": "A browser shows the board's flowchart.", "claim": "the board's flowchart is drawn", "evidence": "a screenshot of a board page in a browser"}
	}
	wantText(t, "a human criterion below full auto", w.draft(policy.ToolPutCriterion, shot("board_shot")),
		"stored criterion board_shot (new). No findings on this criterion.\nThe filing would pass: file it with file_criteria.")
	w.atAutonomy(policy.AutonomyFullAuto)
	wantText(t, "its evidence at full auto", w.draft(policy.ToolPutCriterion, map[string]any{"id": "board_shot", "evidence": "the board page's HTML"}),
		"stored criterion board_shot (changed: evidence). No findings on this criterion.\nThe filing would pass: file it with file_criteria.")
	wantRefused(t, "its kind human given again", w.draft(policy.ToolPutCriterion, map[string]any{"id": "board_shot", "kind": "human"}), humanRefused)
	wantRefused(t, "a new human criterion", w.draft(policy.ToolPutCriterion, shot("board_flow")), humanRefused)
	wantRefused(t, "the read of the refused one", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: "board_flow"}),
		"plan_read: the draft holds no criterion board_flow. plan_list names the criteria it holds")
	wantText(t, "a test criterion at full auto", w.draft(policy.ToolPutCriterion, stagesCriteria().Criteria[0]),
		"stored criterion links_crud (new). No findings on this criterion.\nThe filing would pass: file it with file_criteria.")
	if got, want := w.kindRows(stagesStepCrit, "criterion"), []string{"put links_crud 0", "put board_shot 0", "put board_shot 0"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q: a refusal writes none", got, want)
	}
}

// At full auto the replan's put of a new human criterion is refused with
// the replan's not_done as the place for the claim it leaves out, and the
// human criterion revision 1 holds stays in the draft.
func TestAtFullAutoTheReplanLeavesAHumanClaimToItsNotDone(t *testing.T) {
	w := whiteboardReplan(t)
	w.atAutonomy(policy.AutonomyFullAuto)
	wantRefused(t, "a new human criterion", w.draft(policy.ToolPutCriterion, map[string]any{"id": "demo_shot", "kind": "human", "promise": "A browser shows the demo board.",
		"claim": "the demo board is drawn", "evidence": "a screenshot of the demo board in a browser"}), humanRefusedReplan)
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: "demo_ok"}).Text; !strings.HasPrefix(got, "criterion demo_ok: ") || !strings.Contains(got, `"kind": "human"`) {
		t.Fatalf("the read of demo_ok:\n%s", got)
	}
}

// A step that puts criteria reads who checks a claim no test can check,
// the replan before its cards' guide, by the project's level; the spec
// and cards steps read nothing of it.
func TestAStepThatPutsCriteriaReadsFullAuto(t *testing.T) {
	const (
		fact  = "This project runs at full auto: no human checks a criterion. A claim no test in the sandbox can check is no criterion of this plan."
		human = "A claim no test in the sandbox can check is a human criterion."
	)
	shape := policy.PlanShape{MinCards: 1, MaxCards: 20}
	cards := factoryd.PlanGuide("planner-cards", shape, nil, policy.AutonomyAutonomous)
	for _, c := range []struct{ step, autonomy, want string }{
		{"planner-criteria", policy.AutonomyFullAuto, fact},
		{"planner-criteria", policy.AutonomyAutonomous, human},
		{factoryd.StepPlanReplan, policy.AutonomyFullAuto, fact + " " + cards},
		{factoryd.StepPlanReplan, policy.AutonomyAutonomous, human + " " + cards},
		{factoryd.StepPlanSpec, policy.AutonomyFullAuto, ""},
		{"planner-cards", policy.AutonomyFullAuto, cards},
	} {
		if got := factoryd.PlanGuide(c.step, shape, nil, c.autonomy); got != c.want {
			t.Errorf("%s at %s: %q, want %q", c.step, c.autonomy, got, c.want)
		}
	}
}

// A stage adds or replaces at most its shape's bound of criteria, 10 for
// a shape that names none: an eleventh is refused, a change of one it
// holds is not, and one that replaces a criterion of the stage takes that
// one's place. The criteria step's hand-in
// refuses a draft of none.
func TestTheCriteriaStopAtTheirBound(t *testing.T) {
	w := stagesStart(t, nil)
	if res, err := w.stagesFile(stagesStepSpec, stagesSpec()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	if res := w.handIn(stagesStepCrit, map[string]any{}); !slices.Equal(res.Findings, []string{"plan: no criteria: the plan's integration card runs them, so give at least one"}) {
		t.Fatalf("a hand-in of none: %+v", res)
	}
	green := func(i int) answers.Criterion {
		return answers.Criterion{ID: fmt.Sprintf("green_%d", i), Kind: "invariant", Promise: "The tests stay green.", Suite: "./..."}
	}
	for i := range policy.MaxCardAcceptance {
		if res := w.draft(policy.ToolPutCriterion, green(i)); len(res.Findings) > 0 {
			t.Fatalf("green_%d: %q", i, res.Findings)
		}
	}
	wantRefused(t, "an eleventh", w.draft(policy.ToolPutCriterion, green(10)),
		"put_criterion: the plan adds or replaces 10 criteria, its bound. Leave this one to a later stage with put_stage, or plan_drop one it adds or replaces")
	if res := w.draft(policy.ToolPutCriterion, map[string]any{"id": "green_3", "promise": "Every test stays green."}); !strings.HasPrefix(res.Text, "stored criterion green_3 (changed: promise). ") {
		t.Fatalf("a change at the bound: %+v", res)
	}
	if res := w.handIn(stagesStepCrit, map[string]any{}); len(res.Findings) > 0 {
		t.Fatalf("the hand-in of ten: %+v", res)
	}
}

// opencode runs tool calls in parallel: the whiteboard's ten criteria put
// at once are ten criteria in ten places, and two puts of one criterion
// at once keep both fields. Its spec of about 12 KB is one put.
func TestCriteriaPutInParallelLoseNothing(t *testing.T) {
	w := stagesStart(t, nil)
	spec, criteria, _ := whiteboard()
	if b, _ := json.Marshal(spec); len(b) < 11<<10 || len(b) > 13<<10 {
		t.Fatalf("the whiteboard's spec is %d bytes, want about 12 KB", len(b))
	}
	if res, err := w.stagesFile(stagesStepSpec, spec); err != nil || len(res.Findings) > 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	var wg sync.WaitGroup
	results := make([]factoryd.AnswerFiled, len(criteria.Criteria))
	for i, c := range criteria.Criteria {
		wg.Go(func() { results[i] = w.draft(policy.ToolPutCriterion, c) })
	}
	wg.Wait()
	for i, res := range results {
		if len(res.Findings) > 0 || !strings.HasPrefix(res.Text, "stored criterion "+criteria.Criteria[i].ID+" (new). No findings on this criterion.\n") {
			t.Fatalf("criterion %s: %+v", criteria.Criteria[i].ID, res)
		}
	}
	d, _, err := w.pg.PlanDraft(context.Background(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	var places []int
	for _, it := range d.Items {
		if it.Kind == "criterion" {
			places = append(places, it.Pos)
		}
	}
	if slices.Sort(places); !slices.Equal(places, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) {
		t.Fatalf("places %v, want one criterion each in 1 to 10", places)
	}
	wg.Go(func() {
		w.draft(policy.ToolPutCriterion, map[string]any{"id": "export_png", "promise": "A board exports as a picture of its size."})
	})
	wg.Go(func() {
		w.draft(policy.ToolPutCriterion, map[string]any{"id": "export_png", "expected": "a PNG of 800 by 600 pixels"})
	})
	wg.Wait()
	got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: "export_png"}).Text
	for _, want := range []string{`"promise": "A board exports as a picture of its size."`, `"expected": "a PNG of 800 by 600 pixels"`, `"name": "TestExportPNGSize"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("export_png after two puts at once lacks %s:\n%s", want, got)
		}
	}
	if n := len(w.kindRows(stagesStepCrit, "criterion")); n != 12 {
		t.Fatalf("%d rows, want 12", n)
	}
}

// A replan changes a criterion only under a new id: a put that changes
// an id of the revision is refused, a put under a new id that replaces it
// takes the old one's place in the draft, a drop retires one, and the rows
// show both leaving. A drop of a criterion already gone says how it went,
// and the hand-in files the replacement with its replaces.
func TestAReplanReplacesAndRetiresCriteria(t *testing.T) {
	w := whiteboardReplan(t)
	wantRefused(t, "a changed definition", w.draft(policy.ToolPutCriterion, map[string]any{"id": "export_png", "expected": "a PNG of 1600 by 1200"}),
		`put_criterion: an id never changes its meaning: revision 1 holds export_png with another definition. Put it under a new id with "replaces": "export_png"`)
	wantRefused(t, "a replaces of no criterion", w.draft(policy.ToolPutCriterion, map[string]any{"id": "share_link", "replaces": "share_board"}),
		"put_criterion: replaces share_board, which is no current criterion of the plan. Name the id of a criterion the plan's newest revision holds, or leave replaces out")
	double := answers.Criterion{ID: "export_png_2x", Kind: "test", Promise: "A board exports at twice its size.", Claim: "the export renders the board twice as large",
		Inputs: "a board of three notes, 800 by 600", Expected: "a PNG of 1600 by 1200", Suite: "internal/export", Name: "TestExportPNGDouble", Replaces: "export_png"}
	res := w.draft(policy.ToolPutCriterion, double)
	if !strings.HasPrefix(res.Text, "stored criterion export_png_2x (new). It replaces export_png, which leaves the draft's criteria. No findings on this criterion.\n") {
		t.Fatalf("the replacement: %+v", res)
	}
	wantText(t, "the retirement", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "criterion", ID: "demo_ok", Reason: "The demo board is gone."}),
		"dropped criterion demo_ok. No card cites it. put_criterion with id demo_ok alone puts it back as revision 1 holds it.")
	for id, how := range map[string]string{"export_png": "replaced by export_png_2x", "demo_ok": "retired"} {
		wantRefused(t, "a drop of "+id, w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "criterion", ID: id, Reason: "Gone."}), "plan_drop: criterion "+id+" is already "+how)
		if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "criterion", ID: id}).Text; !strings.HasPrefix(got, "criterion "+id+" leaves the plan's criteria with the filing: "+how+
			". put_criterion with its id alone puts it back as revision 1 holds it:\n```json\n{\n  \"id\": \""+id+"\",") {
			t.Fatalf("a read of %s:\n%s", id, got)
		}
	}
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "criteria"}).Text; !strings.Contains(got, "\nLeaving the plan's criteria with the filing: export_png (replaced by export_png_2x), demo_ok (retired).\n") {
		t.Fatalf("the list:\n%s", got)
	}
	_, _, cards := whiteboard()
	for _, c := range cards {
		var items []answers.Item
		for _, it := range c.Acceptance {
			switch it.Criterion {
			case "demo_ok":
				continue
			case "export_png":
				it.Criterion = "export_png_2x"
			}
			items = append(items, it)
		}
		if len(items) != len(c.Acceptance) || slices.ContainsFunc(items, func(it answers.Item) bool { return it.Criterion == "export_png_2x" }) {
			if res := w.draft(policy.ToolPutCard, map[string]any{"key": c.Key, "acceptance": items}); len(res.Findings) > 0 {
				t.Fatalf("put %s: %q", c.Key, res.Findings)
			}
		}
	}
	if res, err := w.stagesFile(stagesStepReplan, map[string]any{}); err != nil || len(res.Findings) > 0 || res.Revision != 2 {
		t.Fatalf("the hand-in: %+v, %v; want revision 2", res, err)
	}
	p, _ := w.stagesStored(2)
	var ids []string
	for _, c := range p.Criteria {
		ids = append(ids, c.ID+">"+c.Replaces)
	}
	if want := []string{"board_crud>", "note_move>", "sticky_colors>", "undo_depth>", "live_sync>", "export_png_2x>export_png", "api_green>", "web_build>", "toolbar_feel>"}; !slices.Equal(ids, want) {
		t.Fatalf("revision 2's criteria %q, want %q", ids, want)
	}
}

// A test criterion's test is written by the card that cites it, in the
// package whose code it checks: a suite in a proofs directory at any
// depth, where the prover writes the extra promises' tests, is a finding
// on the criterion, so no card lists such a directory to carry it. The
// whiteboard's board_crud moved to ./proofs is one, and so is its
// ui_canvas test under web/src/proofs; back in internal/board it passes.
func TestACriterionsSuiteInAProofsDirectoryIsAFinding(t *testing.T) {
	w := stagesStart(t, nil)
	spec, criteria, _ := whiteboard()
	if res, err := w.stagesFile(stagesStepSpec, spec); err != nil || len(res.Findings) > 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	c := criteria.Criteria[0]
	c.Suite = "./proofs/board_crud"
	found := func(suite string) string {
		return `plan: criterion board_crud: suite "` + suite + `" lies in a proofs directory, where the prover writes the extra promises' tests, which no card may list: ` +
			"name the package whose code the test checks, such as ./internal/board; the card that cites this criterion lists it and writes the test there"
	}
	wantText(t, "board_crud in proofs/", w.draft(policy.ToolPutCriterion, c),
		"stored criterion board_crud (new). 1 finding on this criterion:\n- "+found("./proofs/board_crud")+"\nPut board_crud again with the fields that fix them.\nThe filing still lacks 1 thing: plan_list shows them.")
	wantText(t, "board_crud in web/src/proofs/", w.draft(policy.ToolPutCriterion, map[string]any{"id": "board_crud", "suite": "web/src/proofs/ui_canvas.test.tsx"}),
		"stored criterion board_crud (changed: suite). 1 finding on this criterion:\n- "+found("web/src/proofs/ui_canvas.test.tsx")+"\nPut board_crud again with the fields that fix them.\nThe filing still lacks 1 thing: plan_list shows them.")
	wantText(t, "board_crud in internal/board", w.draft(policy.ToolPutCriterion, map[string]any{"id": "board_crud", "suite": "internal/board"}),
		"stored criterion board_crud (changed: suite). No findings on this criterion.\nThe filing would pass: file it with file_criteria.")
}
