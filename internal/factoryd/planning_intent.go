package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// intentShown is the most of one intent entry, in runes, the intent
// question shows; the plan keeps it whole.
const intentShown = 600

// IntentStore is the store an intent's writer adds to: the entry and its
// row.
type IntentStore interface {
	AddPlanIntent(ctx context.Context, id string, e plans.IntentEntry) (seq int, added bool, err error)
	Record(ctx context.Context, e kernel.Event) (int64, error)
}

// AddIntent adds e to plan t's intent, and its row once it is added. A
// writer adds only a human's own words addressed to the plan.
func AddIntent(ctx context.Context, store IntentStore, t kernel.Task, e plans.IntentEntry) error {
	seq, added, err := store.AddPlanIntent(ctx, t.ID, e)
	if err != nil || !added {
		return err
	}
	_, err = store.Record(ctx, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventIntentAdded,
		Actor: e.Author, Via: kernel.ViaFactoryd, Detail: map[string]any{"kind": e.Kind, "seq": seq},
		IdentityKey: kernel.IdentityKey(kernel.EventIntentAdded, t.ID, strconv.Itoa(seq))})
	return err
}

// AnswerIntent is answer q to a question of revision as the intent holds
// it: a change kept or undone by the change's lines (keptLines), with
// the words a confirm that keeps it carries, a confirmation by its
// revision alone, whose text is the plan's own, and any other question by
// its words and the reply.
func AnswerIntent(revision int, q plans.PlanQuestion) string {
	change := keptLines(q.Change)
	switch {
	case q.AsksIntent() && q.AsFiled() && q.Kind == plans.QuestionConfirmation && q.Answer != "":
		return fmt.Sprintf("Kept the change of revision %d (%s): %s", revision, change, q.Answer)
	case q.AsksIntent() && q.AsFiled():
		return fmt.Sprintf("Kept the change of revision %d: %s.", revision, change)
	case q.Kind == plans.QuestionIntent && q.Answer == plans.IntentUndo:
		return fmt.Sprintf("Undid the change of revision %d: %s.", revision, change)
	case q.Kind == plans.QuestionIntent:
		return fmt.Sprintf("On the change of revision %d (%s): %s", revision, change, q.Reply())
	case q.Kind == plans.QuestionConfirmation:
		return fmt.Sprintf("Confirmation of revision %d: %s", revision, q.Reply())
	}
	return q.Text + ": " + q.Reply()
}

// keptLines are change lines as the intent keeps them, joined by "; ":
// without the planner's reasons of a drop or a removal, which are no
// human's words.
func keptLines(change []string) string {
	out := make([]string, len(change))
	for i, line := range change {
		out[i] = line
		for _, op := range []string{" dropped: ", " removed: "} {
			if head, _, ok := strings.Cut(line, op); ok {
				out[i] = head + strings.TrimSuffix(op, ": ")
			}
		}
	}
	return strings.Join(out, "; ")
}

// answerLine is answered question q as the planner reads it: its words and
// the reply, and the change lines of one that asks to keep the change.
func answerLine(q plans.PlanQuestion) string {
	line := q.Text + ": " + q.Reply()
	if q.AsksIntent() {
		line += ". The change: " + strings.Join(q.Change, "; ") + "."
	}
	return line
}

// IntentChange is one change of a revision to the spec: its line, which a
// confirmation's face shows, and the text the change replaces and the text
// it puts there, which the intent check reads. A text is empty where the
// change adds or removes the thing.
type IntentChange struct {
	What   string `json:"what"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// intentLines are changes' lines, the face's short form.
func intentLines(changes []IntentChange) []string {
	out := make([]string, len(changes))
	for i, c := range changes {
		out[i] = c.What
	}
	return out
}

// specDelta is what next changes in prev's spec, one change each: the
// outcome, the glossary (the entries removed before, the entries added
// after), the structure rules switched off with their reason, the stages
// (stageDelta), then the criteria sorted (criteriaDelta, and "<id>
// changed" for an id both hold with two definitions). A dropped stage and
// a removed criterion carry the reason why holds for it ("stage <id>",
// "criterion <id>"), when it holds one. None when the spec is the same.
func specDelta(prev, next plans.Plan, why map[string]string) []IntentChange {
	a, b := cmp.Or(prev.Spec, &plans.Spec{}), cmp.Or(next.Spec, &plans.Spec{})
	var lines []IntentChange
	if a.Outcome != b.Outcome {
		lines = append(lines, IntentChange{What: plans.OutcomeChanged, Before: a.Outcome, After: b.Outcome})
	}
	if !slices.Equal(a.Glossary, b.Glossary) {
		gone := slices.DeleteFunc(slices.Clone(a.Glossary), func(g string) bool { return slices.Contains(b.Glossary, g) })
		came := slices.DeleteFunc(slices.Clone(b.Glossary), func(g string) bool { return slices.Contains(a.Glossary, g) })
		lines = append(lines, IntentChange{What: "the glossary changed", Before: strings.Join(gone, "\n"), After: strings.Join(came, "\n")})
	}
	if !slices.Equal(a.RulesOff, b.RulesOff) || a.RulesOffReason != b.RulesOffReason {
		lines = append(lines, IntentChange{What: "the structure rules it switches off changed", Before: rulesOffText(a), After: rulesOffText(b)})
	}
	lines = append(lines, stageDelta(prev.Stages, next.Stages, why)...)
	criteria := criteriaDelta(prev, next)
	for i, c := range criteria {
		if id, ok := strings.CutSuffix(c.What, " removed"); ok && why[draftCriterion+" "+id] != "" {
			criteria[i].What += ": " + why[draftCriterion+" "+id]
		}
	}
	held := map[string]plans.PlanCriterion{}
	for _, c := range prev.Criteria {
		held[c.ID] = c
	}
	for _, c := range next.Criteria {
		if was, ok := held[c.ID]; ok && !plans.SameDefinition(was, c) {
			criteria = append(criteria, IntentChange{What: c.ID + " changed", Before: PromiseOf(was), After: PromiseOf(c)})
		}
	}
	slices.SortFunc(criteria, func(a, b IntentChange) int { return cmp.Compare(a.What, b.What) })
	return append(lines, criteria...)
}

// rulesOffText is the structure rules s switches off with their reason.
func rulesOffText(s *plans.Spec) string {
	return strings.TrimSpace(strings.Join(s.RulesOff, ", ") + " " + s.RulesOffReason)
}

// stageText is stage s as the intent check reads it: its title, its summary
// and the stages it runs after.
func stageText(s plans.Stage) string {
	text := s.Title
	if s.Summary != "" {
		text += ": " + s.Summary
	}
	if len(s.After) > 0 {
		text += " (after " + strings.Join(s.After, ", ") + ")"
	}
	return text
}

// stageDelta is what next does to the stages prev holds, one change each:
// "stage <id> added", "stage <id> dropped" with its reason in why, "stage
// <id> changed" for a new title, summary or after, and "stages reordered:
// <ids>" when the stages both hold run in another order, in next's order.
func stageDelta(prev, next []plans.Stage, why map[string]string) []IntentChange {
	held := map[string]plans.Stage{}
	for _, s := range prev {
		held[s.ID] = s
	}
	kept := map[string]bool{}
	var lines []IntentChange
	var order, was []string
	for _, s := range next {
		old, ok := held[s.ID]
		switch {
		case !ok:
			lines = append(lines, IntentChange{What: "stage " + s.ID + " added", After: stageText(s)})
			continue
		case old.Title != s.Title || old.Summary != s.Summary || !slices.Equal(old.After, s.After):
			lines = append(lines, IntentChange{What: "stage " + s.ID + " changed", Before: stageText(old), After: stageText(s)})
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
			lines = append(lines, IntentChange{What: line, Before: stageText(s)})
		}
	}
	if !slices.Equal(order, was) {
		lines = append(lines, IntentChange{What: "stages reordered: " + strings.Join(order, ", "), Before: strings.Join(was, ", "), After: strings.Join(order, ", ")})
	}
	return lines
}

// IntentInput is the state the intent check reads: the human's words, what
// the revision changed with the text before and after, which the check
// judges, and the outcome and the stages' titles that place the change.
type IntentInput struct {
	Intent  []string       `json:"intent"`
	Change  []IntentChange `json:"change"`
	SpecNow IntentSpec     `json:"spec_now"`
}

// IntentSpec is the part of a revision's spec the intent check reads to
// place a change: the outcome and the stages' ids and titles.
type IntentSpec struct {
	Outcome string        `json:"outcome"`
	Stages  []IntentStage `json:"stages,omitempty"`
}

// IntentStage is one stage of the spec: its id and title.
type IntentStage struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// intentInput is the intent check's state of plan p with its intent and
// the change.
func intentInput(intent []plans.IntentEntry, p plans.Plan, change []IntentChange) IntentInput {
	in := IntentInput{Change: change}
	for _, e := range intent {
		in.Intent = append(in.Intent, e.Text)
	}
	if p.Spec != nil {
		in.SpecNow.Outcome = p.Spec.Outcome
	}
	for _, s := range p.Stages {
		in.SpecNow.Stages = append(in.SpecNow.Stages, IntentStage{ID: s.ID, Title: s.Title})
	}
	return in
}

// intentChoices are the intent check's labels with what each means of
// the change, read from the description of the answer's label, which the
// review model reads below the bound: one source for both models.
var intentChoices = func() []gateway.Choice {
	f, _ := reflect.TypeFor[answers.IntentAnswer]().FieldByName("Label")
	var out []gateway.Choice
	for part := range strings.SplitSeq(f.Tag.Get("desc"), "; ") {
		name, means, _ := strings.Cut(part, ": ")
		out = append(out, gateway.Choice{Name: name, Means: means})
	}
	return out
}()

// IntentChecked is a revision's intent check: its label, who answered and
// the line that says so, or why no label came; the change it judged, and
// Base, the revision the change is against (intentBase), 0 for none.
type IntentChecked struct {
	Label, By, Grounds, Failed string
	Change                     []string
	Base                       int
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
// (intentBase), or is the first: due tells whether it is, and c holds the
// change's lines and its base. It runs once a revision, when the revision
// is first requested: its row read back on any later call, and a revision
// whose questions were stored before it ran has none. The human's words
// the plan holds join the intent first (gatherIntent); a plan with none
// has nothing to compare and is not checked.
func (r *planning) checkIntent(ctx context.Context, t kernel.Task, n int, p plans.Plan) (c IntentChecked, due bool, err error) {
	prev, base, err := r.intentBase(ctx, t.ID, n)
	if err != nil {
		return IntentChecked{}, false, err
	}
	why, err := r.dropReasons(ctx, t.ID)
	if err != nil {
		return IntentChecked{}, false, err
	}
	delta := specDelta(prev, p, why)
	change := intentLines(delta)
	if len(change) == 0 {
		return IntentChecked{}, false, nil
	}
	if c, ok, err := r.intentChecked(ctx, t.ID, n); err != nil || ok {
		c.Change, c.Base = change, base
		return c, ok, err
	}
	if asked, err := r.store.PlanQuestions(ctx, t.ID, n); err != nil || len(asked) > 0 {
		return IntentChecked{}, false, err
	}
	intent, err := r.gatherIntent(ctx, t)
	if err != nil || len(intent) == 0 {
		return IntentChecked{}, false, err
	}
	if c, err = r.IntentLabel(ctx, t, intentInput(intent, p, delta)); err != nil {
		return IntentChecked{}, false, err
	}
	c.Change, c.Base = change, base
	detail := map[string]any{"revision": n}
	if c.Failed != "" {
		detail["failed"] = c.Failed
	} else {
		detail["label"], detail["by"], detail["grounds"] = c.Label, c.By, c.Grounds
	}
	err = r.timeline.RecordFactRow(ctx, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventIntentChecked,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: detail, IdentityKey: kernel.IdentityKey(kernel.EventIntentChecked, t.ID, strconv.Itoa(n))})
	return c, true, err
}

// intentBase is the newest revision of plan id before n that the intent
// check let stand, and its number: one with no question that asks to keep
// its change (AsksIntent), or whose question a human answered so as to
// keep it (Keep the change, Confirm the plan). A revision whose change a
// human undid, answered in words, asked changes to or left open is passed
// over, so the next revision is compared with the spec before that
// change. An empty plan and 0 when none is.
func (r *planning) intentBase(ctx context.Context, id string, n int) (plans.Plan, int, error) {
	for m := n - 1; m >= 1; m-- {
		qs, err := r.store.PlanQuestions(ctx, id, m)
		if err != nil {
			return plans.Plan{}, 0, err
		}
		if i := slices.IndexFunc(qs, plans.PlanQuestion.AsksIntent); i >= 0 && !qs[i].AsFiled() {
			continue
		}
		p, _, err := r.planAt(ctx, id, m)
		if err != nil || p == nil {
			return plans.Plan{}, 0, err
		}
		return *p, m, nil
	}
	return plans.Plan{}, 0, nil
}

// undoneTo is the revision plan id's draft goes back to, and its plan,
// when a human undid the change of n, its newest revision: the revision
// intentBase names. 0 when no human undid it, or no revision stands
// before it.
func (r *planning) undoneTo(ctx context.Context, id string, n int) (int, *plans.Plan, error) {
	qs, err := r.store.PlanQuestions(ctx, id, n)
	if err != nil || !slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionIntent && q.Answer == plans.IntentUndo }) {
		return 0, nil, err
	}
	p, m, err := r.intentBase(ctx, id, n)
	if err != nil || m == 0 {
		return 0, nil, err
	}
	return m, &p, nil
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
		if err := AddIntent(ctx, r.store, t, plans.IntentEntry{Kind: plans.IntentRequest, Author: t.Author, Text: t.Objective, Ref: "issue"}); err != nil {
			return nil, err
		}
	}
	return r.store.PlanIntent(ctx, t.ID)
}

// offerChecks bounds the checks of offered answers that run at once.
const offerChecks = 4

// answerChange is the change the intent check judges of an answer to the
// planner's question q: the plan follows choice number choice of q with its
// line of what it changes, or for 0 the project agent's own words, answer,
// beside every offered answer with its line and its label, so a word that
// points at an offer is read with what the offer changes.
func answerChange(q plans.PlanQuestion, choice int, answer string) []IntentChange {
	line := func(i int) string {
		if i < len(q.Changes) {
			return strings.TrimSpace(q.Changes[i])
		}
		return ""
	}
	if choice > 0 {
		return []IntentChange{{What: "the plan follows this answer to the planner's question \u201c" + q.Text + "\u201d",
			After: strings.TrimSpace(answer + "\n" + line(choice-1))}}
	}
	what := "the plan follows this answer, in the project agent's own words, to the planner's question \u201c" + q.Text + "\u201d"
	var offers []string
	for i, c := range q.Choices {
		says := cases.EndSentence(line(i))
		if label, checked := q.OfferLabel(i + 1); checked {
			says = strings.TrimSpace(says + " This " + plans.OfferWords(label) + ".")
		}
		offer := fmt.Sprintf("%d. \u201c%s\u201d", i+1, c)
		if says != "" {
			offer += " (" + says + ")"
		}
		offers = append(offers, offer)
	}
	if len(offers) > 0 {
		what += ", which offered: " + strings.Join(offers, "; ")
	}
	return []IntentChange{{What: what, After: answer}}
}

// labelOffers gives each choice of qs, questions of plan t's revision p, the
// intent check's label of a plan that follows it, "" where the check gave
// none or failed: such a choice is a human's, as a change is, and the
// question reaches its card whatever the models do. A plan whose intent
// holds no words has nothing to compare, and its choices get no label.
func (r *planning) labelOffers(ctx context.Context, t kernel.Task, p plans.Plan, qs []plans.PlanQuestion) error {
	intent, err := r.gatherIntent(ctx, t)
	if err != nil || len(intent) == 0 {
		return err
	}
	var g errgroup.Group
	g.SetLimit(offerChecks)
	for i, q := range qs {
		labels := make([]string, len(q.Choices))
		qs[i].OfferLabels = labels
		for j, choice := range q.Choices {
			g.Go(func() error {
				c, err := r.IntentLabel(ctx, t, intentInput(intent, p, answerChange(q, j+1, choice)))
				if err != nil {
					log.Printf("plan %s: the check of choice %d of question %d, which stays a human's: %v", t.ID, j+1, i+1, err)
				}
				labels[j] = c.Label
				return nil
			})
		}
	}
	_ = g.Wait()
	// a request that ends asks again, with its checks
	return ctx.Err()
}

// AnswerLabel is the intent check's label of the project agent's answer to
// question q of plan taskID's revision, q's choice number choice or for 0
// its own words, "" when the check gave none. judged is false for a plan
// whose intent holds no words to compare with.
func (r *planning) AnswerLabel(ctx context.Context, taskID string, revision int, q plans.PlanQuestion, choice int, answer string) (label string, judged bool, err error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return "", false, err
	}
	intent, err := r.gatherIntent(ctx, t)
	if err != nil || len(intent) == 0 {
		return "", false, err
	}
	p, _, err := r.planAt(ctx, taskID, revision)
	if err != nil {
		return "", false, err
	}
	if p == nil {
		return "", false, fmt.Errorf("plan %s has no revision %d", taskID, revision)
	}
	c, err := r.IntentLabel(ctx, t, intentInput(intent, *p, answerChange(q, choice, answer)))
	return c.Label, err == nil, err
}

// OpenPlanReads are the reads of a plan's open questions.
type OpenPlanReads interface {
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
	PlanQuestions(ctx context.Context, id string, revision int) ([]plans.PlanQuestion, error)
	OpenCasesOf(ctx context.Context, taskID string) ([]cases.Case, error)
}

// PlannerQuestionsOpen are the numbers of the planner's questions of plan
// id's newest revision that wait for an answer, and the revision: those with
// no answer whose case is live. A request for changes ends their cases, and
// the questions wait no more.
func PlannerQuestionsOpen(ctx context.Context, reads OpenPlanReads, id string) (revision int, open []int, err error) {
	rev, ok, err := reads.PlanRevision(ctx, id, 0)
	if err != nil || !ok {
		return 0, nil, err
	}
	qs, err := reads.PlanQuestions(ctx, id, rev.Revision)
	if err != nil {
		return 0, nil, err
	}
	live, err := reads.OpenCasesOf(ctx, id)
	if err != nil {
		return 0, nil, err
	}
	for i, q := range qs {
		if q.OfPlanner() && !q.Answered() && slices.ContainsFunc(live, func(c cases.Case) bool {
			return c.Kind == casekinds.CasePlanQuestion && cardfaces.FactInt(c, "revision") == rev.Revision && cardfaces.FactInt(c, "index") == i+1
		}) {
			open = append(open, i+1)
		}
	}
	return rev.Revision, open, nil
}

// intentQuestion is the intent question of plan t on check c: whether the
// plan keeps a change the check did not find inside what was asked. Undo
// is offered where a revision stands before the change to go back to.
func intentQuestion(t kernel.Task, c IntentChecked) plans.PlanQuestion {
	plan := "this plan"
	if name := planName(t); name != "" {
		plan = "plan \u201c" + name + "\u201d"
	}
	text := "The change to " + plan + " " + c.Label + " what was asked. Keep the change?"
	grounds := c.Grounds
	if c.Failed != "" {
		text = "The check of the change to " + plan + " against what was asked gave no answer. Keep the change?"
		grounds = c.Failed
	}
	q := plans.PlanQuestion{Text: text, Kind: plans.QuestionIntent, Intent: c.Label, Change: c.Change, Grounds: grounds,
		Choices: []string{plans.IntentKeep}, Recommended: plans.IntentKeep, Changes: []string{"The change stays."}}
	if c.Base > 0 {
		q.Choices = append(q.Choices, plans.IntentUndo)
		q.Changes = append(q.Changes, fmt.Sprintf("The draft goes back to revision %d.", c.Base))
	}
	return q
}

// askIntent appends the intent question to revision n of plan t when check
// c did not find it inside what was asked and the revision asks no
// confirmation, which carries the change in its place (AskConfirmation),
// with its question_asked row, which carries the intent and the change for
// its face. A retry finds the question stored and writes the row its
// identity keeps single.
func (r *planning) askIntent(ctx context.Context, t kernel.Task, n int, c IntentChecked) error {
	if c.Label == policy.IntentInside {
		return nil
	}
	asked, err := r.store.PlanQuestions(ctx, t.ID, n)
	if err != nil || slices.ContainsFunc(asked, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionConfirmation }) {
		return err
	}
	q := intentQuestion(t, c)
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

// intentLine is the line a confirmation's face carries of its revision's
// intent check of label on change: insideLine, or the change it asks to
// keep, cut at a word to fit a story's line; "" for a revision the check
// did not judge.
func intentLine(label string, change []string) string {
	const keep = " Confirm the plan keeps it."
	switch {
	case label == policy.IntentInside:
		return insideLine
	case len(change) == 0:
		return ""
	}
	head := "The change " + label + " what was asked: "
	if label == "" {
		head = "The check of the change against what was asked gave no answer: "
	}
	return textutil.WordCut(head+strings.Join(change, "; ")+".", cardfaces.StoryMax-len(keep)) + keep
}

// inside tells whether the intent check found revision of plan id inside
// what was asked.
func (r *planning) inside(ctx context.Context, id string, revision int) (bool, error) {
	c, ok, err := r.intentChecked(ctx, id, revision)
	return ok && c.Label == policy.IntentInside, err
}
