// Package plans holds the vocabulary of a plan: the plan and its cards,
// its criteria and questions, a card's dependencies and the waits on them,
// and the refusals of a plan's answers. It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package plans

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// Plan is the planner's answer: one fenced json block of its last message.
type Plan struct {
	Spec    *Spec  `json:"spec,omitempty"`
	Summary string `json:"summary"`
	// OrderWhy is why the first stage comes first, given once the plan has
	// more than one stage
	OrderWhy string `json:"order_why,omitempty"`
	// Stages are the plan's blocks of work in build order: those before
	// Stage are done, Stage runs, and those after it are ahead
	Stages []Stage `json:"stages,omitempty"`
	// Stage is factoryd's stamp: the stage this revision cuts cards for,
	// "" for a plan of one stage with no id
	Stage     string          `json:"stage,omitempty"`
	Criteria  []PlanCriterion `json:"criteria,omitempty"`
	Cards     []PlanCard      `json:"cards"`
	Questions []PlanQuestion  `json:"questions,omitempty"`
	// TakeOffMain are the keys of the merged cards whose work the revision
	// takes off main once it filed
	TakeOffMain []string `json:"take_off_main,omitempty"`
	// TakeOffReasons say, by key, what breaks if the card's work stays on
	// main; a revision as filed has one for every key of TakeOffMain
	TakeOffReasons map[string]string `json:"take_off_reasons,omitempty"`
	// NotDone is what of the ask the replan that wrote this revision
	// leaves undone, and why, in the planner's words; "" for none
	NotDone string `json:"not_done,omitempty"`
	// Replaced maps each criterion id an earlier revision held and this
	// one does not to the id of the criterion that replaced it, "" for
	// one retired: factoryd's stamp, so a merged card's citation of it
	// still reads (Current)
	Replaced map[string]string `json:"replaced,omitempty"`
}

// Current is the criterion of p a citation of id works on: id while p
// holds it, else the criterion that replaced it, through every later
// replacement. known is false for an id p never held; current is "" for
// one p retired.
func (p Plan) Current(id string) (current string, known bool) {
	for range len(p.Replaced) + 1 {
		if slices.ContainsFunc(p.Criteria, func(c PlanCriterion) bool { return c.ID == id }) {
			return id, true
		}
		next, ok := p.Replaced[id]
		if !ok || next == "" {
			return "", ok
		}
		id = next
	}
	return "", false
}

// Cites tells whether an acceptance item of card c works on criterion
// id of p (Current).
func (p Plan) Cites(c PlanCard, id string) bool {
	return id != "" && slices.ContainsFunc(c.Acceptance, func(it PlanItem) bool {
		current, _ := p.Current(it.Criterion)
		return current == id
	})
}

// Stage is one block of work of a plan: its own cards, its own
// integration card and its own gate, which runs every current criterion
// of the plan. A stage ahead is a title and a few sentences until its
// turn. After names the stages it builds on, each earlier in the plan.
type Stage struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Summary string   `json:"summary"`
	After   []string `json:"after,omitempty"`
}

// TakeOffReason is the reason the plan gives for taking key off main, ""
// when it gives none.
func (p Plan) TakeOffReason(key string) string {
	return strings.TrimSpace(p.TakeOffReasons[key])
}

// TakeOffLine is ref, a name for the card key, and the plan's reason for
// taking it off main after a colon when it gives one.
func (p Plan) TakeOffLine(ref, key string) string {
	if why := p.TakeOffReason(key); why != "" {
		return ref + ": " + why
	}
	return ref
}

// TakeOffLines are the plan's take-off-main entries, one per key in
// order, each as TakeOffLine gives it.
func (p Plan) TakeOffLines() []string {
	lines := make([]string, len(p.TakeOffMain))
	for i, k := range p.TakeOffMain {
		lines[i] = p.TakeOffLine(k, k)
	}
	return lines
}

// FilingOrder is p's cards in the order the plan files them, the order a
// card's place in its plan counts in.
func (p Plan) FilingOrder() []PlanCard { return PlanOrder(p, PlanEdges(p)) }

// Spec is the spec the planning session drafts (the spec-intake
// concept, piece 5): the outcome in a few sentences and a glossary that
// names each component once, the human's confirmation question carries
// it and the criteria beside it. Deploy is whether the work changes the
// manifests under deploy/, which one card then owns (deployOwner).
type Spec struct {
	Outcome  string   `json:"outcome"`
	Glossary []string `json:"glossary,omitempty"`
	Deploy   bool     `json:"deploy"`
	// RulesOff are the structure rules the plan breaks on purpose, or the
	// one entry all, and RulesOffReason why: the factory switches them off
	// before the plan's first card starts.
	RulesOff       []string `json:"rules_off"`
	RulesOffReason string   `json:"rules_off_reason,omitempty"`
}

// RulesAll is the entry of RulesOff that switches every structure rule
// off.
const RulesAll = "all"

// RulesOffLine names the rules of s for a human: their names, or all.
func (s Spec) RulesOffLine() string { return strings.Join(s.RulesOff, ", ") }

// PlanCriterion is one criterion of the spec, a piece of its proof (the
// spec-intake concept, piece 1), stated at the feature's surface: kind
// test names its claim, its inputs, the numbers it expects, its suite
// and its test's name; invariant names a suite, a package path whose
// tests stay green, and carries nothing else; judgement names the claim
// a model judges, in inputs what the artifact a test writes must show,
// and the pinned prompt; human names the claim only a person settles,
// with the evidence the approver will see. The kind names the fields it
// uses, the rest stay empty. Promise is the claim in plain words, which
// the board shows a human who did not read the plan.
type PlanCriterion struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Promise  string `json:"promise,omitempty"`
	Claim    string `json:"claim,omitempty"`
	Inputs   string `json:"inputs,omitempty"`
	Expected string `json:"expected,omitempty"`
	Suite    string `json:"suite,omitempty"`
	Name     string `json:"name,omitempty"`
	Prompt   string `json:"prompt,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	// Replaces names the id this criterion revises (piece 10): a changed
	// criterion files under a new id that carries the old one here, so the
	// revision record holds the pair and no id ever changes meaning.
	Replaces string `json:"replaces,omitempty"`
	// Stage is factoryd's stamp: the stage at whose turn the criterion came
	// in
	Stage string `json:"stage,omitempty"`
}

// SameDefinition tells whether a and b define one criterion: every field
// but the stage stamp.
func SameDefinition(a, b PlanCriterion) bool {
	a.Stage, b.Stage = "", ""
	return a == b
}

// PlanItem is one acceptance item of a card: the test it names and the
// criterion it works on, cited by id in the item itself, so which cards
// work on a criterion is the sum of their items' citations and no second
// list can drift out of step (the spec-intake concept, piece 2). The
// criterion is empty where none is cited: a foundation card's contracts.
type PlanItem = answers.Item

// PlanQuestion is an open point the spec leaves to a human, with the
// choices the planner offers; the store adds the human's answer, "" until
// it is given. Origin self_attack marks a question the planner's own
// attack on its draft found (piece 5); the catch ledger carries it as the
// self-attack's kind.
type PlanQuestion struct {
	Text    string   `json:"text"`
	Choices []string `json:"choices"`
	// Recommended is the choice the planner recommends, verbatim, and
	// Grounds its reason; the confirmation question holds neither.
	Recommended string `json:"recommended"`
	Grounds     string `json:"grounds"`
	// Changes says, one short line per choice in the choices' order, what
	// the choice changes in the plan: the choice's effect line on its face.
	// A question stored before the line was asked holds none.
	Changes []string `json:"changes,omitempty"`
	// OfferLabels are the intent check's labels of the choices, in their
	// order: whether a plan that follows the choice stays inside what was
	// asked, "" for a check that gave none. A question whose choices were
	// not checked holds none.
	OfferLabels []string `json:"offer_labels,omitempty"`
	// Kind marks the confirmation question (kind confirmation), whose
	// answer fixes the spec and the criteria, and the intent question (kind
	// intent), which asks a human whether a change past what was asked
	// stays; every other question's kind is question.
	Kind   string `json:"kind,omitempty"`
	Origin string `json:"origin,omitempty"`
	// Intent is the intent check's label of the revision on its intent
	// question and on its confirmation, "" for a check that gave none;
	// Change are the change lines of a question that asks to keep the
	// change (AsksIntent).
	Intent string   `json:"intent,omitempty"`
	Change []string `json:"change,omitempty"`
	// Decision is the confirmation's closed answer: confirm files the
	// revision, revise sends the planner back with the words as findings.
	// Every other question never holds one.
	Decision   string    `json:"-"`
	Answer     string    `json:"-"`
	AnsweredBy string    `json:"-"`
	AnsweredAt time.Time `json:"-"`
}

// Answered is whether q holds its answer: a confirmation its decision,
// every other question its words.
func (q PlanQuestion) Answered() bool {
	if q.Kind == QuestionConfirmation {
		return q.Decision != ""
	}
	return q.Answer != ""
}

// AsFiled is whether q's answer keeps its revision as filed: the
// confirmation decided confirm, any other question its recommended choice,
// which the planner built the revision on. A question with no recommended
// choice is never answered so.
func (q PlanQuestion) AsFiled() bool {
	if q.Kind == QuestionConfirmation {
		return q.Decision == DecisionConfirm
	}
	return q.Recommended != "" && q.Answer == q.Recommended
}

// AsksIntent is whether q asks a human to keep a change the intent check
// did not find inside what was asked: the intent question, or a
// confirmation that carries the change in its place.
func (q PlanQuestion) AsksIntent() bool {
	return q.Kind == QuestionIntent || q.Kind == QuestionConfirmation && len(q.Change) > 0
}

// OutcomeChanged is the change line of a revision whose spec's outcome
// changed: the change past what was asked that stays a human's at every
// level.
const OutcomeChanged = "the outcome changed"

// ChangesOutcome is whether q asks to keep a change whose lines change the
// spec's outcome (OutcomeChanged).
func (q PlanQuestion) ChangesOutcome() bool {
	return q.AsksIntent() && slices.Contains(q.Change, OutcomeChanged)
}

// OfferLabel is the label of q's choice number choice (from 1), false for a
// number that is none and for choices that were not checked.
func (q PlanQuestion) OfferLabel(choice int) (string, bool) {
	if choice < 1 || choice > len(q.OfferLabels) {
		return "", false
	}
	return q.OfferLabels[choice-1], true
}

// OfPlanner is whether the planner asks q: neither the confirmation nor the
// intent question, which the factory asks.
func (q PlanQuestion) OfPlanner() bool {
	return q.Kind != QuestionConfirmation && q.Kind != QuestionIntent
}

// Reply is q's answer on one line, as the issue comment, the card and the
// planner's next round read it: the decision first, then the words a
// confirmation carries beside it.
func (q PlanQuestion) Reply() string {
	switch {
	case q.Decision == "":
		return q.Answer
	case q.Answer == "":
		return q.Decision
	}
	return q.Decision + " · " + q.Answer
}

// QuestionConfirmation is the confirmation question's kind, and
// QuestionIntent the intent question's.
const (
	QuestionConfirmation = "confirmation"
	QuestionIntent       = "intent"
)

const DecisionConfirm = "confirm"

// PlanCard is one card of a plan: one pull request, one session.
type PlanCard struct {
	Key     string `json:"key"`
	Role    string `json:"role"`
	Title   string `json:"title"`
	Why     string `json:"why"`
	Summary string `json:"summary"`
	// Section is the part of a document the card builds: a path in the
	// project's document repository with its #heading, "" for none
	Section     string   `json:"section,omitempty"`
	Brief       string   `json:"brief"`
	Directories []string `json:"directories"`
	DependsOn   []string `json:"depends_on"`
	// FollowUps are the work the card leaves to other cards of its filing,
	// each by the key of the card that does it
	FollowUps  []answers.FollowUp `json:"follow_ups,omitempty"`
	Acceptance []PlanItem         `json:"acceptance"`
	// Rung and RungReason: the model rung the card starts on and why,
	// cheap or frontier; a put with none is a finding (noRung), and a card
	// stored with none starts on cheap
	Rung       string `json:"rung,omitempty"`
	RungReason string `json:"rung_reason,omitempty"`
	// Image is the project's pinned image the card runs on; "" for the
	// project's default
	Image string `json:"image,omitempty"`
	// From is the old card whose work the card starts from: its key, or
	// #<issue> of a card the findings name without a key (the plan card's
	// own work after a direct card's cut or replan)
	From string `json:"from,omitempty"`
	// Stage is the stage that filed the card, factoryd's stamp
	Stage string `json:"stage,omitempty"`
	// Companions are the companion pins factoryd stamped at the filing:
	// each companion repository's default-branch head when the plan was
	// filed, which the card's merge waits to be reached again
	Companions []CardCompanion `json:"companions,omitempty"`
	// Unchecked is factoryd's stamp on a card whose brief failed the
	// filing door on the planner's last try and files as it stands
	Unchecked bool `json:"brief_unchecked,omitempty"`
}

// CardCompanion is one companion pin stamped on a plan card at its
// filing: the companion repository and the head its default branch held.
type CardCompanion struct {
	Repository string `json:"repository"`
	At         string `json:"at"`
}

// PlanRevision is one valid plan of a plan task, as stored.
type PlanRevision struct {
	TaskID    string
	Revision  int
	Plan      json.RawMessage
	SHA256    string
	CreatedAt time.Time
}

// PlanResult is one planner session: the revision its valid plan became,
// the findings of an invalid one, or the stop that asks a human.
type PlanResult struct {
	Revision int
	SHA256   string
	Findings []string
	// Gated: Findings refused a filing before its part was read, each
	// with its own way on.
	Gated bool `json:"-"`
	// Gate: the stored revision's cards wait on the human's
	// confirmation of the spec and the criteria; storing files none.
	Gate     bool `json:",omitempty"`
	Escalate string
	// EscalateKind is the kind of the case Escalate opens.
	EscalateKind casekinds.CaseKind `json:",omitempty"`
	// Refused: the provider refused the session's first call (Status 0:
	// it did not).
	Refused ProviderWait
	// StartFailed: the session could not start (Escalate says why). No
	// planner ran, so it took no agent time and is no attempt.
	StartFailed bool `json:",omitempty"`
	// Capped: the gateway refused a model call of the session at a cap;
	// Findings say it as a run from before reads them.
	Capped *CapRefusal `json:",omitempty"`
	// NotStarted: the session's pod never left Pending, and why;
	// Findings say it as a run from before reads them.
	NotStarted string `json:",omitempty"`
	// NoAnswer: the step's session ended and no model call of it was
	// answered, with the session's last stop. No planner read anything,
	// so it is no attempt and no agent time.
	NoAnswer string `json:",omitempty"`
}

// PlanRef is the plan revision a plan task waits on, and its comment on
// the issue: only later comments ask for changes. Zero: no plan yet.
// Filed are the issues of the cards a revision with no open question filed:
// the plan card ends done. Refused is why such a revision filed none, the
// next planner session's findings. Answered: every question of the
// revision has its answer, which the planner revises it with. Confirmed:
// the answers kept the revision as filed (ConfirmedByAnswers).
type PlanRef struct {
	Revision  int
	SHA256    string
	Comment   int64
	Filed     []int64  `json:",omitempty"`
	Refused   []string `json:",omitempty"`
	Answered  bool     `json:",omitempty"`
	Confirmed bool     `json:",omitempty"`
}

const FinderPlanner = "planner"

// CardsOf are the keys of the cards of role.
func CardsOf(cards []PlanCard, role string) []string {
	var keys []string
	for _, c := range cards {
		if c.Role == role {
			keys = append(keys, c.Key)
		}
	}
	return keys
}

// PlanEdges are each card's dependencies as factoryd files them: the ones
// the planner listed among the plan's cards, every card's on the
// foundation card, the integration card's on every other card, all of
// them within one stage, since the earlier stages are merged before a
// stage starts. Edges judgePlan refuses on their own (out of the
// foundation, into the integration card, onto itself or no card) are left
// out, so a cycle is only ever one of the feature cards.
func PlanEdges(p Plan) map[string][]string {
	foundation, integration := CardsOf(p.Cards, kernel.RoleFoundation), CardsOf(p.Cards, kernel.RoleIntegration)
	stages := map[string]string{}
	for _, c := range p.Cards {
		stages[c.Key] = c.Stage
	}
	edges := map[string][]string{}
	add := func(from PlanCard, to string) {
		if s, ok := stages[to]; ok && s == from.Stage && from.Key != to && !slices.Contains(edges[from.Key], to) {
			edges[from.Key] = append(edges[from.Key], to)
		}
	}
	for _, c := range p.Cards {
		if c.Role == kernel.RoleFoundation {
			continue
		}
		for _, f := range foundation {
			add(c, f)
		}
		for _, d := range c.DependsOn {
			if !slices.Contains(integration, d) {
				add(c, d)
			}
		}
		if c.Role == kernel.RoleIntegration {
			for _, o := range p.Cards {
				if o.Role != kernel.RoleIntegration {
					add(c, o.Key)
				}
			}
		}
	}
	return edges
}

// PlanOrder is the plan's cards in topological order of edges: each after
// every card it depends on, ties in the plan's order.
func PlanOrder(p Plan, edges map[string][]string) []PlanCard {
	var out []PlanCard
	placed := map[string]bool{}
	for len(out) < len(p.Cards) {
		progress := false
		for _, c := range p.Cards {
			if placed[c.Key] || slices.ContainsFunc(edges[c.Key], func(d string) bool { return !placed[d] }) {
				continue
			}
			out, placed[c.Key], progress = append(out, c), true, true
			break
		}
		if !progress {
			panic("planOrder: a cycle readPlan let through")
		}
	}
	return out
}

// PlanSpec is the spec of an approval request of kind plan.
type PlanSpec struct {
	Revision int    `json:"revision"`
	SHA256   string `json:"sha256"`
}
