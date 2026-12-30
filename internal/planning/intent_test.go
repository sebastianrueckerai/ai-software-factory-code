package planning_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// intentRequest is the request t-plan's intent holds: its objective.
var intentRequest = plans.IntentEntry{Seq: 1, Kind: plans.IntentRequest, Author: "alice", Text: "Link shortener\n\nBuild a link shortener.", Ref: "issue"}

// intentFirst is what testPlan's first revision changes: everything.
var intentFirst = []string{"the outcome changed", "the glossary changed", "all_green added", "links_crud added", "redirect_302 added"}

// intentOf is plan id's intent without its times.
func intentOf(t *testing.T, w *world, id string) []plans.IntentEntry {
	t.Helper()
	got, err := w.pg.PlanIntent(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i].At = time.Time{}
	}
	return got
}

// intentChecks are t-plan's intent_checked rows, oldest first, each as
// "<revision> <label> <by> <grounds>".
func intentChecks(t *testing.T, w *world) []string {
	t.Helper()
	ev, err := w.pg.TaskEventsOfKind(context.Background(), "t-plan", kernel.EventIntentChecked, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := len(ev) - 1; i >= 0; i-- {
		d := ev[i].Detail
		b, _ := json.Marshal([]any{d["revision"], d["label"], d["by"], d["grounds"]})
		out = append(out, string(b))
	}
	return out
}

// intentFaces are the faces of t-plan's pages, as the board shows them.
func intentFaces(t *testing.T, w *world) []cardfaces.Face {
	t.Helper()
	ctx := context.Background()
	live, err := w.pg.OpenCasesOf(ctx, "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := w.pg.ApprovalRequests(ctx, "pending")
	if err != nil {
		t.Fatal(err)
	}
	task := w.task("t-plan")
	read := func(a kernel.ApprovalRequest) factoryd.Request {
		r, err := factoryd.ReadRequest(ctx, w.pg, a, task, policy.AutonomyManual, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	var faces []cardfaces.Face
	for _, p := range factoryd.CardPages(cardfaces.BoardTask{Task: task}, live, nil, pending, read) {
		faces = append(faces, p.Face)
	}
	return faces
}

func intentQuestions(t *testing.T, w *world, revision int) []plans.PlanQuestion {
	t.Helper()
	qs, err := w.pg.PlanQuestions(context.Background(), "t-plan", revision)
	if err != nil {
		t.Fatal(err)
	}
	return qs
}

func TestTheFirstRevisionInsideWhatWasAskedAsksNoOne(t *testing.T) {
	w := newWorld(t)
	questRequest(w, testPlan())
	if got := intentOf(t, w, "t-plan"); !reflect.DeepEqual(got, []plans.IntentEntry{intentRequest}) {
		t.Fatalf("intent %+v, want the request alone", got)
	}
	if got := intentChecks(t, w); !slices.Equal(got, []string{`[1,"inside","label","p 0.99"]`}) {
		t.Fatalf("checks %q", got)
	}
	qs := intentQuestions(t, w, 1)
	if len(qs) != 1 || qs[0].Kind != plans.QuestionConfirmation || qs[0].Intent != policy.IntentInside {
		t.Fatalf("questions %+v, want the confirmation alone, marked inside", qs)
	}
	comments := w.f.Issue("linkshort/linkshort", 1).Comments
	if len(comments) != 1 || !strings.HasPrefix(comments[0].Body, "Plan revision 1, written by the planner. Inside what was asked.\n\n") {
		t.Fatalf("comments %+v, want the revision's with the line", comments)
	}
	if faces := intentFaces(t, w); len(faces) != 1 || faces[0].Story.Reason != "Inside what was asked." {
		t.Fatalf("faces %+v, want the confirmation's with the line", faces)
	}
	if err := w.activity(plans.ActivityRequestPlan, nil, "t-plan", 1, int64(7)); err != nil {
		t.Fatal(err)
	}
	if labels, chats := w.intent.calls(); labels != 1 || chats != 0 || len(intentChecks(t, w)) != 1 {
		t.Fatalf("after a second request: %d label calls, %d review calls, checks %q; want the one check", labels, chats, intentChecks(t, w))
	}
}

// intentAsk is the question of revision of t-plan that asks to keep its
// change, and whether there is one.
func intentAsk(t *testing.T, w *world, revision int) (plans.PlanQuestion, bool) {
	t.Helper()
	qs := intentQuestions(t, w, revision)
	i := slices.IndexFunc(qs, plans.PlanQuestion.AsksIntent)
	if i < 0 {
		return plans.PlanQuestion{}, false
	}
	return qs[i], true
}

func TestAFirstRevisionPastWhatWasAskedAsksOnlyItsConfirmation(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		ans   factoryd.PlanAnswer
		filed bool
	}{
		{"confirmed", factoryd.PlanAnswer{Idx: 1, Decision: plans.DecisionConfirm}, true},
		{"asked for changes", factoryd.PlanAnswer{Idx: 1, Decision: factoryd.DecisionRevise, Text: "Keep the click counts."}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.intent.set(policy.IntentNarrows, 0.95, "")
			if ref := questRequest(w, testPlan()); len(ref.Filed) != 0 || w.task("t-plan").Status != "waiting-human" {
				t.Fatalf("ref %+v, plan %s; want it waiting", ref, w.task("t-plan").Status)
			}
			qs := intentQuestions(t, w, 1)
			if len(qs) != 1 || qs[0].Kind != plans.QuestionConfirmation || qs[0].Intent != policy.IntentNarrows || !slices.Equal(qs[0].Change, intentFirst) {
				t.Fatalf("questions %+v, want the confirmation alone, carrying the label and the change", qs)
			}
			rows, err := w.pg.TaskEventsOfKind(ctx, "t-plan", kernel.EventQuestionAsked, 10)
			if err != nil {
				t.Fatal(err)
			}
			if d := rows[0].Detail; len(rows) != 1 || d["kind"] != plans.QuestionConfirmation || !reflect.DeepEqual(d["change"], []any{"the outcome changed", "the glossary changed", "all_green added", "links_crud added", "redirect_302 added"}) {
				t.Fatalf("question rows %+v, want the confirmation's with the change", rows)
			}
			if !strings.HasPrefix(w.f.Issue("linkshort/linkshort", 1).Comments[0].Body, "Plan revision 1, written by the planner.\n\n") {
				t.Fatal("the comment says inside")
			}
			faces := intentFaces(t, w)
			const reason = "The change narrows what was asked: the outcome changed; the glossary changed; all_green added; links_crud added; redirect_302 added. Confirm the plan keeps it."
			if len(faces) != 1 || faces[0].Story.Reason != reason {
				t.Fatalf("faces %+v, want the confirmation's alone with %q", faces, reason)
			}
			if live, err := w.pg.OpenCasesOf(ctx, "t-plan"); err != nil || len(live) != 1 || !cardfaces.IntentCase(live[0]) {
				t.Fatalf("cases %+v (%v), want the confirmation's, the human's alone", live, err)
			}
			if err := factoryd.AnswerPlanQuestions(ctx, w.pg, w.wf, "t-plan", 1, []factoryd.PlanAnswer{c.ans}, "alice"); err != nil {
				t.Fatal(err)
			}
			ref := w.mustRequest("t-plan", 1)
			if filed := len(ref.Filed) == 4 && ref.Confirmed; filed != c.filed || ref.Answered == c.filed {
				t.Fatalf("ref %+v; want filed %v", ref, c.filed)
			}
		})
	}
}

func TestAKeptChangeIsPartOfWhatWasAsked(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questRequest(w, testPlan())
	add := func(p plans.Plan, sha string) int {
		raw, _ := json.Marshal(p)
		n, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, sha)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	widened := testPlan()
	widened.Stages = []plans.Stage{{ID: "export", Title: "Export the links"}}
	widened.Criteria = append(widened.Criteria, plans.PlanCriterion{ID: "csv_export", Kind: plans.CriterionTest, Promise: "The links export as CSV.",
		Claim: "the links export as csv", Inputs: "GET /api/links.csv", Expected: "200 and one row a link", Suite: "internal/links", Name: "TestExport"})
	w.intent.set(policy.IntentWidens, 0.95, "")
	w.mustRequest("t-plan", add(widened, "r2"))
	q, ok := intentAsk(t, w, 2)
	if !ok || q.Kind != plans.QuestionConfirmation || q.Intent != policy.IntentWidens || !slices.Equal(q.Change, []string{"stage export added", "csv_export added"}) {
		t.Fatalf("revision 2's questions %+v, want its confirmation carrying the widening", intentQuestions(t, w, 2))
	}
	if err := factoryd.AnswerPlanQuestions(ctx, w.pg, w.wf, "t-plan", 2, []factoryd.PlanAnswer{{Idx: 1, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
		t.Fatal(err)
	}
	// the console adds the human's confirm to the intent as it does at the press
	q.Decision = plans.DecisionConfirm
	kept := factoryd.AnswerIntent(2, q)
	if kept != "Kept the change of revision 2: stage export added; csv_export added." {
		t.Fatalf("the kept entry %q", kept)
	}
	if err := factoryd.AddIntent(ctx, w.pg, w.task("t-plan"), plans.IntentEntry{Kind: plans.IntentAnswer, Author: "alice", Text: kept, Ref: "r2q1"}); err != nil {
		t.Fatal(err)
	}
	inside := widened
	inside.Criteria = slices.Clone(widened.Criteria)
	inside.Criteria[0].Promise = "A link made through the API is kept for good."
	w.intent.set(policy.IntentInside, 0.99, "")
	w.mustRequest("t-plan", add(inside, "r3"))
	inputs, _, _ := w.intent.seen()
	last := inputs[len(inputs)-1]
	if !slices.Equal(last.Intent, []string{intentRequest.Text, kept}) || !reflect.DeepEqual(last.Change, []factoryd.IntentChange{{What: "links_crud changed", Before: "A link made through the API is kept.", After: "A link made through the API is kept for good."}}) {
		t.Fatalf("revision 3's check read intent %q and change %q; want the request and the kept entry, and revision 3's change alone", last.Intent, last.Change)
	}
	if got := intentChecks(t, w); !slices.Equal(got, []string{`[1,"inside","label","p 0.99"]`, `[2,"widens","label","p 0.95"]`, `[3,"inside","label","p 0.99"]`}) {
		t.Fatalf("checks %q", got)
	}
	if q, ok := intentAsk(t, w, 3); ok {
		t.Fatalf("revision 3 asks %+v, want no question on the change", q)
	}
}

func TestUndoPutsTheDraftBackToTheRevisionBeforeTheChange(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questRequest(w, testPlan())
	narrowed := testPlan()
	narrowed.Criteria = nil
	raw, _ := json.Marshal(narrowed)
	n, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, "r2")
	if err != nil {
		t.Fatal(err)
	}
	w.intent.set(policy.IntentNarrows, 0.95, "")
	w.mustRequest("t-plan", n)
	want := plans.PlanQuestion{Text: "The change to plan \u201cLink shortener\u201d narrows what was asked. Keep the change?", Kind: plans.QuestionIntent,
		Intent: policy.IntentNarrows, Change: []string{"all_green removed", "links_crud removed", "redirect_302 removed"}, Grounds: "p 0.95",
		Choices: []string{"Keep the change", "Undo the change"}, Recommended: "Keep the change", Changes: []string{"The change stays.", "The draft goes back to revision 1."}}
	if qs := intentQuestions(t, w, 2); len(qs) != 1 || !reflect.DeepEqual(qs[0], want) {
		t.Fatalf("revision 2's questions %+v\nwant the intent question alone, as it asks no confirmation: %+v", qs, want)
	}
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 2, []factoryd.PlanAnswer{{Idx: 1, Text: plans.IntentUndo}}, "alice"); err != nil {
		t.Fatal(err)
	}
	if ref := w.mustRequest("t-plan", 2); !ref.Answered || len(ref.Filed) != 0 {
		t.Fatalf("ref %+v, want the planner sent back", ref)
	}
	// the planner's run starts on the plan again
	w.setStatus("t-plan", "running")
	w.startRun("t-plan")
	d, _, err := w.pg.PlanDraft(ctx, "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	var spec answers.SpecPut
	var criteria, cards, briefs []string
	for _, it := range d.Items {
		switch it.Kind {
		case "spec":
			if err := json.Unmarshal(it.Body, &spec); err != nil {
				t.Fatal(err)
			}
		case "criterion":
			criteria = append(criteria, it.ID)
		case "card":
			cards = append(cards, it.ID)
		case "brief":
			briefs = append(briefs, it.ID)
		}
	}
	first := testPlan()
	if d.Base != 2 || spec.Outcome != first.Spec.Outcome || !slices.Equal(spec.Glossary, first.Spec.Glossary) || spec.Summary != first.Summary {
		t.Fatalf("draft base %d, spec %+v; want revision 1's spec in the draft of revision 2", d.Base, spec)
	}
	keys := []string{"foundation", "links-api", "redirects", "integration"}
	if !slices.Equal(criteria, []string{"links_crud", "redirect_302", "all_green"}) || !slices.Equal(cards, keys) || !slices.Equal(briefs, keys) {
		t.Fatalf("draft criteria %q, cards %q, briefs %q; want revision 1's", criteria, cards, briefs)
	}
	if res := w.draft(policy.ToolPlanList, answers.PlanList{}); !strings.HasPrefix(res.Text, "The plan draft. The factory put the draft back to revision 1: a human undid the change of revision 2.\n") {
		t.Fatalf("the draft's list: %+v", res)
	}
}

func TestBelowItsBoundTheInsideLabelGoesToTheReviewModel(t *testing.T) {
	for _, c := range []struct {
		name         string
		p            float64
		chats        int
		check, asked string
	}{
		{"inside at 0.95 stands", 0.95, 0, `[1,"inside","label","p 0.95"]`, ""},
		{"inside at 0.8 is the review model's", 0.8, 1, `[1,"widens","big","by big: label inside p 0.80 below 0.90"]`, policy.IntentWidens},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.intent.set(policy.IntentInside, c.p, policy.IntentWidens)
			questTask(w)
			w.exec(`UPDATE tasks SET required_capabilities = '["coder"]' WHERE id = 't-plan'`)
			if res, err := questFile(w, testPlan()); err != nil || res.Revision != 1 {
				t.Fatalf("filing: %+v (%v)", res, err)
			}
			w.mustRequest("t-plan", 1)
			if _, chats := w.intent.calls(); chats != c.chats {
				t.Fatalf("%d review model calls, want %d", chats, c.chats)
			}
			if got := intentChecks(t, w); !slices.Equal(got, []string{c.check}) {
				t.Fatalf("checks %q, want %q", got, c.check)
			}
			asked := ""
			if q, ok := intentAsk(t, w, 1); ok {
				asked = q.Intent
			}
			if asked != c.asked {
				t.Fatalf("questions %+v, want the confirmation to carry %q", intentQuestions(t, w, 1), c.asked)
			}
			const meaning = "inside: the change keeps the plan to what the human asked, no less and no more; " +
				"narrows: the change leaves out something the human asked for; widens: the change adds work the human did not ask for; contradicts: the change goes against what the human asked"
			_, choices, means := w.intent.seen()
			if !slices.Equal(choices, []string{meaning}) {
				t.Fatalf("the label model read the labels as %q, want %q", choices, meaning)
			}
			if c.chats > 0 && !slices.Equal(means, []string{meaning}) {
				t.Fatalf("the review model read the label as %q, want the label model's meanings", means)
			}
		})
	}
}

func TestOnlyARevisionThatChangesTheSpecIsChecked(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questRequest(w, testPlan())
	add := func(p plans.Plan, sha string) int {
		raw, _ := json.Marshal(p)
		n, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, sha)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	cards := testPlan()
	cards.Cards[1].Title = "Links API, sooner"
	w.mustRequest("t-plan", add(cards, "r2"))
	if got := intentChecks(t, w); len(got) != 1 {
		t.Fatalf("checks %q after a revision that keeps the spec, want revision 1's alone", got)
	}
	w.intent.set(policy.IntentNarrows, 0.95, "")
	spec := cards
	spec.Spec = &plans.Spec{Outcome: "A link shortener that redirects.", Glossary: cards.Spec.Glossary, RulesOff: []string{}}
	spec.Criteria = slices.Clone(cards.Criteria[:2])
	spec.Criteria[0].Promise = "A link made through the API is kept for a year."
	spec.Criteria[1].ID, spec.Criteria[1].Replaces = "redirect_301", "redirect_302"
	spec.Criteria[1].Promise = "A short link sends its visitor on with a 301."
	spec.Stages = []plans.Stage{{ID: "core", Title: "The links"}, {ID: "polish", Title: "The redirects"}, {ID: "sharing", Title: "Share a link"}}
	drop := func(kind, id, reason string) {
		if _, err := w.pg.Record(ctx, kernel.Event{Repository: "linkshort/linkshort", TaskID: "t-plan", Kind: kernel.EventPlanItem, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
			Detail: map[string]any{"step": "planner-replan", "kind": kind, "id": id, "op": "drop", "reason": reason}}); err != nil {
			t.Fatal(err)
		}
	}
	drop("criterion", "all_green", "The gate runs every test itself.")
	w.mustRequest("t-plan", add(spec, "r3"))
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 3, []factoryd.PlanAnswer{{Idx: 1, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
		t.Fatal(err)
	}
	drop("stage", "sharing", "Sharing waits for the accounts.")
	stages := spec
	stages.Stages = []plans.Stage{{ID: "polish", Title: "The redirects, faster"}, {ID: "core", Title: "The links"}, {ID: "ux", Title: "The page"}}
	w.mustRequest("t-plan", add(stages, "r4"))
	if got := intentChecks(t, w); !slices.Equal(got, []string{`[1,"inside","label","p 0.99"]`, `[3,"narrows","label","p 0.95"]`, `[4,"narrows","label","p 0.95"]`}) {
		t.Fatalf("checks %q", got)
	}
	change := func(revision int) []string {
		q, _ := intentAsk(t, w, revision)
		return q.Change
	}
	if got := change(3); !slices.Equal(got, []string{"the outcome changed", "stage core added", "stage polish added", "stage sharing added",
		"all_green removed: The gate runs every test itself.", "links_crud changed", "redirect_301 replaces redirect_302"}) {
		t.Fatalf("revision 3 changes %q of revision 2", got)
	}
	if got := change(4); !slices.Equal(got, []string{"stage polish changed", "stage ux added", "stage sharing dropped: Sharing waits for the accounts.", "stages reordered: polish, core"}) {
		t.Fatalf("revision 4 changes %q of revision 3", got)
	}
	inputs, _, _ := w.intent.seen()
	if len(inputs) != 3 {
		t.Fatalf("%d label calls, want revisions 1, 3 and 4", len(inputs))
	}
	want3 := []factoryd.IntentChange{
		{What: "the outcome changed", Before: "A link shortener: links with slugs that redirect and count clicks.", After: "A link shortener that redirects."},
		{What: "stage core added", After: "The links"}, {What: "stage polish added", After: "The redirects"}, {What: "stage sharing added", After: "Share a link"},
		{What: "all_green removed: The gate runs every test itself.", Before: "The existing tests stay green."},
		{What: "links_crud changed", Before: "A link made through the API is kept.", After: "A link made through the API is kept for a year."},
		{What: "redirect_301 replaces redirect_302", Before: "A short link sends its visitor on.", After: "A short link sends its visitor on with a 301."}}
	if !reflect.DeepEqual(inputs[1].Change, want3) {
		t.Fatalf("revision 3's check read %+v, want %+v", inputs[1].Change, want3)
	}
	want4 := []factoryd.IntentChange{
		{What: "stage polish changed", Before: "The redirects", After: "The redirects, faster"},
		{What: "stage ux added", After: "The page"},
		{What: "stage sharing dropped: Sharing waits for the accounts.", Before: "Share a link"},
		{What: "stages reordered: polish, core", Before: "core, polish", After: "polish, core"}}
	if !reflect.DeepEqual(inputs[2].Change, want4) {
		t.Fatalf("revision 4's check read %+v, want %+v", inputs[2].Change, want4)
	}
	if got := inputs[2].SpecNow; !reflect.DeepEqual(got, factoryd.IntentSpec{Outcome: "A link shortener that redirects.",
		Stages: []factoryd.IntentStage{{ID: "polish", Title: "The redirects, faster"}, {ID: "core", Title: "The links"}, {ID: "ux", Title: "The page"}}}) {
		t.Fatalf("revision 4's spec now %+v, want the outcome and the stage titles alone", got)
	}
}

// At full auto Act refuses the agent an intent question and a confirmation
// whose change lines change the spec's outcome, and lets it answer one
// whose change is of the stages or the criteria alone.
func TestTheAgentAnswersNoIntentQuestionThatChangesTheOutcome(t *testing.T) {
	ctx := context.Background()
	const refusal = "Whether the plan keeps a change of the spec's outcome past what was asked is the human's decision, made on the plan's card."
	for _, c := range []struct {
		name    string
		kind    casekinds.CaseKind
		facts   map[string]any
		refused bool
	}{
		{"an intent question of the outcome", casekinds.CasePlanQuestion, map[string]any{"kind": plans.QuestionIntent, "change": []string{plans.OutcomeChanged}}, true},
		{"a confirmation that changes the outcome", casekinds.CasePlanConfirmation,
			map[string]any{"kind": plans.QuestionConfirmation, "change": []string{plans.OutcomeChanged, "stage export added"}}, true},
		{"an intent question of a stage", casekinds.CasePlanQuestion, map[string]any{"kind": plans.QuestionIntent, "change": []string{"stage export added"}}, false},
		{"a confirmation that adds a criterion", casekinds.CasePlanConfirmation, map[string]any{"kind": plans.QuestionConfirmation, "change": []string{"csv_export added"}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, k := planWorld(t, policy.AutonomyFullAuto, nil, c.kind)
			if err := w.pg.SetCaseFacts(ctx, k.ID, c.facts); err != nil {
				t.Fatal(err)
			}
			_, err := w.runner.Act(ctx, factoryd.ActInput{TaskID: "t1", CaseID: k.ID, By: kernel.ChatUser, Rung: 2,
				Res: cases.Resolution{Action: cases.ActNote, Note: "x"}})
			if refused := err != nil && strings.HasPrefix(err.Error(), refusal); refused != c.refused || !c.refused && err != nil {
				t.Fatalf("Act = %v, want the outcome's refusal %v", err, c.refused)
			}
		})
	}
}

func TestTheIntentIsOnlyAddedTo(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	add := func(e plans.IntentEntry) (int, bool) {
		seq, added, err := w.pg.AddPlanIntent(ctx, "t-plan", e)
		if err != nil {
			t.Fatal(err)
		}
		return seq, added
	}
	if seq, added := add(plans.IntentEntry{Kind: plans.IntentRequest, Author: "alice", Text: "Build it.", Ref: "issue"}); seq != 1 || !added {
		t.Fatalf("the first entry: %d, %v", seq, added)
	}
	if seq, added := add(plans.IntentEntry{Kind: plans.IntentRequest, Author: "bob", Text: "Build something else.", Ref: "issue"}); seq != 0 || added {
		t.Fatalf("a second entry of the same ref: %d, %v; want none", seq, added)
	}
	if seq, added := add(plans.IntentEntry{Kind: plans.IntentComment, Author: "bob", Text: "Drop the stats.", Ref: "replan 1"}); seq != 2 || !added {
		t.Fatalf("the next entry: %d, %v", seq, added)
	}
	if got := intentOf(t, w, "t-plan"); !reflect.DeepEqual(got, []plans.IntentEntry{{Seq: 1, Kind: plans.IntentRequest, Author: "alice", Text: "Build it.", Ref: "issue"},
		{Seq: 2, Kind: plans.IntentComment, Author: "bob", Text: "Drop the stats.", Ref: "replan 1"}}) {
		t.Fatalf("intent %+v, want the first request kept and the comment after it", got)
	}
}

// intentLabels are the label door's calls and the review model's so far.
func intentLabels(w *world) int {
	labels, chats := w.intent.calls()
	return labels + chats
}

func TestAPlanNoHumanWroteHoldsNoRequestAndIsNotChecked(t *testing.T) {
	w := newWorld(t)
	questTask(w)
	w.exec(`UPDATE tasks SET author = '', source = $1 WHERE id = 't-plan'`, kernel.SourceAlert)
	if res, err := questFile(w, testPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("filing: %+v (%v)", res, err)
	}
	w.mustRequest("t-plan", 1)
	if got := intentOf(t, w, "t-plan"); len(got) != 0 {
		t.Fatalf("intent %+v, want none: the factory's words are no human's", got)
	}
	if got := intentChecks(t, w); len(got) != 0 || intentLabels(w) != 0 {
		t.Fatalf("checks %q, %d model calls; want none", got, intentLabels(w))
	}
	if qs := intentQuestions(t, w, 1); slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionIntent }) {
		t.Fatalf("questions %+v, want no intent question", qs)
	}
}

func TestAChatFilingKeepsTheHumansChatWordsAsItsRequest(t *testing.T) {
	ctx := context.Background()
	const asked = "I want short links for the newsletter.\n\nAnd count the clicks, please."
	for _, c := range []struct {
		name, asked string
		want        []plans.IntentEntry
	}{
		{"the human's turn", asked, []plans.IntentEntry{{Seq: 1, Kind: plans.IntentRequest, Author: "alice", Text: asked, Ref: "chat"}}},
		{"a wake's turn", "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			questTask(w)
			// the agent's filing names it as the actor and alice as the human whose turn it ran in
			detail := map[string]any{"track": policy.TrackPlan, "title": "Link shortener", "decider": "agent", kernel.TurnOf: "alice"}
			if c.asked != "" {
				detail["asked"] = c.asked
			}
			if _, err := w.pg.Record(ctx, kernel.Event{Repository: "linkshort/linkshort", IssueNumber: 1, Kind: kernel.EventCardFiled, Actor: kernel.ChatUser, Via: kernel.ViaChat, Detail: detail}); err != nil {
				t.Fatal(err)
			}
			if f, ok, err := w.pg.FiledFor(ctx, "linkshort/linkshort", 1); err != nil || !ok || f.By != "alice" || !f.Chat {
				t.Fatalf("the filing = %+v, %v, %v; want the chat's filing for alice", f, ok, err)
			}
			for range 2 {
				if err := w.pg.MarkChatFiled(ctx, "linkshort/linkshort", 1, "So links stay short."); err != nil {
					t.Fatal(err)
				}
			}
			if res, err := questFile(w, testPlan()); err != nil || res.Revision != 1 {
				t.Fatalf("filing: %+v (%v)", res, err)
			}
			w.mustRequest("t-plan", 1)
			if got := intentOf(t, w, "t-plan"); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("intent %+v, want %+v: the issue is the agent's writing", got, c.want)
			}
			if checked := len(intentChecks(t, w)); checked != len(c.want) {
				t.Fatalf("%d checks, want %d", checked, len(c.want))
			}
		})
	}
}

func TestARefiledChangeAHumanUndidIsCheckedAgain(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questRequest(w, testPlan())
	w.intent.set(policy.IntentNarrows, 0.95, "")
	narrowed := testPlan()
	narrowed.Spec.Outcome = "A link shortener: links with slugs that redirect."
	raw, _ := json.Marshal(narrowed)
	add := func(sha string) int {
		n, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, sha)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	w.mustRequest("t-plan", add("r2"))
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 2, []factoryd.PlanAnswer{{Idx: 1, Decision: factoryd.DecisionRevise, Text: "Count the clicks too."}}, "alice"); err != nil {
		t.Fatal(err)
	}
	w.mustRequest("t-plan", add("r3"))
	if got := intentChecks(t, w); !slices.Equal(got, []string{`[1,"inside","label","p 0.99"]`, `[2,"narrows","label","p 0.95"]`, `[3,"narrows","label","p 0.95"]`}) {
		t.Fatalf("checks %q, want revision 3 checked against revision 1", got)
	}
	if q, ok := intentAsk(t, w, 3); !ok || q.Kind != plans.QuestionConfirmation || !slices.Equal(q.Change, []string{"the outcome changed"}) {
		t.Fatalf("revision 3's questions %+v, want its confirmation on the outcome", intentQuestions(t, w, 3))
	}
}

func TestARevisionAskedBeforeTheCheckIsNotChecked(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	if res, err := questFile(w, testPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("filing: %+v (%v)", res, err)
	}
	if _, _, err := w.pg.AppendPlanQuestion(ctx, "t-plan", 1, plans.PlanQuestion{Text: "Confirmation of revision 1", Kind: plans.QuestionConfirmation}); err != nil {
		t.Fatal(err)
	}
	w.mustRequest("t-plan", 1)
	if got := intentChecks(t, w); len(got) != 0 || intentLabels(w) != 0 {
		t.Fatalf("checks %q, %d model calls; want none on a revision asked before", got, intentLabels(w))
	}
}

func TestAnIdenticalRefileOfAChangePastWhatWasAskedWaitsForTheHuman(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questRequest(w, testPlan())
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 1, []factoryd.PlanAnswer{{Idx: 1, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
		t.Fatal(err)
	}
	add := func(p plans.Plan, sha string) int {
		raw, _ := json.Marshal(p)
		n, err := w.pg.AddPlanRevision(ctx, "t-plan", raw, sha)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	counted := testPlan()
	counted.Spec.Outcome = "A link shortener that counts the clicks of each link."
	w.mustRequest("t-plan", add(counted, "r2"))
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 2, []factoryd.PlanAnswer{{Idx: 1, Decision: factoryd.DecisionRevise, Text: "Count the clicks per day."}}, "alice"); err != nil {
		t.Fatal(err)
	}
	// revision 3 reads as revision 1, which alice confirmed, and its change
	// from revision 2 narrows what was asked
	first, _, err := w.pg.PlanRevision(ctx, "t-plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	w.intent.set(policy.IntentNarrows, 0.95, "")
	n, err := w.pg.AddPlanRevision(ctx, "t-plan", first.Plan, "r3")
	if err != nil {
		t.Fatal(err)
	}
	w.mustRequest("t-plan", n)
	qs := intentQuestions(t, w, 3)
	if len(qs) != 1 || qs[0].Kind != plans.QuestionConfirmation || !slices.Equal(qs[0].Change, []string{"the outcome changed"}) || qs[0].Answered() {
		t.Fatalf("revision 3's questions %+v, want its confirmation carrying the narrowing, open for a human", qs)
	}
}

// offerCase is the live case of t-plan's question index.
func offerCase(t *testing.T, w *world, index int) cases.Case {
	t.Helper()
	live, err := w.pg.OpenCasesOf(context.Background(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(live, func(c cases.Case) bool {
		return c.Kind == casekinds.CasePlanQuestion && cardfaces.FactInt(c, "index") == index
	})
	if i < 0 {
		t.Fatalf("cases %+v, want question %d's", live, index)
	}
	return live[i]
}

// offerEffects are the effect lines of the choices of case c's face.
func offerEffects(w *world, c cases.Case) []string {
	var out []string
	for _, a := range factoryd.FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Card: w.task("t-plan")}).Answers {
		if a.Variant == cases.VariantPlan {
			out = append(out, a.Effect)
		}
	}
	return out
}

// Each offer of a plan's question is checked against the human's words
// before the question asks, once: its label is stored with the question,
// its case opens with the labels, and the human's face says each.
func TestEachOfferIsCheckedBeforeItsQuestionAsks(t *testing.T) {
	w := newWorld(t)
	w.intent.offers = map[string]string{"5 minutes": policy.IntentWidens, "1 hour": policy.IntentContradicts}
	p := testPlan()
	p.Questions = questQuestions()
	questRequest(w, p)
	qs := intentQuestions(t, w, 1)
	if len(qs) != 3 || !slices.Equal(qs[0].OfferLabels, []string{"inside", "widens", "contradicts"}) ||
		!slices.Equal(qs[1].OfferLabels, []string{"inside", "inside"}) || qs[2].OfferLabels != nil {
		t.Fatalf("questions %+v, want a label for each offer and none on the confirmation", qs)
	}
	c := offerCase(t, w, 1)
	if got := cardfaces.FactStrings(c, "offer_labels"); !slices.Equal(got, []string{"inside", "widens", "contradicts"}) {
		t.Fatalf("the case holds the labels %q", got)
	}
	if got := offerEffects(w, c); !slices.Equal(got, []string{
		"A probe a minute. This stays inside what was asked. The plan stays as filed.",
		"A probe every five minutes. This goes beyond what was asked. The plan goes back to the planner.",
		"A probe an hour. This goes against what was asked. The plan goes back to the planner."}) {
		t.Fatalf("the face's effects %q", got)
	}
	inputs, _, _ := w.intent.seen()
	if len(inputs) != 6 {
		t.Fatalf("%d label calls, want the revision's and one for each of the 5 offers", len(inputs))
	}
	first := []factoryd.IntentChange{
		{What: "the plan follows this answer to the planner's question \u201cHow often does the checker probe a site?\u201d", After: "60 seconds\nA probe a minute."}}
	if !slices.ContainsFunc(inputs[1:], func(in factoryd.IntentInput) bool {
		return slices.Equal(in.Intent, []string{intentRequest.Text}) && reflect.DeepEqual(in.Change, first)
	}) {
		t.Fatalf("the offers' checks read %+v, want %+v among them", inputs[1:], first)
	}
	if most := w.intent.most.Load(); most < 2 || most > 4 {
		t.Fatalf("%d checks ran at once, want 2 to 4", most)
	}
	w.mustRequest("t-plan", 1)
	if labels, _ := w.intent.calls(); labels != 6 {
		t.Fatalf("%d label calls after a second request, want no offer checked again", labels)
	}
}

// A check of an offer that gives no label leaves the offer to a human, as
// a revision's check that gives none leaves the change.
func TestAnOfferWhoseCheckGaveNoLabelIsTheHumans(t *testing.T) {
	w := newWorld(t)
	w.intent.offers = map[string]string{"5 minutes": ""}
	p := testPlan()
	p.Questions = questQuestions()[:1]
	questRequest(w, p)
	if qs := intentQuestions(t, w, 1); !slices.Equal(qs[0].OfferLabels, []string{"inside", "", "inside"}) {
		t.Fatalf("labels %q, want none for the offer whose check failed", qs[0].OfferLabels)
	}
	c := offerCase(t, w, 1)
	if agents, humans := cardfaces.SplitOffers(c); !slices.Equal(agents, []string{"60 seconds", "1 hour"}) || !slices.Equal(humans, []string{"5 minutes"}) {
		t.Fatalf("the agent may give %q and a human alone %q", agents, humans)
	}
	if got := offerEffects(w, c); len(got) != 3 || got[1] != "A probe every five minutes. This could not be checked against what was asked. The plan goes back to the planner." {
		t.Fatalf("the face's effects %q", got)
	}
}

// The agent's own words are checked as an offer is; a plan no human wrote
// holds nothing to check them against.
func TestTheAgentsOwnAnswerIsChecked(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questRequest(w, testPlan())
	w.intent.set(policy.IntentWidens, 0.95, "")
	q := plans.PlanQuestion{Text: "Does the board need a login?", Choices: []string{"Yes", "No"}, Changes: []string{"Adds a login page", "The board stays open."},
		OfferLabels: []string{policy.IntentWidens, policy.IntentInside}}
	if label, judged, err := w.runner.AnswerLabel(ctx, "t-plan", 1, q, 0, "yes"); err != nil || !judged || label != policy.IntentWidens {
		t.Fatalf("the label %q, judged %v, %v; want widens", label, judged, err)
	}
	inputs, _, _ := w.intent.seen()
	if got, want := inputs[len(inputs)-1].Change, []factoryd.IntentChange{{What: "the plan follows this answer, in the project agent's own words, to the planner's question \u201cDoes the board need a login?\u201d, " +
		"which offered: 1. \u201cYes\u201d (Adds a login page. This goes beyond what was asked.); 2. \u201cNo\u201d (The board stays open. This stays inside what was asked.)", After: "yes"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the check of the agent's words read %+v, want %+v", got, want)
	}
	w.exec(`DELETE FROM plan_intent WHERE task_id = 't-plan'`)
	w.exec(`UPDATE tasks SET author = '', source = $1 WHERE id = 't-plan'`, kernel.SourceAlert)
	if label, judged, err := w.runner.AnswerLabel(ctx, "t-plan", 1, q, 0, "yes"); err != nil || judged || label != "" {
		t.Fatalf("the label %q, judged %v, %v; want none on a plan with no human's words", label, judged, err)
	}
}

// While the models that check an offer are away, the question still reaches
// its card with the labels the other checks gave: the unchecked offer is a
// human's.
func TestAQuestionAsksWhileAnOffersCheckIsAway(t *testing.T) {
	w := newWorld(t)
	w.intent.offers = map[string]string{"5 minutes": "away"}
	questTask(w)
	w.exec(`UPDATE tasks SET required_capabilities = '["coder"]' WHERE id = 't-plan'`)
	p := testPlan()
	p.Questions = questQuestions()
	if res, err := questFile(w, p); err != nil || res.Revision != 1 {
		t.Fatalf("filing: %+v (%v)", res, err)
	}
	w.mustRequest("t-plan", 1)
	if qs := intentQuestions(t, w, 1); len(qs) != 3 || !slices.Equal(qs[0].OfferLabels, []string{"inside", "", "inside"}) || !slices.Equal(qs[1].OfferLabels, []string{"inside", "inside"}) {
		t.Fatalf("questions %+v, want every label but that of the offer whose check failed", qs)
	}
	if got := w.task("t-plan").Status; got != "waiting-human" {
		t.Fatalf("the plan is %s, want it waiting for its answers", got)
	}
}

// The project agent sends no plan back to its planner while a question of
// the planner waits; a human does.
func TestTheAgentReplansNoPlanWhoseQuestionWaits(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	p := testPlan()
	p.Questions = questQuestions()[:1]
	questRequest(w, p)
	w.atAutonomy(policy.AutonomyFullAuto)
	_, err := w.runner.Replan(ctx, "t-plan", factoryd.ReplanAsk{By: kernel.ChatUser, Comment: "Add a login page."})
	const want = "Question 1 of the plan's revision 1 is open. Until it has its answer, you may only answer it: call `answer` with `revision` 1 and an answer that stays inside what was asked. " +
		"If you have none, leave the plan to a human, or hand up the case you hold with `hand_up`."
	if err == nil || err.Error() != want {
		t.Fatalf("the agent's replan = %v, want %q", err, want)
	}
	if offerCase(t, w, 1).Status != cases.CaseOpen {
		t.Fatal("the question's case ended")
	}
	if _, err := w.runner.Replan(ctx, "t-plan", factoryd.ReplanAsk{By: "alice", Comment: "Add a login page."}); err != nil && strings.HasPrefix(err.Error(), "Question 1") {
		t.Fatalf("the human's replan = %v, want it past the question", err)
	}
}
