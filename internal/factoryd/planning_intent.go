package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// intentShown is the most of one intent entry, in runes, the intent
// question shows; the plan keeps it whole.
const intentShown = 600

// addIntent adds e to plan t's intent, and its row once it is added.
func addIntent(ctx context.Context, store Store, t kernel.Task, e plans.IntentEntry) error {
	seq, added, err := store.AddPlanIntent(ctx, t.ID, e)
	if err != nil || !added {
		return err
	}
	_, err = store.Record(ctx, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventIntentAdded,
		Actor: e.Author, Via: kernel.ViaFactoryd, Detail: map[string]any{"kind": e.Kind, "seq": seq},
		IdentityKey: kernel.IdentityKey(kernel.EventIntentAdded, t.ID, strconv.Itoa(seq))})
	return err
}

// addAnswerIntent adds a human's answers to questions qs of plan task
// taskID's revision to its intent, each as its question and its reply.
// Any other answerer adds none. A write that fails is logged: the answer
// keeps its words.
func addAnswerIntent(ctx context.Context, store Store, taskID string, revision int, qs []plans.PlanQuestion, answers []PlanAnswer, by string) {
	if !gateresults.IsPerson(by) {
		return
	}
	t, ok, err := store.Task(ctx, taskID)
	if err != nil || !ok {
		log.Printf("plan %s: the intent of its answers: the task: %v", taskID, err)
		return
	}
	for _, a := range answers {
		if a.Idx < 1 || a.Idx > len(qs) {
			continue
		}
		q := qs[a.Idx-1]
		q.Decision, q.Answer = a.Decision, a.Text
		e := plans.IntentEntry{Kind: plans.IntentAnswer, Author: by, Text: answerIntent(revision, q), Ref: fmt.Sprintf("r%dq%d", revision, a.Idx)}
		if err := addIntent(ctx, store, t, e); err != nil {
			log.Printf("plan %s: the intent of the answer to question %d of revision %d: %v", taskID, a.Idx, revision, err)
		}
	}
}

// answerIntent is answer q to a question of revision as the intent holds
// it: the question and the reply, a confirmation by its revision alone,
// whose text is the plan's own.
func answerIntent(revision int, q plans.PlanQuestion) string {
	if q.Kind == plans.QuestionConfirmation {
		return fmt.Sprintf("Confirmation of revision %d: %s", revision, q.Reply())
	}
	return q.Text + ": " + q.Reply()
}

// answerLine is answered question q as the planner reads it: its words and
// the reply, and an intent question's change lines.
func answerLine(q plans.PlanQuestion) string {
	line := q.Text + ": " + q.Reply()
	if q.Kind == plans.QuestionIntent && len(q.Change) > 0 {
		line += ". The change: " + strings.Join(q.Change, "; ") + "."
	}
	return line
}

// specDelta is what next changes in prev's spec, one line each: the
// outcome, the glossary, the structure rules switched off with their
// reason, the stages (stageDelta), then the criteria sorted
// (criteriaDelta, and "<id> changed" for an id both hold with two
// definitions). A dropped stage and a removed criterion carry the reason
// why holds for it ("stage <id>", "criterion <id>"), when it holds one.
// None when the spec is the same.
func specDelta(prev, next plans.Plan, why map[string]string) []string {
	a, b := cmp.Or(prev.Spec, &plans.Spec{}), cmp.Or(next.Spec, &plans.Spec{})
	var lines []string
	if a.Outcome != b.Outcome {
		lines = append(lines, "the outcome changed")
	}
	if !slices.Equal(a.Glossary, b.Glossary) {
		lines = append(lines, "the glossary changed")
	}
	if !slices.Equal(a.RulesOff, b.RulesOff) || a.RulesOffReason != b.RulesOffReason {
		lines = append(lines, "the structure rules it switches off changed")
	}
	lines = append(lines, stageDelta(prev.Stages, next.Stages, why)...)
	criteria := criteriaDelta(prev, next)
	for i, line := range criteria {
		if id, ok := strings.CutSuffix(line, " removed"); ok && why[draftCriterion+" "+id] != "" {
			criteria[i] += ": " + why[draftCriterion+" "+id]
		}
	}
	held := map[string]plans.PlanCriterion{}
	for _, c := range prev.Criteria {
		held[c.ID] = c
	}
	for _, c := range next.Criteria {
		if was, ok := held[c.ID]; ok && !plans.SameDefinition(was, c) {
			criteria = append(criteria, c.ID+" changed")
		}
	}
	slices.Sort(criteria)
	return append(lines, criteria...)
}

// stageDelta is what next does to the stages prev holds, one line each:
// "stage <id> added", "stage <id> dropped" with its reason in why, "stage
// <id> changed" for a new title, summary or after, and "stages reordered:
// <ids>" when the stages both hold run in another order, in next's order.
func stageDelta(prev, next []plans.Stage, why map[string]string) []string {
	held := map[string]plans.Stage{}
	for _, s := range prev {
		held[s.ID] = s
	}
	kept := map[string]bool{}
	var lines, order, was []string
	for _, s := range next {
		old, ok := held[s.ID]
		switch {
		case !ok:
			lines = append(lines, "stage "+s.ID+" added")
			continue
		case old.Title != s.Title || old.Summary != s.Summary || !slices.Equal(old.After, s.After):
			lines = append(lines, "stage "+s.ID+" changed")
		}
		kept[s.ID] = true
		order = append(order, s.ID)
	}
	for _, s := range prev {
		if kept[s.ID] {
			was = append(was, s.ID)
		} else {
			line := "stage " + s.ID + " dropped"
			if r := why[draftStage+" "+s.ID]; r != "" {
				line += ": " + r
			}
			lines = append(lines, line)
		}
	}
	if !slices.Equal(order, was) {
		lines = append(lines, "stages reordered: "+strings.Join(order, ", "))
	}
	return lines
}

// IntentInput is the state the intent check reads: the human's words, the
// spec as the revision holds it, and what the revision changed.
type IntentInput struct {
	Intent  []string   `json:"intent"`
	SpecNow IntentSpec `json:"spec_now"`
	Change  []string   `json:"change"`
}

// IntentSpec is a revision's spec as the intent check reads it.
type IntentSpec struct {
	Outcome  string            `json:"outcome"`
	Stages   []IntentStage     `json:"stages,omitempty"`
	Criteria []IntentCriterion `json:"criteria,omitempty"`
}

// IntentStage is one stage of the spec: its id, title and summary.
type IntentStage struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// IntentCriterion is one criterion of the spec: its id and its promise.
type IntentCriterion struct {
	ID      string `json:"id"`
	Promise string `json:"promise"`
}

// intentInput is the intent check's state of plan p with its intent and
// the change lines.
func intentInput(intent []plans.IntentEntry, p plans.Plan, change []string) IntentInput {
	in := IntentInput{Change: change}
	for _, e := range intent {
		in.Intent = append(in.Intent, e.Text)
	}
	if p.Spec != nil {
		in.SpecNow.Outcome = p.Spec.Outcome
	}
	for _, s := range p.Stages {
		in.SpecNow.Stages = append(in.SpecNow.Stages, IntentStage{ID: s.ID, Title: s.Title, Summary: s.Summary})
	}
	for _, c := range p.Criteria {
		in.SpecNow.Criteria = append(in.SpecNow.Criteria, IntentCriterion{ID: c.ID, Promise: PromiseOf(c)})
	}
	return in
}

// intentChoices are the intent check's labels with what each means.
var intentChoices = []gateway.Choice{
	{Name: policy.IntentInside, Means: "the plan does what the human asked, no less and no more"},
	{Name: policy.IntentNarrows, Means: "the plan leaves out something the human asked for"},
	{Name: policy.IntentWidens, Means: "the plan adds work the human did not ask for"},
	{Name: policy.IntentContradicts, Means: "the plan goes against what the human asked"},
}

// IntentChecked is a revision's intent check: its label, who answered and
// the line that says so, or why no label came.
type IntentChecked struct {
	Label, By, Grounds, Failed string
}

// IntentLabel is the intent check of plan t on in, on the plan card's
// account: the label model's label stands at its bound, and the class's
// review model answers below it (labelAnswer). A step that cannot answer,
// refused, with no model or with no label, says why in Failed; any other
// error the activity retries.
func (r *planning) IntentLabel(ctx context.Context, t kernel.Task, in IntentInput) (IntentChecked, error) {
	p, err := prompts.Build(policy.PurposeIntentCheck, "")
	if err != nil {
		return IntentChecked{}, err
	}
	v, by, err := labelAnswer[answers.IntentAnswer](ctx, r.runnerBase, t, r.cfg.Policy().Document.Limits.SupervisorTimeout, p, intentChoices, in)
	var refusal *policy.Refusal
	var bad *BadAnswerError
	var none *noChatModelError
	switch {
	case errors.As(err, &refusal):
		return IntentChecked{Failed: "the gateway refused the intent check (" + refusal.Decision + "): " + refusal.Reason}, nil
	case errors.As(err, &none):
		return IntentChecked{Failed: none.Error()}, nil
	case errors.As(err, &bad):
		return IntentChecked{Failed: "the intent check's answer is no label: " + bad.Error()}, nil
	case err != nil:
		return IntentChecked{}, err
	}
	return IntentChecked{Label: v.Label, By: by.Model, Grounds: by.line()}, nil
}

// intentChecked is the intent check revision of plan id recorded, false
// when none is.
func (r *planning) intentChecked(ctx context.Context, id string, revision int) (IntentChecked, bool, error) {
	rows, err := r.store.TaskEventsOfKind(ctx, id, kernel.EventIntentChecked, 1000)
	if err != nil {
		return IntentChecked{}, false, err
	}
	for _, e := range rows {
		if n, _ := sessionfacts.ToInt(e.Detail["revision"]); n != revision {
			continue
		}
		str := func(k string) string { s, _ := e.Detail[k].(string); return s }
		return IntentChecked{Label: str("label"), By: str("by"), Grounds: str("grounds"), Failed: str("failed")}, true, nil
	}
	return IntentChecked{}, false, nil
}

// checkIntent is the intent check of revision n of plan t, p, when it
// changes the spec of the revision before it that the check let stand
// (intentBase), or is the first: due tells whether it is, and change are
// its lines. It runs once a revision, when the revision is first
// requested: its row read back on any later call, and a revision whose
// questions were stored before it ran has none. The human's words the
// plan holds join the intent first (gatherIntent); a plan with none has
// nothing to compare and is not checked.
func (r *planning) checkIntent(ctx context.Context, t kernel.Task, n int, p plans.Plan) (c IntentChecked, change []string, due bool, err error) {
	prev, err := r.intentBase(ctx, t.ID, n)
	if err != nil {
		return IntentChecked{}, nil, false, err
	}
	why, err := r.dropReasons(ctx, t.ID)
	if err != nil {
		return IntentChecked{}, nil, false, err
	}
	if change = specDelta(prev, p, why); len(change) == 0 {
		return IntentChecked{}, nil, false, nil
	}
	if c, ok, err := r.intentChecked(ctx, t.ID, n); err != nil || ok {
		return c, change, ok, err
	}
	if asked, err := r.store.PlanQuestions(ctx, t.ID, n); err != nil || len(asked) > 0 {
		return IntentChecked{}, nil, false, err
	}
	intent, err := r.gatherIntent(ctx, t)
	if err != nil || len(intent) == 0 {
		return IntentChecked{}, nil, false, err
	}
	if c, err = r.IntentLabel(ctx, t, intentInput(intent, p, change)); err != nil {
		return IntentChecked{}, nil, false, err
	}
	detail := map[string]any{"revision": n}
	if c.Failed != "" {
		detail["failed"] = c.Failed
	} else {
		detail["label"], detail["by"], detail["grounds"] = c.Label, c.By, c.Grounds
	}
	err = r.timeline.RecordFactRow(ctx, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventIntentChecked,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: detail, IdentityKey: kernel.IdentityKey(kernel.EventIntentChecked, t.ID, strconv.Itoa(n))})
	return c, change, true, err
}

// intentBase is the newest revision of plan id before n that the intent
// check let stand: one with no intent question, or whose intent question
// a human answered Keep the change. A revision whose change a human undid,
// answered in words or left open is passed over, so the next revision is
// compared with the spec before that change. An empty plan when none is.
func (r *planning) intentBase(ctx context.Context, id string, n int) (plans.Plan, error) {
	for m := n - 1; m >= 1; m-- {
		qs, err := r.store.PlanQuestions(ctx, id, m)
		if err != nil {
			return plans.Plan{}, err
		}
		if i := slices.IndexFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionIntent }); i >= 0 && !qs[i].AsFiled() {
			continue
		}
		p, _, err := r.planAt(ctx, id, m)
		if err != nil || p == nil {
			return plans.Plan{}, err
		}
		return *p, nil
	}
	return plans.Plan{}, nil
}

// dropReasons are the reasons of plan id's newest drops of a stage or a
// criterion (plan_item rows of op drop), by "<kind> <id>".
func (r *planning) dropReasons(ctx context.Context, id string) (map[string]string, error) {
	rows, err := r.store.TaskEventsOfKind(ctx, id, kernel.EventPlanItem, 1000)
	if err != nil {
		return nil, err
	}
	why := map[string]string{}
	for _, e := range rows {
		str := func(k string) string { s, _ := e.Detail[k].(string); return s }
		key := str("kind") + " " + str("id")
		if _, seen := why[key]; !seen && str("op") == "drop" && (str("kind") == draftStage || str("kind") == draftCriterion) {
			why[key] = str("reason")
		}
	}
	return why, nil
}

// gatherIntent is plan t's intent once its request has joined it: the
// issue's title and body when a human wrote the issue. A chat's filing
// joins its human's words when the card is marked (MarkChatFiled), and a
// plan the factory filed has no request.
func (r *planning) gatherIntent(ctx context.Context, t kernel.Task) ([]plans.IntentEntry, error) {
	if !t.ChatFiled && gateresults.IsPerson(t.Author) {
		if err := addIntent(ctx, r.store, t, plans.IntentEntry{Kind: plans.IntentRequest, Author: t.Author, Text: t.Objective, Ref: "issue"}); err != nil {
			return nil, err
		}
	}
	return r.store.PlanIntent(ctx, t.ID)
}

// intentQuestion is the intent question of plan t on check c: whether the
// plan keeps a change the check did not find inside what was asked.
func intentQuestion(t kernel.Task, c IntentChecked, change []string) plans.PlanQuestion {
	plan := "this plan"
	if name := planName(t); name != "" {
		plan = "plan \u201c" + name + "\u201d"
	}
	text := textutil.Capitalize(plan) + " " + c.Label + " what was asked. Keep the change?"
	grounds := c.Grounds
	if c.Failed != "" {
		text = "The check of " + plan + " against what was asked gave no answer. Keep the change?"
		grounds = c.Failed
	}
	return plans.PlanQuestion{Text: text, Kind: plans.QuestionIntent, Intent: c.Label, Change: change, Grounds: grounds,
		Choices: []string{plans.IntentKeep, plans.IntentUndo}, Recommended: plans.IntentKeep,
		Changes: []string{"The change stays.", "The change is undone."}}
}

// askIntent appends the intent question to revision n of plan t when check
// c did not find it inside what was asked, with its question_asked row,
// which carries the intent and the change for its face. A retry finds the
// question stored and writes the row its identity keeps single.
func (r *planning) askIntent(ctx context.Context, t kernel.Task, n int, c IntentChecked, change []string) error {
	if c.Label == policy.IntentInside {
		return nil
	}
	q := intentQuestion(t, c, change)
	q.Text = r.untrusted(t, q.Text)
	idx, inserted, err := r.store.AppendPlanQuestion(ctx, t.ID, n, q)
	if err != nil {
		return err
	}
	if !inserted {
		qs, err := r.store.PlanQuestions(ctx, t.ID, n)
		if err != nil {
			return err
		}
		idx = slices.IndexFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionIntent }) + 1
	}
	intent, err := r.store.PlanIntent(ctx, t.ID)
	if err != nil {
		return err
	}
	shown := make([]string, len(intent))
	for i, e := range intent {
		shown[i] = r.asked(t, textutil.WordCut(e.Text, intentShown))
	}
	row := PlanAskRow(q, n, idx)
	row["intent"] = shown
	return r.timeline.RecordFactRow(ctx, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventQuestionAsked,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: row, IdentityKey: kernel.IdentityKey(kernel.EventQuestionAsked, t.ID, strconv.Itoa(n), strconv.Itoa(idx))})
}

// insideLine is the line a revision's comment and its confirmation's face
// carry when the intent check found it inside what was asked.
const insideLine = "Inside what was asked."

// inside tells whether the intent check found revision of plan id inside
// what was asked.
func (r *planning) inside(ctx context.Context, id string, revision int) (bool, error) {
	c, ok, err := r.intentChecked(ctx, id, revision)
	return ok && c.Label == policy.IntentInside, err
}
