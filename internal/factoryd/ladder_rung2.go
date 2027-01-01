package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// RungTwoStatement is what the factory agent's wake receives for case id:
// the case's statement for rung 2, built by code, with each extra promise
// the ask offers to drop by its number and facts unless the case's
// judgment account names them (monitor.JudgedFacts), and a plan case's with
// what the round that wrote its revision cost, as rounds reads it (the
// planning part's store, PlanRound).
func (r *ladder) RungTwoStatement(ctx context.Context, id int64, rounds interface {
	PlanRound(ctx context.Context, id string, revision int) (cardfaces.PlanRound, error)
}) (text string, err error) {
	defer func() { err = r.scrubbed(err) }()
	c, err := r.store.CaseByID(ctx, id)
	if err != nil {
		return "", err
	}
	t, _, err := r.Task(ctx, c.TaskID)
	if err != nil {
		return "", err
	}
	head, _ := c.Facts["head"].(string)
	model, _ := c.Facts["model"].(string)
	f, err := r.tripFacts(ctx, t, head, model)
	if err != nil {
		return "", err
	}
	r.atCaseOf(ctx, &f, t, c)
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return "", err
	}
	steps = slices.DeleteFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 2 && s.Outcome == cases.StepInProgress })
	d, derr := r.CardDigest(ctx, t.ID)
	var choices []cases.QuestionChoice
	if answersByChoices(c) {
		choices = []cases.QuestionChoice{}
		if ask, _ := r.CaseAsk(ctx, c); !alertCard(t) {
			choices = append(choices, cases.AskOffers(ask.Detail)...)
		}
	}
	text = r.statementOf(c, f, cardfaces.DigestText(r.Scrub, d, derr), steps, 2, choices)
	if alertCard(t) && answersByChoices(c) {
		own, err := r.alertStatement(ctx, t, c)
		if err != nil {
			return "", err
		}
		text += "\n" + own
	}
	if judged, _ := c.Facts["judgment"].(string); len(f.Holdouts) > 0 && judged == "" {
		plan := t.ID
		if kernel.IsPlanCard(t) {
			plan = t.Parent
		}
		proofs, err := r.store.PlanProofs(ctx, plan)
		if err != nil {
			return "", err
		}
		lines := []string{"The ask's extra promises, which `" + cases.ActDropPromise + "` drops for good by the numbers its `holdouts` lists:"}
		for _, pp := range proofs {
			if pp.Origin == gateresults.ProofOriginHoldout && slices.Contains(f.Holdouts, pp.Idx) {
				lines = append(lines, cardfaces.HoldoutFactOf(pp).Line())
			}
		}
		text += r.scrub(strings.Join(lines, "\n")) + "\n"
	}
	if planAsk(c) {
		revision, _ := sessionfacts.ToInt(c.Facts["revision"])
		off, err := RevisionTakesOffMain(ctx, r.store, t.ID, revision)
		if err != nil {
			return "", err
		}
		proofs, err := r.store.PlanProofs(ctx, t.ID)
		if err != nil {
			return "", err
		}
		round, err := rounds.PlanRound(ctx, t.ID, revision)
		if err != nil {
			return "", err
		}
		asked, err := r.revisionAsk(ctx, t, revision)
		if err != nil {
			return "", err
		}
		_, waits, err := PlannerQuestionsOpen(ctx, r.store, t.ID)
		if err != nil {
			return "", err
		}
		text += r.scrub(asked+planOffer(c, f.Autonomy, off, OpenHoldouts(proofs, revision), round, waits)) + "\n"
		open, err := r.store.OpenCasesOf(ctx, t.ID)
		if err != nil {
			return "", err
		}
		text += r.scrub(otherQuestions(c, open, f.Autonomy, off, waits))
	}
	return text, nil
}

// revisionAsk is the line of rung 2's statement on a case of revision n
// of plan p that names the request the revision answers: who asked, when,
// and their words, as the replan's record names them (lastAsk); "" for a
// revision no pending replan asked for, and for a cut's or a stage's.
func (r *ladder) revisionAsk(ctx context.Context, p kernel.Task, n int) (string, error) {
	step, pending, err := r.pendingReplan(ctx, p)
	if err != nil || !pending || step.Origin != kernel.ReplanPerson || step.Revision >= n {
		return "", err
	}
	by, said, at, err := r.lastAsk(ctx, p, step)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Revision %d answers %s's request of %s UTC: \u201c%s\u201d\n", n, cases.DeciderWords(by), at.UTC().Format(kernel.LayoutStamp),
		textutil.WordCut(strings.Join(strings.Fields(said), " "), intentShown)), nil
}

// otherQuestions are the lines of rung 2's statement on plan case c for
// the other questions of its revision that wait at the rungs among open,
// the card's live cases, in their order, where the agent answers a plan:
// each with its question and what its answers do (planOffer), since the
// revision's questions are one judgment, which one answer call takes. One
// the agent may not answer is handed up in its own wake. waits are the
// planner's open questions (PlannerQuestionsOpen).
func otherQuestions(c cases.Case, open []cases.Case, autonomy string, takesOffMain bool, waits []int) string {
	revision := cardfaces.FactInt(c, "revision")
	open = slices.DeleteFunc(slices.Clone(open), func(k cases.Case) bool {
		return k.ID == c.ID || !planAsk(k) || cardfaces.NoneInside(k) || k.Status != cases.CaseOpen || cardfaces.FactInt(k, "revision") != revision
	})
	if len(open) == 0 || plans.PlanAnswerRefusal(2, autonomy, false, false, false, true) != "" {
		return ""
	}
	const later = " It climbs to its own wake once this turn ends, where `hand_up` hands it up."
	slices.SortFunc(open, func(a, b cases.Case) int { return cardfaces.FactInt(a, "index") - cardfaces.FactInt(b, "index") })
	text := fmt.Sprintf("Revision %d asks %s, one judgment with this one: answer every question you decide in one answer call, each in answers.\n",
		revision, textutil.Plural(len(open), "more question", "more questions"))
	for _, k := range open {
		text += fmt.Sprintf("Question %d: %s\n", cardfaces.FactInt(k, "index"), k.Problem) +
			strings.ReplaceAll(planOffer(k, autonomy, takesOffMain, nil, cardfaces.PlanRound{}, waits), plans.AgentStep(true), later) + "\n"
	}
	return text
}

// BoardText is the project's board digest as the factory agent's wake
// reads it, masked.
func (r *ladder) BoardText(ctx context.Context, repository string) (string, error) {
	d, err := r.BoardDigest(ctx, repository)
	if err != nil {
		return "", r.scrubbed(err)
	}
	return r.scrub(d.Render()), nil
}

// scrubbed is err with its text masked, nil for nil.
func (r *ladder) scrubbed(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(r.scrub(err.Error()))
}

// RungTwoRecommendation is what rung 2 recommends to the human: an action
// with its arguments, or on a plan's case the plan's answer (a choice of
// its question, confirm or revise), and the words that ground it.
type RungTwoRecommendation struct {
	Action, Grounds string
	Args            map[string]any
	// Reason is why a hand-up at full auto reaches a human, one of
	// HandUpReasons; "" for none
	Reason string
	// Unjudged marks the hand-up of a turn that gave no judgment: the
	// model provider refused it, or it ended with the case unanswered
	Unjudged bool
}

// The reasons a hand-up at full auto names for a case whose decision is
// rung 2's: the human's words and the project's documents do not say what
// is wanted, it needs more money than the policy lets the factory grant,
// or it needs a secret or an access the factory lacks.
const (
	HandUpIntent     = "intent"
	HandUpMoney      = "money"
	HandUpCredential = "credential"
)

// HandUpReasons are the reasons a hand-up at full auto names.
var HandUpReasons = []string{HandUpIntent, HandUpMoney, HandUpCredential}

// handUpReasonWords say each reason as the human's card reads it.
var handUpReasonWords = map[string]string{ // #nosec G101 -- the words of a hand-up's reason, no credential
	HandUpIntent:     "the human's words and the project's documents do not say what is wanted",
	HandUpMoney:      "it needs more money than the policy lets the factory grant",
	HandUpCredential: "it needs a secret or an access the factory lacks",
}

// handUpRefusal is why rung 2 may not hand case c of card t up with rec on
// facts f, "" when it may. Below full auto it always may, and so may a
// turn that gave no judgment (rec.Unjudged). At full auto a case code
// makes the human's passes: one rung 2 only analyses (humanOnly), one that
// offers rung 2 no answer of its own, and a recommendation of an action
// code keeps from rung 2 and leaves the human. Any other hand-up
// recommends no answer rung 2 gives itself and names a reason of
// HandUpReasons, whose value alone code reads.
func (r *ladder) handUpRefusal(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts, rec RungTwoRecommendation) (string, error) {
	if f.Autonomy != policy.AutonomyFullAuto || rec.Unjudged {
		return "", nil
	}
	if human, _ := humanOnly(c, f); human || alertHandUp(t, c) {
		return "", nil
	}
	a, err := r.rungTwoAnswers(ctx, t, c, f)
	switch {
	case err != nil || len(a.says) == 0:
		return "", err
	case rec.Action != "" && slices.Contains(a.takes, rec.Action):
		return fmt.Sprintf("`%s` is yours to take at full auto: end the case with `answer` and that action", rec.Action), nil
	case rec.Action != "" && slices.Contains(a.humans, rec.Action), slices.Contains(HandUpReasons, rec.Reason):
		return "", nil
	}
	return fmt.Sprintf("At full auto this decision is yours: end the case with `answer` and one of %s, or name the hand-up's `reason`",
		textutil.AndList(a.says)), nil
}

// HandUpReasonMeanings says when a hand-up names each of HandUpReasons:
// the description of hand_up's `reason` at full auto.
func HandUpReasonMeanings() string {
	reasons := make([]string, len(HandUpReasons))
	for i, k := range HandUpReasons {
		reasons[i] = "`" + k + "` when " + handUpReasonWords[k]
	}
	return strings.Join(reasons, "; ")
}

// caseAnswers are the answers that decide a case: says each as a refusal
// names it, takes those of them rung 2 gives itself that a hand-up may not
// recommend, humans the actions code keeps from rung 2 that the human
// takes on it.
type caseAnswers struct{ says, takes, humans []string }

// rungTwoAnswers are the answers that decide case c on facts f for rung 2:
// a plan question's choices and a confirmation's decisions that
// PlanAnswerRefusal lets it give, a choice past what was asked the human's
// (cardfaces.SplitOffers), the choices of a case they answer, else
// the actions on offer to it but a note, and those the human alone takes.
func (r *ladder) rungTwoAnswers(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts) (caseAnswers, error) {
	var a caseAnswers
	if planAsk(c) && (c.Kind == casekinds.CasePlanConfirmation || cardfaces.IntentCase(c)) {
		// no answer to it is rung 2's while the planner's own questions wait
		if _, open, err := PlannerQuestionsOpen(ctx, r.store, t.ID); err != nil || len(open) > 0 {
			return a, err
		}
	}
	switch {
	case c.Kind == casekinds.CasePlanQuestion:
		if plans.PlanAnswerRefusal(2, f.Autonomy, false, false, cardfaces.OutcomeCase(c), true) == "" {
			a.takes, a.humans = cardfaces.SplitOffers(c)
			a.says = append(quoted(a.takes), "your own words")
		}
	case c.Kind == casekinds.CasePlanConfirmation:
		off, err := RevisionTakesOffMain(ctx, r.store, t.ID, cardfaces.FactInt(c, "revision"))
		if err != nil {
			return a, err
		}
		for _, d := range []string{plans.DecisionConfirm, DecisionRevise} {
			if plans.PlanAnswerRefusal(2, f.Autonomy, d == plans.DecisionConfirm, off, cardfaces.OutcomeCase(c), true) == "" {
				a.takes = append(a.takes, d)
			}
		}
		a.says = quoted(a.takes)
	case answersByChoices(c):
		takes, humans, err := r.choicesOn(ctx, t, c)
		if err != nil {
			return a, err
		}
		for _, o := range takes {
			a.says = append(a.says, "`"+o.Value+"`")
		}
		for _, o := range humans {
			a.humans = append(a.humans, o.Value)
		}
		if r.rungTwoChoiceRefusal(ctx, t, c, cases.ActClose, false) != "" {
			a.humans = append(a.humans, cases.ActClose)
		}
	default:
		a.takes = slices.DeleteFunc(rungTwoOffers(c, f), func(n string) bool { return n == cases.ActNote })
		a.says = quoted(a.takes)
		f.AtCase(c)
		for _, act := range cases.Actions {
			if act.Rungs[3] && act.OfferRefusal(f.ForRung(2), 2) != "" && act.OfferRefusal(f.ForRung(3), 3) == "" {
				a.humans = append(a.humans, act.Name)
			}
		}
	}
	return a, nil
}

// quoted are names, each in backticks.
func quoted(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = "`" + n + "`"
	}
	return out
}

// HandUpRung2 ends rung 2's step on a case of card taskID handed up, with
// found as its finding, the recommendation as its decision and grounds and
// the turn's reads, and climbs: the human is asked once, with the
// recommendation, which the face preselects as an action; a plan answer
// is its decision alone. A case at the human that rung 2 was asked on
// again (JudgeAgain) climbs the same way, to a new face. The case is
// caseID, or with 0 the card's live case rung 2 holds. It answers the case
// it handed up, 0 when rung 2 holds no case of the card, and the ask stays
// as it was. A case of another card is refused with the card's open cases.
func (r *ladder) HandUpRung2(ctx context.Context, taskID string, caseID int64, found string, rec RungTwoRecommendation, reads []cases.CaseRead) (handled int64, err error) {
	var c cases.Case
	var own cases.CaseStep
	open, err := r.store.OpenCasesOf(ctx, taskID)
	if err != nil {
		return 0, err
	}
	if caseID != 0 {
		if c, err = r.store.CaseByID(ctx, caseID); err != nil {
			return 0, err
		}
		if c.TaskID != taskID {
			ids := make([]string, len(open))
			for i, k := range open {
				ids[i] = strconv.FormatInt(k.ID, 10)
			}
			return 0, agentRefused(fmt.Sprintf("`case_id` %d is no ask of this card. Its open asks, by `case_id`: %s.", caseID, cmp.Or(textutil.AndList(ids), "none")))
		}
		steps, err := r.store.CaseSteps(ctx, c.ID)
		if err != nil {
			return 0, err
		}
		own, _ = InProgress(steps, 2)
	} else {
		for _, k := range open {
			steps, err := r.store.CaseSteps(ctx, k.ID)
			if err != nil {
				return 0, err
			}
			if step, ok := InProgress(steps, 2); ok {
				c, own = k, step
				break
			}
		}
	}
	if own.ID == 0 || c.Status != cases.CaseOpen && c.Status != cases.CaseAtHuman {
		return 0, nil
	}
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return 0, err
	}
	if rec.Action != "" {
		if rec.Action, err = r.rungTwoRecommends(ctx, t, c, rec.Action); err != nil {
			return 0, err
		}
	}
	if !rec.Unjudged {
		f, err := r.FactsAtCase(ctx, t, c)
		if err != nil {
			return 0, err
		}
		why, err := r.handUpRefusal(ctx, t, c, f, rec)
		if err != nil {
			return 0, err
		}
		if why != "" {
			return 0, agentRefused(why)
		}
	}
	var did []cases.CaseAction
	if rec.Action != "" && !planAsk(c) {
		did = []cases.CaseAction{{Action: rec.Action, Args: r.scrubArgs(rec.Args), Result: resultRecommended}}
	}
	found = textutil.Truncate(r.scrub(found), 1200)
	grounds := textutil.Truncate(r.scrub(strings.TrimSpace(rec.Grounds)), 1200)
	lock, _ := r.caseLocks.LoadOrStore(c.ID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	err = r.store.EndCaseStep(ctx, cases.CaseStep{ID: own.ID, Outcome: cases.StepHandedUp, Found: found, Did: did, Decision: rec.Action, Grounds: grounds, Reason: rec.Reason, Read: kernel.NonNil(reads)})
	lock.(*sync.Mutex).Unlock()
	if errors.Is(err, kernel.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	head, _ := c.Facts["head"].(string)
	model, _ := c.Facts["model"].(string)
	f, err := r.tripFacts(ctx, t, head, model)
	if err != nil {
		return c.ID, err
	}
	r.atCaseOf(ctx, &f, t, c)
	_, err = r.Climb(ctx, t, c, f, 2, found)
	return c.ID, err
}

// rungTwoRecommends refuses rung 2's recommendation rec on case c of card
// t unless the human can take it there: a plan's question one of its
// choices, any answer where it offers none, its confirmation confirm or
// revise, a human card's case close or one of its question's choices, by
// value or by label, any answer where it offers none, every other case an action the
// human may take. It answers the recommendation as the case takes it: a
// choice's value.
func (r *ladder) rungTwoRecommends(ctx context.Context, t kernel.Task, c cases.Case, rec string) (string, error) {
	if cases.ChoiceKind(c.Kind) {
		takes, humans, err := r.choicesOn(ctx, t, c)
		if err != nil {
			return "", err
		}
		offers := slices.Concat(takes, humans)
		if len(offers) == 0 || rec == cases.ActClose {
			return rec, nil // a human may end any human card
		}
		if i := slices.IndexFunc(offers, func(o cases.QuestionChoice) bool { return o.Value == rec || strings.EqualFold(o.Label, rec) }); i >= 0 {
			return offers[i].Value, nil
		}
		values := make([]string, len(offers))
		for i, o := range offers {
			values[i] = o.Value
		}
		return "", ErrActRefused(fmt.Sprintf("%q is no choice of card %s: recommend one of %s", rec, AgentName(t), textutil.AndList(values)))
	}
	switch c.Kind {
	case casekinds.CasePlanConfirmation:
		if rec != plans.DecisionConfirm && rec != DecisionRevise {
			return "", ErrActRefused(fmt.Sprintf("%q is no decision of a plan's confirmation: recommend %s or %s", rec, plans.DecisionConfirm, DecisionRevise))
		}
		return rec, nil
	case casekinds.CasePlanQuestion:
		if choices := cardfaces.FactStrings(c, "choices"); len(choices) > 0 && !slices.Contains(choices, rec) {
			return "", ErrActRefused(fmt.Sprintf("%q is no choice of this plan question: recommend one of %s", rec, textutil.AndList(choices)))
		}
		return rec, nil
	}
	if a, ok := cases.ActionByName(rec); ok && a.Rungs[3] {
		return rec, nil
	}
	names := make([]string, 0, len(cases.Actions))
	for _, a := range cases.Actions {
		if a.Rungs[3] {
			names = append(names, a.Name)
		}
	}
	return "", ErrActRefused(fmt.Sprintf("%q is no action the human may take: recommend %s", rec, textutil.AndList(names)))
}

// RefusedRung2 hands up each of cases whose rung 2 turn the model provider
// refused with detail: its step in progress ends handed up, found "not
// judged: the model provider refused: <detail>", and the case climbs at
// once, as HandUpRung2 climbs it. A case rung 2 no longer holds is left as
// it is.
// A refusal a later call may pass, such as a rate limit or an unreachable
// provider, is no verdict: WaitOnProvider keeps the case on its rung.
func (r *ladder) RefusedRung2(ctx context.Context, cases []int64, detail string) error {
	var errs []error
	for _, id := range cases {
		c, err := r.store.CaseByID(ctx, id)
		if err == nil {
			_, err = r.HandUpRung2(ctx, c.TaskID, c.ID, markProviderRefused+": "+detail, RungTwoRecommendation{Unjudged: true}, nil)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("case %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// scrubArgs is args with every string value masked, nested ones included.
func (r *ladder) scrubArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = r.scrubValue(v)
	}
	return out
}

func (r *ladder) scrubValue(v any) any {
	switch x := v.(type) {
	case string:
		return r.scrub(x)
	case map[string]any:
		return r.scrubArgs(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = r.scrubValue(e)
		}
		return out
	}
	return v
}

// WaitOnProvider puts each of cases whose rung 2 turn the model provider
// refused or did not answer with detail on the provider's wait
// (WaitCaseStep): the step rung 2 holds stays in progress with no due, so
// neither the monitor's expiry nor its wake ends it, and the outage card's
// pass gives it back once a call on big answers again. A case rung 2 no
// longer holds is left as it is.
func (r *ladder) WaitOnProvider(ctx context.Context, cases []int64, detail string) error {
	var errs []error
	for _, id := range cases {
		steps, err := r.store.CaseSteps(ctx, id)
		if err == nil {
			if step, ok := InProgress(steps, 2); ok {
				err = r.store.WaitCaseStep(ctx, step.ID, textutil.Truncate(r.scrub(kernel.ProviderWaitMark+detail), 1200))
				if errors.Is(err, kernel.ErrNotFound) {
					err = nil
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("case %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// planOffer is the line of rung 2's statement on a plan case: what the
// agent may do with the answer tool, as PlanAnswerRefusal allows it, and
// where the revision's extra promises open wait, each of them with its
// claim, its inputs and what it expects: how the agent keeps or drops
// them where HoldoutRefusal lets it (HoldoutOffer), else that they wait
// for the human (HoldoutsWait). A question lists what each of its
// choices does, then once the cost of the planner run that wrote the
// revision; a confirmation says what a revise does, with that cost, and
// one the agent may give opens with the facts that make it the agent's. An
// ask of the factory's own waits for the planner's open questions, waits.
func planOffer(c cases.Case, autonomy string, takesOffMain bool, open []gateresults.PlanProof, round cardfaces.PlanRound, waits []int) string {
	revision, _ := sessionfacts.ToInt(c.Facts["revision"])
	index, _ := sessionfacts.ToInt(c.Facts["index"])
	at := fmt.Sprintf("revision %d, question %d", revision, index)
	var settle string
	switch {
	case len(open) > 0 && plans.HoldoutRefusal(2, autonomy, true) == "":
		settle = HoldoutOffer(revision, open) + "\n"
	case len(open) > 0:
		settle = HoldoutsWait(revision, open) + "\n"
	}
	cost := cardfaces.RoundCost(round)
	revise := " Requesting changes sends the plan back to the planner with your words."
	if cost != "" {
		revise = " Requesting changes sends the plan back to the planner with your words; " + cost + "."
	}
	if c.Kind == casekinds.CasePlanQuestion {
		choices, changes := cardfaces.FactStrings(c, "choices"), cardfaces.FactStrings(c, "changes")
		recommended, _ := c.Facts["recommended"].(string)
		effects := "What each answer does:\n"
		planner := cases.FactString(c, "kind") != plans.QuestionIntent
		if planner && len(choices) > 0 {
			effects = "What each answer does. Give an offered one by its number: put `choice` in the question's entry of `answers`.\n"
		}
		for i, ch := range choices {
			var change string
			if i < len(changes) {
				change = changes[i]
			}
			if planner {
				ch = fmt.Sprintf("%d. %s", i+1, ch)
			}
			effects += fmt.Sprintf("- %s: %s\n", ch, cardfaces.ChoiceEffect(change, cardfaces.OfferWithin(c, i), choices[i] == recommended))
		}
		effects += "- your own words: " + cardfaces.BackEffect(" with your words") + "\n"
		if cost != "" {
			effects += textutil.Capitalize(cost) + ".\n"
		}
		if why := plans.PlanAnswerRefusal(2, autonomy, false, false, cardfaces.OutcomeCase(c), true); why != "" {
			return settle + effects + why
		}
		if !planner && len(waits) > 0 {
			return settle + effects + plans.AfterQuestions(waits)
		}
		if len(cardfaces.FactStrings(c, "offer_labels")) > 0 {
			return settle + effects + fmt.Sprintf("You may answer this question with the answer tool (%s), with an answer that stays inside what was asked. Any other answer is the human's.", at)
		}
		return settle + effects + fmt.Sprintf("You may answer this question with the answer tool (%s).", at)
	}
	confirmWhy := plans.PlanAnswerRefusal(2, autonomy, true, takesOffMain, cardfaces.OutcomeCase(c), true)
	reviseWhy := plans.PlanAnswerRefusal(2, autonomy, false, false, cardfaces.OutcomeCase(c), true)
	yours := fmt.Sprintf("Revision %d's confirmation is yours: the project runs at full auto, and the revision takes nothing off main and keeps no change of the spec's outcome past what was asked.\n"+
		"To read a card's brief, call `plan` with its `key`. This works for a draft too.\n", revision)
	switch {
	case reviseWhy == "" && len(waits) > 0:
		return settle + plans.AfterQuestions(waits)
	case confirmWhy == "" && settle != "":
		return yours + settle + fmt.Sprintf("Once each is kept or dropped, you may confirm this plan with the answer tool (%s, decision confirm), or request changes (decision revise, with your words).", at) + revise
	case confirmWhy == "":
		return yours + fmt.Sprintf("You may confirm this plan with the answer tool (%s, decision confirm), or request changes (decision revise, with your words).", at) + revise
	case reviseWhy == "":
		return settle + confirmWhy + fmt.Sprintf(" You may request changes with the answer tool (%s, decision revise, with your words).", at) + revise
	}
	return settle + confirmWhy
}

// rungTwoOffers are the actions case c offers rung 2 on facts f, in the
// action table's order, as its statement lists them: none for a case its
// ask's choices answer, nor for one rung 2 may take no action on
// (rungRefusal).
func rungTwoOffers(c cases.Case, f cases.CaseFacts) []string {
	if answersByChoices(c) {
		return nil
	}
	f.AtCase(c)
	if rungRefusal(c, f, 2) != "" {
		return nil
	}
	var out []string
	for _, a := range Offered(f.ForRung(2), 2) {
		out = append(out, a.Name)
	}
	return out
}

// WakeAgain hands live case c, whose rung 2 step is in progress, to rung
// 2's wake once more when rung 2 has an action on offer that no wake of
// the step offered: the checks of its head settled, a hold ended. A wake
// that could not decide the case so is not its last before the step's
// due; each action wakes it once. Facts read in part, a case at the
// human, and a case its ask's choices answer, wake nothing. The retake
// pass runs it once a minute.
func (r *ladder) WakeAgain(ctx context.Context, c cases.Case) error {
	if c.Status != cases.CaseOpen || answersByChoices(c) {
		return nil
	}
	unlock, ok := r.TryLockCase(c.ID)
	if !ok {
		return nil // Act answers the case now
	}
	defer unlock()
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return err
	}
	own, ok := InProgress(steps, 2)
	if !ok {
		return nil
	}
	t, _, err := r.Task(ctx, c.TaskID)
	if err != nil || !slices.Contains(OpenStatuses, t.Status) && !OutlivesCard(c, t) {
		return err
	}
	f, err := r.FactsAtCase(ctx, t, c)
	if err != nil || !f.ReadWhole() {
		return err
	}
	climbs, err := r.store.TaskEventsOfKind(ctx, t.ID, kernel.EventCaseClimbed, 100)
	if err != nil {
		return err
	}
	offered := map[string]bool{}
	for _, e := range climbs {
		if id, _ := sessionfacts.ToInt(e.Detail["case_id"]); int64(id) != c.ID || e.At.Before(own.StartedAt) {
			continue
		}
		names, _ := e.Detail["offers"].([]any)
		for _, n := range names {
			if s, ok := n.(string); ok {
				offered[s] = true
			}
		}
	}
	if !slices.ContainsFunc(rungTwoOffers(c, f), func(a string) bool { return !offered[a] }) {
		return nil
	}
	r.recordClimb(ctx, t, c, f)
	return nil
}
