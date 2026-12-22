package planning_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
		r, err := factoryd.ReadRequest(ctx, w.pg, a, task, nil)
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

func TestAChangePastWhatWasAskedWaitsForTheHumansAnswer(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, answer string
		filed        bool
	}{
		{"kept", plans.IntentKeep, true},
		{"undone", plans.IntentUndo, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.intent.set(policy.IntentNarrows, 0.95, "")
			if ref := questRequest(w, testPlan()); len(ref.Filed) != 0 || w.task("t-plan").Status != "waiting-human" {
				t.Fatalf("ref %+v, plan %s; want it waiting", ref, w.task("t-plan").Status)
			}
			qs := intentQuestions(t, w, 1)
			want := plans.PlanQuestion{Text: "Plan \u201cLink shortener\u201d narrows what was asked. Keep the change?", Kind: plans.QuestionIntent,
				Intent: policy.IntentNarrows, Change: intentFirst, Grounds: "p 0.95", Choices: []string{"Keep the change", "Undo the change"}, Recommended: "Keep the change",
				Changes: []string{"The change stays.", "The change is undone."}}
			if len(qs) != 2 || qs[0].Kind != plans.QuestionConfirmation || qs[0].Intent != "" || !reflect.DeepEqual(qs[1], want) {
				t.Fatalf("questions %+v\nwant the confirmation, then %+v", qs, want)
			}
			rows, err := w.pg.TaskEventsOfKind(ctx, "t-plan", kernel.EventQuestionAsked, 10)
			if err != nil {
				t.Fatal(err)
			}
			if d := rows[0].Detail; d["index"] != float64(2) || d["kind"] != plans.QuestionIntent || !reflect.DeepEqual(d["intent"], []any{intentRequest.Text}) || d["recommended_by"] != nil {
				t.Fatalf("the intent question's row %+v", d)
			}
			if !strings.HasPrefix(w.f.Issue("linkshort/linkshort", 1).Comments[0].Body, "Plan revision 1, written by the planner.\n\n") {
				t.Fatal("the comment says inside")
			}
			// the plan's questions come before its confirmation
			faces := intentFaces(t, w)
			if len(faces) != 2 || faces[1].Story.Reason != "" {
				t.Fatalf("faces %+v, want the intent question's and the confirmation's without the line", faces)
			}
			var offers []string
			for _, o := range faces[0].Offers {
				offers = append(offers, o.Label)
			}
			if f := faces[0]; f.Ask != want.Text || f.Why != "Only a human keeps a change past what was asked." ||
				f.Story.Planned != "What was asked: Link shortener Build a link shortener." ||
				f.Story.Happened != "What changed: the outcome changed; the glossary changed; all_green added; links_crud added; redirect_302 added." ||
				f.Preselected != "" || !slices.Equal(offers[:3], []string{"Keep the change", "Undo the change", "Answer in my words"}) {
				t.Fatalf("the intent question's face %+v, offers %q", f, offers)
			}

			if err := factoryd.AnswerPlanQuestions(ctx, w.pg, w.wf, "t-plan", 1, []factoryd.PlanAnswer{{Idx: 1, Decision: plans.DecisionConfirm}, {Idx: 2, Text: c.answer}}, "alice"); err != nil {
				t.Fatal(err)
			}
			if got := intentOf(t, w, "t-plan"); !reflect.DeepEqual(got, []plans.IntentEntry{intentRequest,
				{Seq: 2, Kind: plans.IntentAnswer, Author: "alice", Text: "Confirmation of revision 1: confirm", Ref: "r1q1"},
				{Seq: 3, Kind: plans.IntentAnswer, Author: "alice", Text: "Plan \u201cLink shortener\u201d narrows what was asked. Keep the change?: " + c.answer, Ref: "r1q2"}}) {
				t.Fatalf("intent %+v, want the request and both answers", got)
			}
			if added, _ := w.pg.TaskEventsOfKind(ctx, "t-plan", kernel.EventIntentAdded, 10); len(added) != 3 {
				t.Fatalf("%d intent_added rows, want 3", len(added))
			}
			ref := w.mustRequest("t-plan", 1)
			if filed := len(ref.Filed) == 4 && ref.Confirmed; filed != c.filed || ref.Answered == c.filed {
				t.Fatalf("ref %+v; want filed %v", ref, c.filed)
			}
		})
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
		{"inside at 0.8 is the review model's", 0.8, 1, `[1,"widens","big","by big: label inside p 0.80 below 0.90"]`,
			"Plan \u201cLink shortener\u201d widens what was asked. Keep the change?"},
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
			qs := intentQuestions(t, w, 1)
			asked := ""
			if len(qs) == 2 {
				asked = qs[1].Text
			}
			if asked != c.asked {
				t.Fatalf("questions %+v, want the intent question %q", qs, c.asked)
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
	spec.Stages = []plans.Stage{{ID: "core", Title: "The links"}, {ID: "polish", Title: "The redirects"}, {ID: "sharing", Title: "Share a link"}}
	drop := func(kind, id, reason string) {
		if _, err := w.pg.Record(ctx, kernel.Event{Repository: "linkshort/linkshort", TaskID: "t-plan", Kind: kernel.EventPlanItem, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
			Detail: map[string]any{"step": "planner-replan", "kind": kind, "id": id, "op": "drop", "reason": reason}}); err != nil {
			t.Fatal(err)
		}
	}
	drop("criterion", "all_green", "The gate runs every test itself.")
	w.mustRequest("t-plan", add(spec, "r3"))
	qs := intentQuestions(t, w, 3)
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 3, []factoryd.PlanAnswer{{Idx: len(qs), Text: plans.IntentKeep}}, "alice"); err != nil {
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
		qs := intentQuestions(t, w, revision)
		if i := slices.IndexFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionIntent }); i >= 0 {
			return qs[i].Change
		}
		return nil
	}
	if got := change(3); !slices.Equal(got, []string{"the outcome changed", "stage core added", "stage polish added", "stage sharing added",
		"all_green removed: The gate runs every test itself.", "links_crud changed", "redirect_301 replaces redirect_302"}) {
		t.Fatalf("revision 3 changes %q of revision 2", got)
	}
	if got := change(4); !slices.Equal(got, []string{"stage polish changed", "stage ux added", "stage sharing dropped: Sharing waits for the accounts.", "stages reordered: polish, core"}) {
		t.Fatalf("revision 4 changes %q of revision 3", got)
	}
}

func TestTheAgentAnswersNoIntentQuestion(t *testing.T) {
	ctx := context.Background()
	w, k := planWorld(t, policy.AutonomyFullAuto, nil, casekinds.CasePlanQuestion)
	if err := w.pg.SetCaseFacts(ctx, k.ID, map[string]any{"kind": plans.QuestionIntent}); err != nil {
		t.Fatal(err)
	}
	_, err := w.runner.Act(ctx, factoryd.ActInput{TaskID: "t1", CaseID: k.ID, By: kernel.ChatUser, Rung: 2,
		Res: cases.Resolution{Action: cases.ActNote, Note: "x"}})
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.HasPrefix(err.Error(), "Whether the plan keeps a change past what was asked is the human's decision, made on the plan's card with Keep the change or Undo the change.") {
		t.Fatalf("Act = %v, want the intent question's refusal", err)
	}
}

func TestOnlyAHumansAnswerJoinsTheIntent(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	p := testPlan()
	p.Questions = questQuestions()
	questRequest(w, p)
	if err := factoryd.AnswerPlanQuestions(ctx, w.pg, w.wf, "t-plan", 1, []factoryd.PlanAnswer{{Idx: 1, Text: "5 minutes"}}, kernel.ChatUser); err != nil {
		t.Fatal(err)
	}
	if err := factoryd.AnswerPlan(ctx, w.pg, w.wf, "t-plan", 1, 2, "", "7 days", "alice"); err != nil {
		t.Fatal(err)
	}
	if got := intentOf(t, w, "t-plan"); !reflect.DeepEqual(got, []plans.IntentEntry{intentRequest,
		{Seq: 2, Kind: plans.IntentAnswer, Author: "alice", Text: "How long are the results kept?: 7 days", Ref: "r1q2"}}) {
		t.Fatalf("intent %+v, want the request and alice's answer alone", got)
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
			detail := map[string]any{"track": policy.TrackPlan, "title": "Link shortener"}
			if c.asked != "" {
				detail["asked"] = c.asked
			}
			if _, err := w.pg.Record(ctx, kernel.Event{Repository: "linkshort/linkshort", IssueNumber: 1, Kind: kernel.EventCardFiled, Actor: "alice", Via: kernel.ViaChat, Detail: detail}); err != nil {
				t.Fatal(err)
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
	qs := intentQuestions(t, w, 2)
	answers := []factoryd.PlanAnswer{{Idx: len(qs), Text: plans.IntentUndo}}
	if qs[0].Kind == plans.QuestionConfirmation {
		answers = append(answers, factoryd.PlanAnswer{Idx: 1, Decision: plans.DecisionConfirm})
	}
	if err := w.pg.AnswerPlanQuestions(ctx, "t-plan", 2, answers, "alice"); err != nil {
		t.Fatal(err)
	}
	w.mustRequest("t-plan", add("r3"))
	if got := intentChecks(t, w); !slices.Equal(got, []string{`[1,"inside","label","p 0.99"]`, `[2,"narrows","label","p 0.95"]`, `[3,"narrows","label","p 0.95"]`}) {
		t.Fatalf("checks %q, want revision 3 checked against revision 1", got)
	}
	qs = intentQuestions(t, w, 3)
	if i := slices.IndexFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionIntent }); i < 0 || !slices.Equal(qs[i].Change, []string{"the outcome changed"}) {
		t.Fatalf("revision 3's questions %+v, want the intent question on the outcome", qs)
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
