package factoryd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// The plan (stage11-design.md section 1.2, roadmap 225): a plan-track
// card's planner answers a plan; a revision with no open question files
// its cards on the direct track and the plan card ends done in the same
// step, and one with open questions waits for the writers' answers, which
// the planner revises it with.
const (
	// SignalPlanAnswered is the console's answer to a plan's question
	// (AnswerPlan): Author the member, Revision and Index the question.
	SignalPlanAnswered = "plan_answered"

	ActivityRunPlan     = "RunPlan"
	ActivityRequestPlan = "RequestPlan"
	// ActivityOpenPlanQuestions counts a revision's open questions.
	ActivityOpenPlanQuestions = "OpenPlanQuestions"
)

// The roles of a plan's cards.
const (
	RoleFoundation  = "foundation"
	RoleFeature     = "feature"
	RoleIntegration = "integration"
)

// The kinds of a plan's criteria (the spec-intake concept, piece 1): how
// a criterion is proven.
const (
	CriterionTest      = "test"
	CriterionInvariant = "invariant"
	CriterionJudgement = "judgement"
	CriterionHuman     = "human"
)

// The recording rule's first catch kinds (the spec-intake concept,
// roadmap 285): a question's finder is the planner. A self-attack
// question's catch kind is its origin (piece 5).
const (
	CatchQuestion   = "question"
	CatchSelfAttack = "self_attack"
	CatchCriterion  = "criterion"
	FinderPlanner   = "planner"
)

// The plan's caps: a card's directories and acceptance items, the
// questions and the outline's parts.
const (
	maxCardDirs       = 10
	MaxCardAcceptance = policy.MaxCardAcceptance
	maxQuestions      = 5
	maxOutline        = 10
)

// Plan is the planner's answer: one fenced json block of its last message.
type Plan struct {
	Spec    *Spec  `json:"spec,omitempty"`
	Summary string `json:"summary"`
	// Outline are the parts of the work later rounds plan, one line each;
	// empty when this revision's round is the last
	Outline   []string        `json:"outline,omitempty"`
	Criteria  []PlanCriterion `json:"criteria,omitempty"`
	Cards     []PlanCard      `json:"cards"`
	Questions []PlanQuestion  `json:"questions,omitempty"`
	// TakeOffMain are the keys of the merged cards whose work the revision
	// takes off main once it filed
	TakeOffMain []string `json:"take_off_main,omitempty"`
	// TakeOffReasons say, by key, what breaks if the card's work stays on
	// main; a revision as filed has one for every key of TakeOffMain
	TakeOffReasons map[string]string `json:"take_off_reasons,omitempty"`
	// Round is the planning round this revision files, factoryd's stamp: 1
	// for a plan's first, 0 on a plan filed before rounds
	Round int `json:"round,omitempty"`
}

// Spec is the spec the planning session drafts (the spec-intake
// concept, piece 5): the outcome in a few sentences and a glossary that
// names each component once, the members' confirmation question carries
// it and the criteria beside it. Deploy is whether the work changes the
// manifests under deploy/, which one card then owns (deployOwner). Sites
// are the numbers of the code memory's places the work changes.
type Spec struct {
	Outcome  string   `json:"outcome"`
	Sites    []int    `json:"sites,omitempty"`
	Glossary []string `json:"glossary,omitempty"`
	Deploy   bool     `json:"deploy"`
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
}

// PlanItem is one acceptance item of a card: the test it names and the
// criterion it works on, cited by id in the item itself, so which cards
// work on a criterion is the sum of their items' citations and no second
// list can drift out of step (the spec-intake concept, piece 2). The
// criterion is empty where none is cited: a foundation card's contracts.
type PlanItem = answers.Item

// PlanQuestion is an open point the spec leaves to the member, with the
// choices the planner offers; the store adds the member's answer, "" until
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
	// Kind marks the confirmation question (kind confirmation), whose
	// answer fixes the spec and the criteria; every other question's kind
	// is question.
	Kind   string `json:"kind,omitempty"`
	Origin string `json:"origin,omitempty"`
	// Decision is the confirmation's closed answer: confirm files the
	// revision, revise sends the planner back with the words as findings.
	// Every other question never holds one.
	Decision   string    `json:"-"`
	Answer     string    `json:"-"`
	AnsweredBy string    `json:"-"`
	AnsweredAt time.Time `json:"-"`
}

// QuestionConfirmation is the confirmation question's kind.
const QuestionConfirmation = "confirmation"

// The confirmation's decisions.
const (
	DecisionConfirm = "confirm"
	DecisionRevise  = "revise"
)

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
	// cheap or frontier; "" lets intake derive it (roadmap 222, item 5)
	Rung       string `json:"rung,omitempty"`
	RungReason string `json:"rung_reason,omitempty"`
	// Image is the project's pinned image the card runs on; "" for the
	// project's default
	Image string `json:"image,omitempty"`
	// From is the old card whose work the card starts from: its key, or
	// #<issue> of a card the findings name without a key (the plan card's
	// own work after a direct card's cut or replan)
	From string `json:"from,omitempty"`
	// Round is the planning round that filed the card, factoryd's stamp
	Round int `json:"round,omitempty"`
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

// PlanSpec is the spec of an approval request of kind plan.
type PlanSpec struct {
	Revision int    `json:"revision"`
	SHA256   string `json:"sha256"`
}

// PlanApprovalReason is the reason of the plan approval of revision of
// issue's plan, its cards, while open questions wait for their answers.
func PlanApprovalReason(revision int, issue int64, cards, open int) string {
	return fmt.Sprintf("plan revision %d of issue #%d, %d cards, waits for %d answers", revision, issue, cards, open)
}

// PlanResult is one planner session: the revision its valid plan became,
// the findings of an invalid one, or the stop that asks a human.
type PlanResult struct {
	Revision int
	SHA256   string
	Findings []string
	// Gate: the stored revision's cards wait on the human's
	// confirmation of the spec and the criteria; storing files none.
	Gate     bool `json:",omitempty"`
	Escalate string
	// EscalateKind is the kind of the case Escalate opens.
	EscalateKind CaseKind `json:",omitempty"`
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

// maxPlanEcho bounds the last message a planner answered without a plan,
// as its next session's finding.
const maxPlanEcho = 2000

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

// ChildrenResult is the cards a plan's revision filed, or why it filed
// none.
type ChildrenResult struct {
	Issues  []int64
	Refused []string
}

var (
	planBlock = regexp.MustCompile("(?s)```json[ \t]*\r?\n(.*?)\r?\n[ \t]*```")
	cardKey   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	// suitePath admits a suite bash check test runs: a package path, never
	// a flag, whose first segment holds a dot only as the whole segment, so
	// go test reads no ... or import path beyond the repository.
	suitePath      = regexp.MustCompile(`^(\.|[A-Za-z0-9_][A-Za-z0-9_-]*)(/[A-Za-z0-9_./-]*)?$`)
	roles          = []string{RoleFoundation, RoleFeature, RoleIntegration}
	criterionKinds = []string{CriterionTest, CriterionInvariant, CriterionJudgement, CriterionHuman}
)

// deployOwnerFinding is the finding on a plan whose spec deploys and whose
// cards own no deploy/.
const deployOwnerFinding = "plan: the spec deploys, and no card has deploy/ in its directories. Add deploy/ to the directories of one card, " +
	"and name in its brief each change to the manifests under deploy/, such as a Secret, an environment variable, a volume or a Service"

// deployOwner is the key of p's first card whose directories hold deploy/
// or a path under it, "" when none does.
func deployOwner(p Plan) string {
	for _, c := range p.Cards {
		for _, d := range c.Directories {
			if d = path.Clean("/" + d); d == "/deploy" || strings.HasPrefix(d, "/deploy/") {
				return c.Key
			}
		}
	}
	return ""
}

// readPlan decodes the planner's last message and judges it: decodePlan,
// then judgePlan.
func readPlan(text string, shape policy.PlanShape, limits policy.Limits, pins map[string]policy.ImagePin) (Plan, []string) {
	p, out := decodePlan(text)
	if len(out) > 0 {
		return p, out
	}
	return judgePlan(p, shape, limits, pins)
}

// decodePlan decodes the last fenced json block of the planner's last
// message as a plan: the plan, or the one finding why there is none.
func decodePlan(text string) (Plan, []string) {
	blocks := planBlock.FindAllStringSubmatch(text, -1)
	if len(blocks) == 0 {
		return Plan{}, []string{"plan: no fenced json block in the last message"}
	}
	block := blocks[len(blocks)-1][1]
	var p Plan
	dec := json.NewDecoder(strings.NewReader(block))
	dec.DisallowUnknownFields()
	err := dec.Decode(&p)
	if err == nil && dec.Decode(new(json.RawMessage)) != io.EOF {
		err = errors.New("data after the plan's object")
	}
	if err != nil {
		return Plan{}, []string{"plan: json: " + strings.TrimPrefix(err.Error(), "json: ")}
	}
	return p, nil
}

// judgePlan judges p against the process's plan shape, the pinned limits
// and the project's image pins (nil: none): p with its images normalised,
// and one line per finding, none for a valid plan. The checks read the
// cards of the round p files (roundCards). The cards of earlier rounds are
// settled: only the key duplicates, the keys a card depends on, the cycle,
// the criteria every card cites and the deploy owner read them too. A spec
// that deploys needs its deploy owner by the last round. A plan filed before
// rounds files every card at once and holds no outline. take_off_main is
// replanFindings' to judge.
func judgePlan(p Plan, shape policy.PlanShape, limits policy.Limits, pins map[string]policy.ImagePin) (Plan, []string) {
	return judgePlanWith(p, shape, limits, pins, "")
}

// judgePlanWith is judgePlan with delta the key of a delta card that joins
// the round: the card may depend on the integration card the round already
// holds.
func judgePlanWith(p Plan, shape policy.PlanShape, limits policy.Limits, pins map[string]policy.ImagePin, delta string) (Plan, []string) {
	round := roundCards(p)
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf("plan: "+format, args...)) }
	switch n := len(round); {
	case p.Round > 1 && (n < 1 || n > shape.MaxCards):
		add("%d cards; a later round files 1 to %d", n, shape.MaxCards)
	case p.Round <= 1 && (n < shape.Minimum() || n > shape.MaxCards):
		add("%d cards; this process allows %d to %d", n, shape.Minimum(), shape.MaxCards)
	}
	for i, c := range round {
		if !cardKey.MatchString(c.Key) {
			add("card %d: key %q: lowercase letters, digits and dashes, 2 to 32", i+1, c.Key)
		}
	}
	keys := map[string]int{}
	for _, c := range p.Cards {
		if keys[c.Key]++; keys[c.Key] == 2 {
			add("card key %s is used twice", c.Key)
		}
	}
	for _, c := range round {
		if !slices.Contains(roles, c.Role) {
			add("card %s: role %q, want one of %v", c.Key, c.Role, roles)
		}
	}
	foundation, integration := cardsOf(round, RoleFoundation), cardsOf(round, RoleIntegration)
	switch {
	case !shape.Foundation:
	case p.Round > 1 && len(foundation) > 1:
		add("%d cards with role foundation; a later round wants at most one", len(foundation))
	case p.Round <= 1 && len(round) > 1 && len(foundation) != 1:
		add("%d cards with role foundation; the process wants exactly one", len(foundation))
	}
	switch {
	case !shape.Integration:
	case laterRounds(p):
		for _, k := range integration {
			add("card %s: the integration card comes in the last round, and the outline still lists later rounds: "+
				"keep it for the round that empties the outline, or take the rest into this round and empty the outline", k)
		}
	case len(integration) != 1:
		add("%d cards with role integration; the process wants exactly one", len(integration))
	}
	for _, c := range round {
		if c.Role == RoleFoundation && len(c.DependsOn) > 0 {
			add("card %s: a foundation card depends on nothing", c.Key)
		}
		for _, d := range c.DependsOn {
			switch {
			case d == c.Key:
				add("card %s: depends on itself", c.Key)
			case keys[d] == 0:
				add("card %s: depends on %q, which is no card of the plan", c.Key, d)
			case c.Key != delta && slices.Contains(integration, d):
				add("card %s: depends on the integration card, which comes last", c.Key)
			}
		}
	}
	if cycle := planCycle(p, planEdges(p)); cycle != nil {
		add("the dependencies form a cycle: %s", strings.Join(cycle, " -> "))
	}
	for _, c := range round {
		out = append(out, cardFindings(c, limits)...)
		if _, ok := pins[c.Image]; c.Image != "" && c.Image != "default" && !ok {
			add("card %s: image %q is not one of this project's pinned images (%s)", c.Key, c.Image,
				cmp.Or(strings.Join(slices.Sorted(maps.Keys(pins)), ", "), "none"))
		}
	}
	for i := range p.Cards {
		p.Cards[i].Image = cardImage(p.Cards[i].Image)
	}
	out = append(out, specFindings(p, shape)...)
	if p.Spec != nil && p.Spec.Deploy && !laterRounds(p) && deployOwner(p) == "" {
		out = append(out, deployOwnerFinding)
	}
	out = append(out, criteriaFindings(p, shape)...)
	out = append(out, questionFindings(p.Questions)...)
	if p.Round == 0 && len(p.Outline) > 0 {
		return p, append(out, "plan: outline: this plan was filed before planning rounds and files every card at once. Leave the outline out")
	}
	return p, append(out, outlineFindings(p.Outline)...)
}

// laterRounds tells whether p's outline lists rounds after the one p
// files.
func laterRounds(p Plan) bool {
	return p.Round > 0 && len(p.Outline) > 0
}

// roundCards are p's cards of the round p files, in p's order: every card
// of a plan filed before rounds.
func roundCards(p Plan) []PlanCard {
	var out []PlanCard
	for _, c := range p.Cards {
		if c.Round == p.Round {
			out = append(out, c)
		}
	}
	return out
}

// outlineFindings are the outline's findings: at most maxOutline parts,
// each one line.
func outlineFindings(outline []string) []string {
	var out []string
	if len(outline) > maxOutline {
		out = append(out, fmt.Sprintf("plan: outline: %d parts, want at most %d", len(outline), maxOutline))
	}
	for i, part := range outline {
		switch {
		case strings.TrimSpace(part) == "":
			out = append(out, fmt.Sprintf("plan: outline part %d is empty", i+1))
		case strings.ContainsAny(part, "\r\n"):
			out = append(out, fmt.Sprintf("plan: outline part %d: one line", i+1))
		}
	}
	return out
}

// questionFindings are the findings on a plan's questions: 0 to 5, each
// with a text, 2 to 5 distinct choices, none empty, and an origin of
// self_attack or none. The filing tools' schema bounds a choice's length.
func questionFindings(qs []PlanQuestion) []string {
	var out []string
	if len(qs) > maxQuestions {
		out = append(out, fmt.Sprintf("plan: %d questions, want 0 to %d", len(qs), maxQuestions))
	}
	for i, q := range qs {
		add := func(format string, args ...any) {
			out = append(out, fmt.Sprintf("plan: question %d: "+format, append([]any{i + 1}, args...)...))
		}
		if q.Origin != "" && q.Origin != CatchSelfAttack {
			add("origin %q, want self_attack or none", q.Origin)
		}
		if q.Text == "" {
			add("text empty")
		}
		if n := len(q.Choices); n < 2 || n > MaxChoices {
			add("%d choices, want 2 to %d", n, MaxChoices)
		}
		seen := map[string]int{}
		for j, c := range q.Choices {
			seen[c]++
			switch {
			case c == "":
				add("choice %d is empty", j+1)
			case seen[c] == 2:
				add("choice %q is offered twice", c)
			}
		}
	}
	return out
}

// questionBounds are the findings on a plan's questions that only the
// planner's filing judges: the length of the grounds, at most
// answers.MaxQuestion runes, each choice as the guide checks a button, and a
// recommended answer that is one of the choices with its grounds. The last
// step's filing alone judges them, where the planner writes, so a revision stored before the bound or the recommendation
// still files its round and its delta cards.
func questionBounds(qs []PlanQuestion) []string {
	var out []string
	for i, q := range qs {
		add := func(format string, args ...any) {
			out = append(out, fmt.Sprintf("plan: question %d: "+format, append([]any{i + 1}, args...)...))
		}
		for _, c := range q.Choices {
			if c == "" {
				continue // questionFindings names it
			}
			if faults := writingguide.ChoiceFaults(c); len(faults) > 0 {
				add("choice %q: %s", c, strings.Join(faults, " "))
			}
		}
		if n := len(q.Choices); n > maxPlanChoices {
			add("%d choices, want 2 to %d, as the human's own words are the fourth answer", n, maxPlanChoices)
		}
		if len(q.Changes) != len(q.Choices) {
			add("changes: %d lines for %d choices: write one short line per choice, in its order, saying what it changes in the plan", len(q.Changes), len(q.Choices))
		}
		for j, line := range q.Changes {
			if j >= len(q.Choices) {
				break
			}
			change := func(format string, args ...any) {
				add("changes of %q: "+format, append([]any{q.Choices[j]}, args...)...)
			}
			switch {
			case strings.TrimSpace(line) == "":
				change("empty: say in one short line what it changes in the plan")
			case strings.ContainsAny(line, "\r\n"):
				change("one line")
			}
		}
		switch {
		case q.Recommended == "":
			add("no recommended answer: name one of its choices")
		case !slices.Contains(q.Choices, q.Recommended):
			add("recommended %q is not one of its choices", q.Recommended)
		}
		switch {
		case q.Grounds == "":
			add("grounds empty")
		case utf8.RuneCountInString(q.Grounds) > answers.MaxQuestion:
			add("grounds is over %d characters", answers.MaxQuestion)
		default:
			if faults := GroundsFaults(q.Grounds); len(faults) > 0 {
				add("grounds: %s", strings.Join(faults, " "))
			}
		}
	}
	return out
}

// maxPlanChoices bounds a plan question's choices: its face offers them
// and the human's own words.
const maxPlanChoices = 3

// PromiseBounds are the findings on the criteria's promises, which only
// the planner's filing judges, so a revision stored before them still
// reads: each criterion states its promise in one line.
func PromiseBounds(cs []PlanCriterion) []string {
	var out []string
	for _, c := range cs {
		add := func(format string, args ...any) {
			out = append(out, fmt.Sprintf("plan: criterion %s: "+format, append([]any{c.ID}, args...)...))
		}
		switch {
		case strings.TrimSpace(c.Promise) == "":
			add("promise empty: write the claim in plain words for a human who did not read the plan")
		case strings.ContainsAny(c.Promise, "\r\n"):
			add("promise: one line")
		}
	}
	return out
}

// PromiseOf is criterion c's promise as a face names it. A revision filed
// before promises were asked holds none: its claim stands in, and an
// invariant's suite.
func PromiseOf(c PlanCriterion) string {
	switch {
	case c.Promise != "":
		return c.Promise
	case c.Kind == CriterionInvariant && c.Claim == "":
		return "The tests in " + c.Suite + " stay green."
	}
	return endSentence(textutil.Capitalize(strings.TrimSpace(c.Claim)))
}

// PromiseLine is criterion c's promise as a list on the face shows it:
// cut to promiseShown characters.
func PromiseLine(c PlanCriterion) string { return wordCut(PromiseOf(c), promiseShown) }

// OutlineLine is an outline part as the face shows it: cut to outlineShown
// characters.
func OutlineLine(part string) string { return wordCut(part, outlineShown) }

// acceptanceFindings are a card's acceptance criteria's findings, the
// plan card's and the ready check's alike, on the item lines as cardFacts
// writes them and the body carries them back.
func acceptanceFindings(acceptance []string) []string {
	var out []string
	if n := len(acceptance); n < 1 || n > MaxCardAcceptance {
		out = append(out, fmt.Sprintf("%d acceptance tests, want 1 to %d", n, MaxCardAcceptance))
	}
	for i, a := range acceptance {
		if utf8.RuneCountInString(a) == 0 {
			out = append(out, fmt.Sprintf("acceptance test %d is empty", i+1))
		}
	}
	return out
}

// itemText is acceptance item it as cardFacts writes its line and the
// ready check reads it back: the text alone, the criterion's id behind it
// in brackets when the item cites one.
func itemText(it PlanItem) string {
	if it.Criterion == "" || it.Text == "" {
		return it.Text
	}
	return it.Text + " [" + it.Criterion + "]"
}

// citations keys each criterion id of p to the keys of the cards whose
// items cite it, in card order (the spec-intake concept, piece 2).
func citations(p Plan) map[string][]string {
	out := map[string][]string{}
	for _, c := range p.Cards {
		for _, it := range c.Acceptance {
			if it.Criterion != "" && !slices.Contains(out[it.Criterion], c.Key) {
				out[it.Criterion] = append(out[it.Criterion], c.Key)
			}
		}
	}
	return out
}

// suiteFindings are a suite's findings, an invariant's and a test's
// alike: a package path inside the repository (suitePath) that go test
// reads, with no .. segment. An empty suite is its kind's own finding.
func suiteFindings(suite string) []string {
	switch {
	case slices.Contains(strings.Split(suite, "/"), ".."):
		return []string{fmt.Sprintf("suite %q: a package path inside the repository, with no .. segment", suite)}
	case suite != "" && !suitePath.MatchString(suite):
		return []string{fmt.Sprintf("suite %q: a package path such as ./...", suite)}
	}
	return nil
}

// carried tells whether a kind test criterion k of p is carried: a card
// whose acceptance cites it and whose directories hold its suite, a
// path.Clean prefix match like deployOwner's. The integration card
// carries only when its round holds no other card: a one-card round's
// own integration is the citing builder card, so it owns its tests; a
// multi-card round's integration merges others' work and never carries,
// whatever its round's other cards depend on - a proof card is filed
// instead.
func carried(p Plan, k PlanCriterion) bool {
	rounds := map[int][]PlanCard{}
	for _, c := range p.Cards {
		rounds[c.Round] = append(rounds[c.Round], c)
	}
	suite := path.Clean("/" + k.Suite)
	for _, c := range p.Cards {
		if c.Role == RoleIntegration && len(rounds[c.Round]) > 1 {
			continue
		}
		if !slices.ContainsFunc(c.Acceptance, func(it PlanItem) bool { return it.Criterion == k.ID }) {
			continue
		}
		for _, d := range c.Directories {
			if dir := path.Clean("/" + d); suite == dir || strings.HasPrefix(suite, dir+"/") {
				return true
			}
		}
	}
	return false
}

// specFindings are the spec block's findings: a spec plan (a plan this
// process gives an integration card) drafts the spec the members confirm
// (piece 5), the outcome in a few sentences and a glossary that names
// each component once. Any other plan asks for none.
func specFindings(p Plan, shape policy.PlanShape) []string {
	if !shape.Integration || (p.Spec != nil && strings.TrimSpace(p.Spec.Outcome) != "") {
		return nil
	}
	return []string{`plan: no spec: draft the spec first, {"spec": {"outcome": "the outcome in a few sentences", "glossary": ["term: what it is"], "deploy": false}}. The humans confirm it before the criteria are fixed`}
}

// criteriaFindings are a plan's criteria's findings (the spec-intake
// concept, pieces 1 and 3, roadmap 285): a spec plan wants the spec's
// criteria, 1 to MaxCardAcceptance (the integration card carries one item
// per criterion inside its own cap); each criterion is well formed for
// its kind, every field the kind uses present and within the item cap,
// every other field empty; and, when the plan carries criteria, every
// citation of the round's cards names a criterion of the plan, every card
// of the round but the foundation cites one, and the integration card's
// items are the criteria, one item per criterion by id. Once no later
// round is left, every criterion is cited by a card of some round, and
// every kind test criterion is carried by a card whose acceptance cites
// it and whose directories hold its suite, the integration card only
// when its round holds no other card. A plan without criteria passes the
// citation rules; a shape without an integration card does not ask for
// criteria and refuses the ones it holds: only the integration or a
// delta card runs the criteria gate, and the plan has neither.
func criteriaFindings(p Plan, shape policy.PlanShape) []string {
	return append(criterionFindings(p.Criteria, shape), citationFindings(p)...)
}

// criterionFindings are the findings on the criteria alone: their count, and
// each criterion well formed for its kind.
func criterionFindings(criteria []PlanCriterion, shape policy.PlanShape) []string {
	var out []string
	if shape.Integration && len(criteria) == 0 {
		out = append(out, "plan: no criteria: the plan's integration card runs them, so file at least one")
	}
	if !shape.Integration && len(criteria) > 0 {
		out = append(out, "plan: criteria want an integration card: no card of this plan runs the criteria gate")
	}
	ids := map[string]int{}
	for _, c := range criteria {
		if ids[c.ID]++; ids[c.ID] == 2 {
			out = append(out, fmt.Sprintf("plan: criterion id %s is used twice", c.ID))
		}
		if !slices.Contains(criterionKinds, c.Kind) {
			out = append(out, fmt.Sprintf("plan: criterion %s: kind %q, want one of %v", c.ID, c.Kind, criterionKinds))
			continue
		}
		add := func(format string, args ...any) {
			out = append(out, fmt.Sprintf("plan: criterion "+c.ID+": "+format, args...))
		}
		// unused names the fields kind c.Kind does not use that c sets, and
		// what to do about them
		unused := func(fields ...string) {
			values := map[string]string{"claim": c.Claim, "inputs": c.Inputs, "expected": c.Expected, "suite": c.Suite, "prompt": c.Prompt, "evidence": c.Evidence}
			set := slices.DeleteFunc(fields, func(f string) bool { return values[f] == "" })
			if len(set) == 0 {
				return
			}
			them := "it"
			if len(set) > 1 {
				them = "them"
			}
			add("kind %s does not use %s, which this criterion sets: empty %s, or give the criterion the kind that uses %s", c.Kind, orJoin(set), them, them)
		}
		switch c.Kind {
		case CriterionTest:
			if c.Claim == "" || c.Inputs == "" || c.Expected == "" || c.Suite == "" || c.Name == "" {
				add("kind test names its claim, its inputs, its expected numbers, its suite and its test's name")
			}
			for _, f := range suiteFindings(c.Suite) {
				add("%s", f)
			}
			if c.Name != "" && !proofName.MatchString(c.Name) {
				const name = "a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over"
				add("name %q: %s", c.Name, name)
			}
			unused("prompt", "evidence")
		case CriterionInvariant:
			if c.Suite == "" {
				add("kind invariant names its suite")
			}
			for _, f := range suiteFindings(c.Suite) {
				add("%s", f)
			}
			unused("claim", "inputs", "expected", "prompt", "evidence")
		case CriterionJudgement:
			if c.Claim == "" || c.Inputs == "" || c.Prompt == "" {
				add("kind judgement names its claim, the inputs its artifact shows and its pinned prompt")
			}
			unused("expected", "suite", "evidence")
		case CriterionHuman:
			if c.Claim == "" || c.Evidence == "" {
				add("kind human names its claim and the evidence the approver sees")
			}
			unused("inputs", "expected", "suite", "prompt")
		}
	}
	return out
}

// citationFindings are the findings on how the cards cite the criteria: every
// citation names a criterion of the plan, every card of the round but the
// foundation cites one, the integration card's items are the criteria, and
// once no later round is left every criterion is cited and every test is
// carried.
func citationFindings(p Plan) []string {
	var out []string
	if len(p.Criteria) == 0 {
		return out
	}
	round := roundCards(p)
	for _, c := range round {
		for i, it := range c.Acceptance {
			if it.Criterion != "" && !slices.ContainsFunc(p.Criteria, func(k PlanCriterion) bool { return k.ID == it.Criterion }) {
				out = append(out, fmt.Sprintf("plan: card %s: acceptance item %d cites %q, which is no criterion of the plan", c.Key, i+1, it.Criterion))
			}
		}
	}
	if !laterRounds(p) {
		cited := citations(p)
		for _, k := range p.Criteria {
			if len(cited[k.ID]) == 0 {
				out = append(out, fmt.Sprintf("plan: criterion %s is cited by no card", k.ID))
			}
			if k.Kind == CriterionTest && k.Suite != "" && k.Name != "" && !carried(p, k) {
				out = append(out, fmt.Sprintf("plan: criterion %s: its test %s in %s is carried by no card: cite it in a card whose directories hold the suite, or file a card that writes its test", k.ID, k.Name, k.Suite))
			}
		}
	}
	for _, c := range round {
		if c.Role == RoleFoundation {
			continue
		}
		if !slices.ContainsFunc(c.Acceptance, func(it PlanItem) bool { return it.Criterion != "" }) {
			out = append(out, fmt.Sprintf("plan: card %s: no acceptance item cites a criterion", c.Key))
		}
	}
	for _, c := range round {
		if c.Role != RoleIntegration {
			continue
		}
		counts := map[string]int{}
		for i, it := range c.Acceptance {
			switch {
			case it.Criterion == "":
				out = append(out, fmt.Sprintf("plan: card %s: acceptance item %d cites no criterion", c.Key, i+1))
			default:
				counts[it.Criterion]++
			}
		}
		for _, k := range p.Criteria {
			switch n := counts[k.ID]; {
			case n == 0:
				out = append(out, fmt.Sprintf("plan: card %s: criterion %s is cited by no item", c.Key, k.ID))
			case n > 1:
				out = append(out, fmt.Sprintf("plan: card %s: criterion %s is cited by %d items, want one", c.Key, k.ID, n))
			}
		}
	}
	return out
}

// cardFindings are one card's findings on its own fields.
func cardFindings(c PlanCard, limits policy.Limits) []string {
	var out []string
	add := func(format string, args ...any) {
		out = append(out, fmt.Sprintf("plan: card %s: "+format, append([]any{c.Key}, args...)...))
	}
	if c.Rung != "" && c.Rung != RungCheap && c.Rung != RungFrontier {
		add("rung %s: want cheap, frontier or none", c.Rung)
	}
	if utf8.RuneCountInString(c.Brief) == 0 {
		add("brief empty")
	}
	if len(c.Directories) > maxCardDirs {
		add("%d directories, want 0 to %d", len(c.Directories), maxCardDirs)
	}
	for _, d := range c.Directories {
		clean := path.Clean(d)
		if d == "" || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			add("directory %q: a relative path inside the repository", d)
		}
	}
	if slices.ContainsFunc(c.Directories, workflowPath) && !workflowOnly(c.Directories) {
		add("directories mix workflow paths (%s) with others: put the workflow paths in a card of their own, which a human does", strings.Join(WorkflowDirs, ", "))
	}
	lines := make([]string, len(c.Acceptance))
	for i, it := range c.Acceptance {
		lines[i] = itemText(it)
	}
	for _, f := range acceptanceFindings(lines) {
		add("%s", f)
	}
	return out
}

// planBriefs passes cards, a plan's new cards, through the filing door
// (AdmitBrief) on the planner's try: a card's refusals are findings, and a
// card the last try files is stamped unchecked. A section the document
// repository does not hold is a finding on every try: the planner drops
// it or names one that is there. err is a read of refs that failed a try
// before the last. A shell timeout a brief names past the shell tool's
// ceiling is folded to it (clampShellTimeouts).
func planBriefs(cards []PlanCard, refs RefResolver, try int) ([]string, error) {
	var out []string
	for i := range cards {
		c := &cards[i]
		c.Brief = clampShellTimeouts(c.Brief)
		var found []string
		if no := sectionRefusal(c.Section, refs); no != "" {
			found = append(found, no)
		}
		job := BriefWork
		if workflowOnly(c.Directories) {
			job = BriefAsk
		}
		unchecked, refused, err := AdmitBrief(BriefText{Title: c.Title, Why: c.Why, Summary: c.Summary, Body: c.Brief}, job, refs, try)
		if err != nil {
			return nil, err
		}
		c.Unchecked = unchecked
		for _, r := range append(found, refused...) {
			out = append(out, "plan: card "+c.Key+": "+r)
		}
	}
	return out, nil
}

// sectionRefusal is the refusal of a card's section path#id that names
// no one heading of one document of the document repository; "" when it
// does, or when the card names none.
func sectionRefusal(section string, refs RefResolver) string {
	if section == "" {
		return ""
	}
	path, id, _ := strings.Cut(section, "#")
	if !strings.HasSuffix(path, ".md") {
		return fmt.Sprintf("The section %s is in no markdown document: drop the section, or name a heading of a document.", section)
	}
	switch files := refs.Files(path); {
	case len(files) == 0:
		return fmt.Sprintf("There is no document %s. Drop the section, or name a document that exists.", path)
	case len(files) > 1:
		return fmt.Sprintf("The section %s matches %d documents (%s): drop the section, or name one path from the repository's root.",
			path, len(files), strings.Join(files[:min(len(files), 3)], ", "))
	case id != "" && !refs.Heading(files[0], id):
		return fmt.Sprintf("The document %s has no heading %s. Drop the section, or name a heading that exists.", path, id)
	}
	return ""
}

// cardsOf are the keys of the cards of role.
func cardsOf(cards []PlanCard, role string) []string {
	var keys []string
	for _, c := range cards {
		if c.Role == role {
			keys = append(keys, c.Key)
		}
	}
	return keys
}

// planEdges are each card's dependencies as factoryd files them: the ones
// the planner listed among the plan's cards, every card's on the
// foundation card, the integration card's on every other card, all of
// them within one round, since the earlier rounds are merged before a
// round starts. Edges judgePlan refuses on their own (out of the
// foundation, into the integration card, onto itself or no card) are left
// out, so a cycle is only ever one of the feature cards.
func planEdges(p Plan) map[string][]string {
	foundation, integration := cardsOf(p.Cards, RoleFoundation), cardsOf(p.Cards, RoleIntegration)
	rounds := map[string]int{}
	for _, c := range p.Cards {
		rounds[c.Key] = c.Round
	}
	edges := map[string][]string{}
	add := func(from PlanCard, to string) {
		if r, ok := rounds[to]; ok && r == from.Round && from.Key != to && !slices.Contains(edges[from.Key], to) {
			edges[from.Key] = append(edges[from.Key], to)
		}
	}
	for _, c := range p.Cards {
		if c.Role == RoleFoundation {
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
		if c.Role == RoleIntegration {
			for _, o := range p.Cards {
				if o.Role != RoleIntegration {
					add(c, o.Key)
				}
			}
		}
	}
	return edges
}

// planCycle is the first cycle of edges in the plan's order, as the keys
// along it with the first repeated; nil when there is none.
func planCycle(p Plan, edges map[string][]string) []string {
	const (
		unseen = iota
		onPath
		done
	)
	state := map[string]int{}
	var stack []string
	var visit func(k string) []string
	visit = func(k string) []string {
		state[k] = onPath
		stack = append(stack, k)
		for _, d := range edges[k] {
			switch state[d] {
			case onPath:
				i := slices.Index(stack, d)
				return append(slices.Clone(stack[i:]), d)
			case unseen:
				if c := visit(d); c != nil {
					return c
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[k] = done
		return nil
	}
	for _, c := range p.Cards {
		if state[c.Key] == unseen {
			if cycle := visit(c.Key); cycle != nil {
				return cycle
			}
		}
	}
	return nil
}

// FilingOrder is p's cards in the order the plan files them, the order a
// card's place in its plan counts in.
func (p Plan) FilingOrder() []PlanCard { return planOrder(p, planEdges(p)) }

// planOrder is the plan's cards in topological order of edges: each after
// every card it depends on, ties in the plan's order.
func planOrder(p Plan, edges map[string][]string) []PlanCard {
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

// dependsOn are the keys card key depends on (edges) in filing order.
func dependsOn(order []PlanCard, edges map[string][]string, key string) []string {
	var out []string
	for _, c := range order {
		if slices.Contains(edges[key], c.Key) {
			out = append(out, c.Key)
		}
	}
	return out
}

// planSHA is the sha256 of the plan's canonical JSON, which is what a
// revision stores.
func planSHA(p Plan) (json.RawMessage, string, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
}

// planMarker marks a plan revision's comment on the plan's issue.
func planMarker(taskID string, revision int) string {
	return fmt.Sprintf("<!-- factoryd plan %s revision %d -->", taskID, revision)
}

// cardMarker marks a plan card's issue.
func cardMarker(taskID, key string) string {
	return fmt.Sprintf("<!-- factoryd plan %s card %s -->", taskID, key)
}

// PlanRow is one card of a plan as the console's plan card shows it.
type PlanRow struct {
	Key, Role, Title string
	DependsOn        []string
	FollowUps        []PlanFollowUp
}

// PlanFollowUp is work a plan's card leaves to another of its cards, that
// card by its key and title.
type PlanFollowUp struct{ What, Key, Title string }

// Line is f as the plan's comment and the console list it under the card
// that leaves it.
func (f PlanFollowUp) Line() string {
	return fmt.Sprintf("Leaves %s to %s (%s).", strings.TrimSpace(f.What), f.Title, f.Key)
}

// PlanRows are p's cards in filing order, each with its dependencies, the
// edges factoryd adds included, and the work it leaves to other cards, as
// the plan comment lists them.
func PlanRows(p Plan) []PlanRow {
	edges := planEdges(p)
	order := planOrder(p, edges)
	rows := make([]PlanRow, len(order))
	for i, c := range order {
		rows[i] = PlanRow{Key: c.Key, Role: c.Role, Title: c.Title, DependsOn: dependsOn(order, edges, c.Key), FollowUps: planFollowUps(p, c)}
	}
	return rows
}

// planFollowUps are the work card c leaves to other cards of p, each with
// that card's title.
func planFollowUps(p Plan, c PlanCard) []PlanFollowUp {
	var out []PlanFollowUp
	for _, f := range c.FollowUps {
		title := ""
		if i := slices.IndexFunc(p.Cards, func(o PlanCard) bool { return o.Key == f.Card }); i >= 0 {
			title = p.Cards[i].Title
		}
		out = append(out, PlanFollowUp{What: f.What, Key: f.Card, Title: title})
	}
	return out
}

// cell is s as one Markdown table cell.
func cell(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "|", `\|`)
}

// specBlock is the plan's spec as the plan's comment and the integration
// card's body carry it: the outcome, then the glossary line by line; ""
// when the plan carries no spec.
func specBlock(p Plan) string {
	if p.Spec == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Spec: %s", strings.TrimSpace(p.Spec.Outcome))
	if len(p.Spec.Glossary) > 0 {
		b.WriteString("\nGlossary:")
		for _, g := range p.Spec.Glossary {
			fmt.Fprintf(&b, "\n- %s", g)
		}
	}
	return b.String()
}

// planComment is revision's comment on its plan task's issue before its
// marker, the revision's record, which asks for no answer (its face does,
// planFaceComment): the summary, the spec, the round with the outline
// still to plan, and one row per card in filing order, with its issue once
// filed (issues by key), its round in a later round's plan and, when p's
// spec deploys, the deploy owner's mark; then the keys it takes
// off main, the criteria, the questions, and the brief of each card of the
// round in a details block.
func planComment(revision int, p Plan, issues map[string]int64) string {
	edges := planEdges(p)
	needed, owner := p.Spec != nil && p.Spec.Deploy, deployOwner(p)
	var b strings.Builder
	fmt.Fprintf(&b, "Plan revision %d, written by the planner.", revision)
	if issues != nil {
		b.WriteString(" It asks no question, so its cards are filed: the table names their issues.")
	}
	fmt.Fprintf(&b, "\n\n%s\n\n", strings.TrimSpace(p.Summary))
	if s := specBlock(p); s != "" {
		b.WriteString(s + "\n\n")
	}
	switch {
	case laterRounds(p):
		fmt.Fprintf(&b, "Round %d. Still to plan, in later rounds:", p.Round)
		for _, part := range p.Outline {
			b.WriteString("\n- " + part)
		}
		b.WriteString("\n\n")
	case p.Round > 1:
		fmt.Fprintf(&b, "Round %d, the last.\n\n", p.Round)
	}
	head, rule := "| # | key | role | title | depends on | issue |", "|---|---|---|---|---|---|"
	if p.Round > 1 {
		head, rule = head+" round |", rule+"---|"
	}
	if needed {
		head, rule = head+" deploy |", rule+"---|"
	}
	b.WriteString(head + "\n" + rule + "\n")
	order := planOrder(p, edges)
	for i, c := range order {
		issue := ""
		if n := issues[c.Key]; n != 0 {
			issue = fmt.Sprintf("#%d", n)
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s |", i+1, cell(c.Key), cell(c.Role), cell(c.Title),
			cell(strings.Join(dependsOn(order, edges, c.Key), ", ")), issue)
		if p.Round > 1 {
			fmt.Fprintf(&b, " %d |", c.Round)
		}
		switch {
		case needed && c.Key == owner:
			b.WriteString(" deploy |")
		case needed:
			b.WriteString("  |")
		}
		b.WriteString("\n")
	}
	if len(p.TakeOffMain) > 0 {
		keys := p.TakeOffLines()
		for i, k := range keys {
			keys[i] = cell(k)
		}
		fmt.Fprintf(&b, "\nTakes off main: %s.\n", strings.Join(keys, "; "))
	}
	if len(p.Criteria) > 0 {
		cited := citations(p)
		b.WriteString("\n| # | id | kind | names | cited by |\n|---|---|---|---|---|\n")
		for i, k := range p.Criteria {
			id := cell(k.ID)
			if k.Replaces != "" {
				id += " (replaces " + cell(k.Replaces) + ")"
			}
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s |\n", i+1, id, cell(k.Kind), cell(criterionNames(k)), cell(strings.Join(cited[k.ID], ", ")))
		}
	}
	if len(p.Questions) > 0 {
		b.WriteString("\nQuestions:\n")
		for i, q := range p.Questions {
			b.WriteString(QuestionLine(i+1, q) + "\n")
		}
	}
	for _, c := range order {
		if c.Round != p.Round {
			continue
		}
		var leaves strings.Builder
		for _, f := range planFollowUps(p, c) {
			leaves.WriteString(f.Line() + "\n")
		}
		fmt.Fprintf(&b, "\n<details><summary>%s: %s</summary>\n\n%s\n\n%s%s</details>\n", cell(c.Key), cell(c.Title), strings.TrimSpace(c.Brief), cardFacts(c, p.Criteria), leaves.String())
	}
	return b.String()
}

// QuestionLine is question n of a plan as its comment and the project
// agent list it.
func QuestionLine(n int, q PlanQuestion) string {
	if q.Kind == QuestionConfirmation {
		return fmt.Sprintf("%d. %s (decide: confirm or revise)", n, q.Text)
	}
	if len(q.Choices) == 0 {
		return fmt.Sprintf("%d. %s", n, q.Text)
	}
	return fmt.Sprintf("%d. %s (choices: %s)", n, q.Text, strings.Join(q.Choices, " / "))
}

// criterionNames is what criterion c names, the fields its kind uses
// joined with ": ": the claim, the inputs, the expected numbers, the
// suite and the test's name for a test, the suite for an invariant, the
// claim for a judgement or a human criterion.
func criterionNames(c PlanCriterion) string {
	join := func(fields ...string) string {
		var out []string
		for _, f := range fields {
			if f != "" {
				out = append(out, f)
			}
		}
		return strings.Join(out, ": ")
	}
	switch c.Kind {
	case CriterionTest:
		return join(c.Claim, c.Inputs, c.Expected, c.Suite, c.Name)
	case CriterionInvariant:
		return c.Suite
	case CriterionJudgement, CriterionHuman:
		return c.Claim
	}
	return join(c.Claim, c.Inputs, c.Expected, c.Suite, c.Name, c.Prompt, c.Evidence)
}

// cardAcceptance are a card's acceptance tests and each criterion of
// criteria its items cite, in full, as its issue lists them.
func cardAcceptance(c PlanCard, criteria []PlanCriterion) string {
	var b strings.Builder
	b.WriteString("Acceptance:\n")
	for _, it := range c.Acceptance {
		fmt.Fprintf(&b, "- %s\n", itemText(it))
	}
	head := "Criteria the items cite:\n"
	for _, k := range criteria {
		if slices.ContainsFunc(c.Acceptance, func(it PlanItem) bool { return it.Criterion == k.ID }) {
			fmt.Fprintf(&b, "%s- %s (%s): %s\n", head, k.ID, k.Kind, criterionNames(k))
			head = ""
		}
	}
	return b.String()
}

// cardFacts are a card's directories, acceptance tests, each criterion
// of criteria its items cite, in full, and rung, as the plan comment
// lists them. Nothing reads them back: the card's issue carries its fields
// in the card block (CardFields).
func cardFacts(c PlanCard, criteria []PlanCriterion) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Directories (guidance, not a boundary): %s\n", cmp.Or(strings.Join(c.Directories, ", "), "none"))
	b.WriteString(cardAcceptance(c, criteria))
	if c.Rung != "" {
		fmt.Fprintf(&b, "Rung: %s, %s\n", c.Rung, cmp.Or(strings.TrimSpace(c.RungReason), "the planner's choice"))
	}
	return b.String()
}

// planCardFields are the fields of plan card c's issue.
func planCardFields(c PlanCard) CardFields {
	f := CardFields{Rung: c.Rung, Directories: c.Directories}
	if c.Rung != "" {
		f.RungReason = cmp.Or(strings.TrimSpace(c.RungReason), "the planner's choice")
	}
	return f
}

// CardBody is card c's issue body before its marker: card i of n of of
// (plan #n), filed for author, with the issues of the cards it depends on
// (deps, their keys by issue; a card not filed yet by its key alone; a
// met one with the successor that delivered it), the plan's criteria its items cite, and start, the line on the old card's
// work it starts from, after the facts ("" for none). The plan's spec is
// in every card's brief (CardBrief), not in its body.
func CardBody(c PlanCard, criteria []PlanCriterion, of string, i, n int, author string, deps []Dependency, start string) string {
	on := make([]string, 0, len(deps))
	for _, d := range deps {
		switch {
		case d.Issue == 0:
			on = append(on, d.Key)
		case d.DeliveredBy != 0:
			on = append(on, fmt.Sprintf("#%d (%s, delivered by #%d)", d.Issue, d.Key, d.DeliveredBy))
		default:
			on = append(on, fmt.Sprintf("#%d (%s)", d.Issue, d.Key))
		}
	}
	body := fmt.Sprintf("Card %s of %s (%d of %d), filed for %s. Written by the planner.\n\n%s\n\nDepends on: %s\n%s",
		c.Key, of, i, n, author, strings.TrimSpace(c.Brief), cmp.Or(strings.Join(on, ", "), "none"), strings.TrimSuffix(cardAcceptance(c, criteria), "\n"))
	if start != "" {
		body += "\n" + start
	}
	return CardText(body, planCardFields(c))
}

// workLine is the start line of a card that starts from old card k's
// work; goneLine its line when k's branch is gone.
func workLine(k kernel.Task) string {
	work := fmt.Sprintf("#%d", k.IssueNumber)
	if k.PlanKey != "" {
		work += " (" + k.PlanKey + ")"
	}
	return "Starts from the work of " + work + ", on this card's branch: finish what it holds, make it build green, and land it."
}

func goneLine(k kernel.Task) string {
	return fmt.Sprintf("The branch of #%d is gone: start from main.", k.IssueNumber)
}

// againLine is the start line of a card that lands again the work of k,
// taken off main.
func againLine(k kernel.Task) string {
	return fmt.Sprintf("Lands again the work of #%d (%s), which was taken off main: apply its changes from the salvage branch, salvage in your clone "+
		"(git diff %s^1 %s shows them), make it build green, and land it.", k.IssueNumber, k.PlanKey, k.MergeCommit, k.MergeCommit)
}

// planGuide is the guide a planner step's brief carries beside its
// paragraph: what the step needs of the plan's shape and of the project, and
// the earlier steps' filings, which the criteria and the cards stand on. The
// shape's mechanical rules (counts, keys, bounds, cycles) are the filing
// door's findings (judgePlan), not this prose. pins are the project's images
// a card may name.
func planGuide(step string, shape policy.PlanShape, pins map[string]policy.ImagePin, earlier string) string {
	var g string
	switch step {
	case stepPlanCards:
		g = "Once every card of a round is done, you plan the next round from the outline, on top of what the round built. " +
			"The merged cards of earlier rounds are not in your last plan. " + cardGuide(shape, pins)
	case stepPlanReplan:
		g = cardGuide(shape, pins)
	}
	return join2(earlier, g)
}

// cardGuide is what a step that files cards needs of the process's shape.
func cardGuide(shape policy.PlanShape, pins map[string]policy.ImagePin) string {
	g := imagesLine(pins)
	if shape.Foundation {
		g += "The foundation card holds the layout, the API contract, the schema and one end-to-end test. " +
			"Its brief names the contracts every other card builds on: how a handler gets the logged-in user (the function and its package), " +
			"the store (its interface, its implementation's package, the methods stubbed), and the server constructor tests import (internal/server.New unless the template says otherwise). " +
			"Every card adds its routes in its own internal/server/routes_<key>.go, so no two cards edit one route list. "
	}
	if shape.Integration {
		butFoundation := ""
		if shape.Foundation {
			butFoundation = " but a foundation"
		}
		g += "The integration card turns the spec's acceptance tests into tests under acceptance/ and makes them pass, after every other card. " +
			"Its acceptance items are the criteria, one item per criterion by id; a judgement or human criterion arrives as an item that names its claim. " +
			"Every card but the foundation cites the criterion its acceptance item works on, and every criterion is cited by some card's item. " +
			"When the criteria fall into two sets whose cards share nothing" + butFoundation + ", you may ask in a question whether they should be two plans. "
	}
	if shape.Minimum() == 1 {
		g += "A change that fits one card answers one card, its own integration, citing every criterion. "
	}
	if shape.Foundation || shape.Integration {
		g += "factoryd adds the foundation and integration edges itself: list in depends_on only the dependencies among feature cards. "
	}
	return g + "Every card's agent and CI run bash check; do not ask a card to verify with a tool the check does not run."
}

// join2 joins the non-empty parts with one blank line between two.
func join2(parts ...string) string {
	var out []string
	for _, s := range parts {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n\n")
}

// imagesLine is the planner's line of the project's pinned images with
// their tools, "" without pins.
func imagesLine(pins map[string]policy.ImagePin) string {
	if len(pins) == 0 {
		return ""
	}
	return "Images: " + ImageList(pins) + "; a card that needs one names it in image, any other card runs the default. "
}

// ImageList is pins as the planner and the project agent read them: each
// image by name with its tools.
func ImageList(pins map[string]policy.ImagePin) string {
	var images []string
	for _, name := range slices.Sorted(maps.Keys(pins)) {
		images = append(images, name+" ("+strings.Join(pins[name].Tools, ", ")+")")
	}
	return strings.Join(images, ", ")
}

// EffectiveLineBound is a direct card's line bound: the direct track's
// under the policy d plus its opened proofs' lines. The supervisor's size
// trip reads it.
func EffectiveLineBound(d policy.Document, u kernel.TaskUsage) int {
	return d.Tracks.Direct.LineBound + u.ProofLines
}

// PlanAnswerComment is the console's comment, as the member, on the plan's
// issue when they answer question idx with q's reply: intake knows it for
// no change request by the answer stored before it.
func PlanAnswerComment(idx int, q PlanQuestion) string {
	return fmt.Sprintf("Answer %d: %s", idx, q.Reply())
}

// ErrStalePlan refuses an answer to a revision that is no longer the
// newest; its message is the card's.
type ErrStalePlan struct{ Newest int }

func (e ErrStalePlan) Error() string {
	return fmt.Sprintf("the plan changed to revision %d; reload", e.Newest)
}

// ErrAnswerUnsignalled is a plan's answer stored whose workflow the
// console could not signal.
var ErrAnswerUnsignalled = errors.New("the answer is recorded, but the plan's workflow was not signalled")

// AnswerPlan is the console's answer by a member to question idx of plan
// revision revision, which must be the newest (ErrStalePlan): the decision
// and the answer are stored (ErrAnswered for a second one), then the plan
// task's workflow signalled, which goes on once none is open. The last
// answer resolves the plan's request as superseded (resolveAnswered).
func AnswerPlan(ctx context.Context, store Store, wf Workflows, taskID string, revision, idx int, decision, answer, by string) error {
	if _, err := pendingPlan(ctx, store, taskID); err != nil {
		return err
	}
	newest, ok, err := store.PlanRevision(ctx, taskID, 0)
	if err != nil {
		return err
	}
	if !ok || newest.Revision != revision {
		return ErrStalePlan{Newest: newest.Revision}
	}
	ci, hasConfirm, err := store.ConfirmationIndex(ctx, taskID, revision)
	if err != nil {
		return err
	}
	confirming := hasConfirm && idx == ci
	if err := checkPlanDecision(confirming, decision, answer); err != nil {
		return err
	}
	if confirming {
		if open, err := store.UndecidedProofs(ctx, taskID, revision); err != nil || open > 0 {
			if err == nil {
				err = ErrHoldoutsOpen
			}
			return err
		}
	}
	if err := store.AnswerPlanQuestion(ctx, taskID, revision, idx, decision, answer, by); err != nil {
		return err
	}
	if confirming {
		if err := store.SweepPlanProofs(ctx, taskID); err != nil {
			return err
		}
	}
	if err := wf.Signal(ctx, taskID, SignalPlanAnswered, TaskSignal{Author: by, Revision: revision, Index: idx}); err != nil {
		return fmt.Errorf("%w: %v", ErrAnswerUnsignalled, err)
	}
	if open, err := store.OpenPlanQuestions(ctx, taskID, revision); err != nil || open > 0 {
		return err
	}
	return resolveAnswered(ctx, store, taskID, revision)
}

// checkPlanDecision holds the decision contract: a confirmation is
// answered by its decision alone, a revise carrying its words; a real
// question never takes one.
func checkPlanDecision(confirming bool, decision, answer string) error {
	switch {
	case !confirming:
		if decision != "" {
			return ErrDecisionReserved
		}
	case decision != DecisionConfirm && decision != DecisionRevise:
		return ErrDecisionRequired
	case decision == DecisionRevise && strings.TrimSpace(answer) == "":
		return ErrReviseWords
	}
	return nil
}

// AnswerPlanQuestions is the console's batch answer by a member to every
// question of plan revision revision it names at once (storePlanAnswers),
// then the plan task's workflow signalled once per answer, which goes on
// once none is open. When no question of the revision stays open the
// plan's request resolves as superseded (resolveAnswered).
func AnswerPlanQuestions(ctx context.Context, store Store, wf Workflows, taskID string, revision int, answers []PlanAnswer, by string) error {
	if _, err := pendingPlan(ctx, store, taskID); err != nil {
		return err
	}
	if err := storePlanAnswers(ctx, store, taskID, revision, answers, by); err != nil {
		return err
	}
	for _, a := range answers {
		if err := wf.Signal(ctx, taskID, SignalPlanAnswered, TaskSignal{Author: by, Revision: revision, Index: a.Idx}); err != nil {
			return fmt.Errorf("%w: %v", ErrAnswerUnsignalled, err)
		}
	}
	if open, err := store.OpenPlanQuestions(ctx, taskID, revision); err != nil || open > 0 {
		return err
	}
	return resolveAnswered(ctx, store, taskID, revision)
}

// storePlanAnswers stores by's answers to questions of plan revision
// revision, which must be the newest (ErrStalePlan), in one statement:
// any bad entry (ErrAnswered for an answered question, ErrNotFound for an
// unknown one) stores none. A confirmation waits for the round's
// hold-outs, and its answer drops those still undecided. The filing's own
// answer to an identical re-file's confirmation (askConfirmation) stores
// through here too, with no request to resolve and no wait to signal: the
// filing is the step that reads it.
func storePlanAnswers(ctx context.Context, store Store, taskID string, revision int, answers []PlanAnswer, by string) error {
	newest, ok, err := store.PlanRevision(ctx, taskID, 0)
	if err != nil {
		return err
	}
	if !ok || newest.Revision != revision {
		return ErrStalePlan{Newest: newest.Revision}
	}
	ci, hasConfirm, err := store.ConfirmationIndex(ctx, taskID, revision)
	if err != nil {
		return err
	}
	for _, a := range answers {
		if err := checkPlanDecision(hasConfirm && a.Idx == ci, a.Decision, a.Text); err != nil {
			return err
		}
	}
	confirming := hasConfirm && slices.ContainsFunc(answers, func(a PlanAnswer) bool { return a.Idx == ci })
	if confirming {
		if open, err := store.UndecidedProofs(ctx, taskID, revision); err != nil || open > 0 {
			if err == nil {
				err = ErrHoldoutsOpen
			}
			return err
		}
	}
	if err := store.AnswerPlanQuestions(ctx, taskID, revision, answers, by); err != nil {
		return err
	}
	if confirming {
		return store.SweepPlanProofs(ctx, taskID)
	}
	return nil
}

// errNoPlanWaiting is pendingPlan's refusal of a task with no pending
// request of kind plan, as against a store that could not be read.
var errNoPlanWaiting = errors.New("has no plan waiting for answers")

// pendingPlan is the task's pending approval request of kind plan.
func pendingPlan(ctx context.Context, store Store, taskID string) (ApprovalRequest, error) {
	pending, err := store.ApprovalRequests(ctx, "pending")
	if err != nil {
		return ApprovalRequest{}, err
	}
	for _, a := range pending {
		if a.Kind == ApprovalPlan && a.TaskID == taskID {
			return a, nil
		}
	}
	return ApprovalRequest{}, fmt.Errorf("task %s %w", taskID, errNoPlanWaiting)
}

func (s *planningStore) AddPlanRevision(ctx context.Context, id string, plan json.RawMessage, sha string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `WITH newest AS (SELECT revision, sha256 FROM plan_revisions WHERE task_id = $1 ORDER BY revision DESC LIMIT 1),
		added AS (INSERT INTO plan_revisions (task_id, revision, plan, sha256)
			SELECT $1, COALESCE((SELECT revision FROM newest), 0) + 1, $2::jsonb, $3
			WHERE NOT EXISTS (SELECT 1 FROM newest WHERE sha256 = $3) RETURNING revision),
		dropped AS (DELETE FROM plan_drafts WHERE task_id = $1 AND EXISTS (SELECT 1 FROM added))
		SELECT revision FROM added UNION ALL SELECT revision FROM newest WHERE sha256 = $3`, id, []byte(plan), sha).Scan(&n)
	return n, err
}

// PlanDraft is the plan of a planner's refused filing and the findings it
// was refused for. It is never a revision: no gate reads it and it opens
// no card.
type PlanDraft struct {
	TaskID   string
	Plan     json.RawMessage
	Findings []string
}

func (s *planningStore) SetPlanDraft(ctx context.Context, id string, plan json.RawMessage, findings []string) error {
	fb, err := json.Marshal(findings)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO plan_drafts (task_id, plan, findings) VALUES ($1, $2::jsonb, $3::jsonb)
		ON CONFLICT (task_id) DO UPDATE SET plan = EXCLUDED.plan, findings = EXCLUDED.findings, at = now()`, id, []byte(plan), fb)
	return err
}

func (s *planningStore) DeletePlanDraft(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM plan_drafts WHERE task_id = $1`, id)
	return err
}

func (s *planningStore) PlanDraft(ctx context.Context, id string) (PlanDraft, bool, error) {
	d := PlanDraft{TaskID: id}
	var plan, findings []byte
	err := s.db.QueryRowContext(ctx, `SELECT plan, findings FROM plan_drafts WHERE task_id = $1`, id).Scan(&plan, &findings)
	if errors.Is(err, sql.ErrNoRows) {
		return PlanDraft{}, false, nil
	}
	if err != nil {
		return PlanDraft{}, false, err
	}
	d.Plan = plan
	return d, true, json.Unmarshal(findings, &d.Findings)
}

func (s *planningStore) PlanRevision(ctx context.Context, id string, n int) (PlanRevision, bool, error) {
	var p PlanRevision
	var plan []byte
	err := s.db.QueryRowContext(ctx, `SELECT task_id, revision, plan, sha256, created_at FROM plan_revisions
		WHERE task_id = $1 AND ($2 = 0 OR revision = $2) ORDER BY revision DESC LIMIT 1`, id, n).Scan(&p.TaskID, &p.Revision, &plan, &p.SHA256, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PlanRevision{}, false, nil
	}
	p.Plan = plan
	return p, err == nil, err
}

// PlanAnswer is one member's answer to question Idx (from 1) of a plan
// revision, as the batch store method and AnswerPlanQuestions take them:
// Decision on the confirmation alone, Text the findings a revise carries
// (a real question's answer). The tags name the keys the store's one
// statement reads back.
type PlanAnswer struct {
	Idx      int    `json:"idx"`
	Text     string `json:"text"`
	Decision string `json:"decision,omitempty"`
}

// ErrAnswered refuses a second answer to a plan's question.
var ErrAnswered = errors.New("the question is answered already")

// ErrDecisionRequired refuses a confirmation answered with words alone:
// the words are findings, the decision is the field.
var ErrDecisionRequired = errors.New("the confirmation takes a decision, confirm or revise")

// ErrDecisionReserved refuses a decision on a real question: the field is
// the confirmation's alone.
var ErrDecisionReserved = errors.New("a decision belongs to the confirmation question")

// ErrReviseWords refuses a revise without words: they go to the next
// planner round as findings.
var ErrReviseWords = errors.New("a revise carries its words to the next planner round")

func (s *planningStore) PutPlanQuestions(ctx context.Context, id string, revision int, qs []PlanQuestion) (bool, error) {
	b, err := json.Marshal(qs)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO plan_questions (task_id, revision, idx, text, choices, kind, recommended, grounds, changes)
		SELECT $1, $2, i, q->>'text', q->'choices', 'question', COALESCE(q->>'recommended', ''), COALESCE(q->>'grounds', ''), COALESCE(q->'changes', '[]'::jsonb)
		FROM jsonb_array_elements($3::jsonb) WITH ORDINALITY AS a(q, i) ON CONFLICT DO NOTHING`, id, revision, b)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PutPlanConfirmation appends the confirmation question to revision's
// questions, after the planner's: kind confirmation, the index after the
// last question the revision holds, nothing when it has it already (an
// activity retry).
func (s *planningStore) PutPlanConfirmation(ctx context.Context, id string, revision int, q PlanQuestion) (int, bool, error) {
	var idx int
	err := s.db.QueryRowContext(ctx, `INSERT INTO plan_questions (task_id, revision, idx, text, choices, kind)
		SELECT $1, $2, COALESCE(MAX(idx), 0) + 1, $3, '[]'::jsonb, 'confirmation' FROM plan_questions WHERE task_id = $1 AND revision = $2
		HAVING NOT EXISTS (SELECT 1 FROM plan_questions WHERE task_id = $1 AND revision = $2 AND kind = 'confirmation')
		RETURNING idx`, id, revision, q.Text).Scan(&idx)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return idx, true, nil
}

// PlanConfirmed is the newest of plan task id's revisions whose
// confirmation question is decided confirm, and whether there is one: a
// later revision is judged against it.
func (s *planningStore) PlanConfirmed(ctx context.Context, id string) (int, bool, error) {
	var revision sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT max(revision) FROM plan_questions WHERE task_id = $1 AND kind = 'confirmation' AND decision = 'confirm'`, id).Scan(&revision)
	return int(revision.Int64), revision.Valid, err
}

// ConfirmationIndex is revision's confirmation question's index, and
// whether it has one.
func (s *planningStore) ConfirmationIndex(ctx context.Context, id string, revision int) (int, bool, error) {
	var idx int
	err := s.db.QueryRowContext(ctx, `SELECT idx FROM plan_questions WHERE task_id = $1 AND revision = $2 AND kind = 'confirmation'`, id, revision).Scan(&idx)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return idx, true, nil
}

// PutPlanCatches stores revision's hole catches of one kind and finder,
// the recording rule's ledger (the spec-intake concept, roadmap 285),
// after the kind's rows the revision holds: a detail the revision holds
// of the kind already adds nothing, so an activity retry adds nothing and
// a second grant adds its own dues. False when nothing was added.
func (s *planningStore) PutPlanCatches(ctx context.Context, id string, revision int, kind, finder string, details []string) (bool, error) {
	b, err := json.Marshal(details)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO plan_catches (task_id, revision, kind, idx, finder, detail)
		SELECT $1, $2, $3, (SELECT COALESCE(max(idx), 0) FROM plan_catches WHERE task_id = $1 AND revision = $2 AND kind = $3) + row_number() OVER (ORDER BY i), $4, d
		FROM jsonb_array_elements_text($5::jsonb) WITH ORDINALITY AS a(d, i)
		WHERE NOT EXISTS (SELECT 1 FROM plan_catches c WHERE c.task_id = $1 AND c.revision = $2 AND c.kind = $3 AND c.detail = a.d)
		ON CONFLICT DO NOTHING`,
		id, revision, kind, finder, b)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *planningStore) PlanQuestions(ctx context.Context, id string, revision int) ([]PlanQuestion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT text, choices, changes, recommended, grounds, COALESCE(kind, 'question'), COALESCE(decision, ''), COALESCE(answer, ''), COALESCE(answered_by, ''), answered_at FROM plan_questions
		WHERE task_id = $1 AND revision = $2 ORDER BY idx`, id, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanQuestion
	for rows.Next() {
		var q PlanQuestion
		var choices, changes []byte
		var at sql.NullTime
		if err := rows.Scan(&q.Text, &choices, &changes, &q.Recommended, &q.Grounds, &q.Kind, &q.Decision, &q.Answer, &q.AnsweredBy, &at); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(choices, &q.Choices); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(changes, &q.Changes); err != nil {
			return nil, err
		}
		q.AnsweredAt = at.Time
		out = append(out, q)
	}
	return out, rows.Err()
}

// AnswerPlanQuestion records by's answer to question idx of revision: the
// confirmation's decision and the findings (the words a revise carries),
// a real question's answer. ErrAnswered for a second one — a
// confirmation's is its decision, a real question's its answer.
func (s *planningStore) AnswerPlanQuestion(ctx context.Context, id string, revision, idx int, decision, answer, by string) error {
	var answered, asked bool
	err := s.db.QueryRowContext(ctx, `WITH done AS (UPDATE plan_questions SET answer = NULLIF($4, ''), decision = NULLIF($5, ''), answered_by = $6, answered_at = now()
			WHERE task_id = $1 AND revision = $2 AND idx = $3 AND answer IS NULL AND (COALESCE(kind, 'question') <> 'confirmation' OR decision IS NULL) RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM done), EXISTS (SELECT 1 FROM plan_questions WHERE task_id = $1 AND revision = $2 AND idx = $3)`,
		id, revision, idx, answer, decision, by).Scan(&answered, &asked)
	switch {
	case err != nil || answered:
		return err
	case asked:
		return ErrAnswered
	}
	return kernel.ErrNotFound
}

// AnswerPlanQuestions stores every answer in one statement: any bad entry
// — an idx with an answer (ErrAnswered, a confirmation's being its
// decision) or without a question (ErrNotFound) — refuses the whole
// batch, so none is stored. Duplicate entries count once.
func (s *planningStore) AnswerPlanQuestions(ctx context.Context, id string, revision int, answers []PlanAnswer, by string) error {
	if len(answers) == 0 {
		return nil
	}
	b, err := json.Marshal(answers)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	var missing, answered, open int
	if err := tx.QueryRowContext(ctx, `WITH want (idx) AS (SELECT DISTINCT (e->>'idx')::int FROM jsonb_array_elements($3::jsonb) AS a(e)),
 		have AS (SELECT w.idx, ((COALESCE(q.kind, 'question') <> 'confirmation' AND q.answer IS NOT NULL)
 			OR (q.kind = 'confirmation' AND q.decision IS NOT NULL)) AS done FROM want w
 			JOIN plan_questions q ON q.task_id = $1 AND q.revision = $2 AND q.idx = w.idx),
 		miss AS (SELECT count(*) AS n FROM want w WHERE NOT EXISTS (SELECT 1 FROM have h WHERE h.idx = w.idx)),
 		got AS (SELECT count(*) AS n FROM have h WHERE h.done),
 		opn AS (SELECT count(*) AS n FROM have h WHERE NOT h.done)
 		SELECT (SELECT n FROM miss), (SELECT n FROM got), (SELECT n FROM opn)`,
		id, revision, string(b)).Scan(&missing, &answered, &open); err != nil {
		return err
	}
	switch {
	case missing > 0 && open == 0:
		return kernel.ErrNotFound
	case answered > 0:
		return ErrAnswered
	case missing > 0:
		return kernel.ErrNotFound
	}
	res, err := tx.ExecContext(ctx, `UPDATE plan_questions q SET answer = NULLIF(w.text, ''), decision = NULLIF(w.decision, ''), answered_by = $3, answered_at = now()
 		FROM (SELECT (e->>'idx')::int AS idx, e->>'text' AS text, e->>'decision' AS decision FROM jsonb_array_elements($4::jsonb) AS a(e)) AS w
 		WHERE q.task_id = $1 AND q.revision = $2 AND q.idx = w.idx
 		AND ((COALESCE(q.kind, 'question') <> 'confirmation' AND q.answer IS NULL) OR (q.kind = 'confirmation' AND q.decision IS NULL))`, id, revision, by, string(b))
	if err != nil {
		return err
	}
	// an answer that landed after the check holds its row: store none
	if n, err := res.RowsAffected(); err != nil || n != int64(open) {
		return cmp.Or(err, ErrAnswered)
	}
	return tx.Commit()
}

// OpenPlanQuestions is how many of revision's questions wait: a
// confirmation until its decision, every other question until its answer.
func (s *planningStore) OpenPlanQuestions(ctx context.Context, id string, revision int) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM plan_questions WHERE task_id = $1 AND revision = $2
		AND ((kind = 'confirmation' AND decision IS NULL) OR (COALESCE(kind, 'question') <> 'confirmation' AND answer IS NULL))`, id, revision).Scan(&n)
	return n, err
}

func (s *planningStore) CreatePlanCard(ctx context.Context, t kernel.Task) (kernel.Task, error) {
	if err := s.InsertTask(ctx, t, `ON CONFLICT (parent_task, plan_key) WHERE source = 'plan' DO NOTHING`); err != nil {
		return kernel.Task{}, err
	}
	got, ok, err := s.oneTask(ctx, `parent_task = $1 AND source = $2 AND plan_key = $3`, t.Parent, SourcePlan, t.PlanKey)
	if err == nil && !ok {
		err = fmt.Errorf("card %s of plan %s not found after its insert", t.PlanKey, t.Parent)
	}
	return got, err
}

func (s *planningStore) SetTaskIssue(ctx context.Context, id string, issue int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET issue_number = $2 WHERE id = $1`, id, issue)
	return oneRow(res, err, "task "+id)
}

// switchToPlan sends a direct card's work to the planner:
// BecomePlan turns it plan-track, without the pull
// request it had, and the program runs again, which TaskConfig now gives
// session mode plan. The writers' comments the direct run left unread are
// recorded as ignored, so the plan loop does not take them as written
// while the planner ran, and the gates beside the checks stop, their
// questions withdrawn. A refusal is recorded on the
// timeline, kept in t.planRefused, and the direct lifecycle goes on
// (switched false), its gates still running. The end of a switched run is
// kept in t.switched for a wait's caller.
func (t *taskRun) switchToPlan(sw PlanSwitch) (final string, switched bool, err error) {
	var res PlanSwitchResult
	if err := workflow.ExecuteActivity(t.short, ActivityBecomePlan, t.taskID, sw).Get(t.ctx, &res); err != nil {
		final, err := t.finish("failed", "become plan: "+errMessage(err))
		t.switched = &programEnd{final, err}
		return final, true, err
	}
	if !res.Switched {
		t.planRefused = res.Refused
		if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "to_plan_refused", map[string]any{"reason": res.Refused}).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record to_plan_refused", "task", t.taskID, "error", err)
		}
		return "", false, nil
	}
	t.pr = PullRequest{}
	t.leaveWait(toPlanner)
	var sig TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalHumanComment).ReceiveAsync(&sig) {
		detail := map[string]any{"signal": SignalHumanComment, "author": sig.Author, "comment": sig.Comment, "ignored": "written before the card went to the planner"}
		if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
		}
	}
	t.cancelBeside(toPlanner)
	final, err = t.program()
	t.switched = &programEnd{final, err}
	return final, true, err
}

// programEnd is how a run's program ended.
type programEnd struct {
	final string
	err   error
}

// replans tells a run whose waits take a person's replan:
// a direct agent card's coding run, not a roll's, a factory pull request
// card's or a plan child's, once its screening passed.
func (t *taskRun) replans() bool {
	unbound := slices.Contains(unboundSources, t.source)
	if t.factoryPRUnbound < versionFactoryPRUnbound {
		unbound = unbound && t.source != SourceFollow
	}
	return t.cfg.Task.Session == policy.SessionCode && t.cfg.Task.Track == policy.TrackDirect &&
		t.source != SourcePlan && !unbound && !t.screening
}

// takeToPlan takes a pending to_plan, a person's replan of the card: the
// switch it asks for and the replan step it records.
func (t *taskRun) takeToPlan() (sw PlanSwitch, step ReplanStep, ok bool) {
	var sig TaskSignal
	if !workflow.GetSignalChannel(t.ctx, SignalToPlan).ReceiveAsync(&sig) {
		return PlanSwitch{}, ReplanStep{}, false
	}
	return PlanSwitch{Reason: sig.Body, Work: "Asked by " + sig.Author + "."},
		ReplanStep{Origin: ReplanPerson, By: sig.Author, Comment: sig.Body, Card: t.taskID}, true
}

// replanToPlan is switchToPlan of a replan: the replan step, when there is
// one, goes on the card's own timeline first, for the
// planner's record.
func (t *taskRun) replanToPlan(step ReplanStep, sw PlanSwitch) (final string, switched bool, err error) {
	if step.Origin != "" {
		detail := map[string]any{"origin": step.Origin, "card": step.Card}
		if step.By != "" {
			detail["by"] = step.By
		}
		if step.Comment != "" {
			detail["comment"] = step.Comment
		}
		if step.Work != "" {
			detail["work"] = step.Work
		}
		if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, stepReplan, detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record replan", "task", t.taskID, "error", err)
		}
	}
	return t.switchToPlan(sw)
}

// switchFromWait sends a card from a wait to the planner: a card in review
// has its approval superseded, the card runs, a status BecomePlan accepts,
// and switches. A switched card's final ends the wait (done); a refused
// switch moves the card back to back and the wait goes on. The plan
// program's error comes back through the caller's finish.
func (t *taskRun) switchFromWait(sw PlanSwitch, step ReplanStep, back string) (final, why string, done bool) {
	if t.surge >= versionSurgeResume {
		if final, why := t.awaitSlot(); final != "" {
			return final, why, true
		}
	}
	if back == "in-review" {
		reason := "superseded: " + cmp.Or(step.By, "a person") + " asked to send the card back to the planner"
		if err := workflow.ExecuteActivity(t.short, ActivitySupersedeApproval, t.taskID, reason).Get(t.ctx, nil); err != nil {
			return "failed", "supersede the approval: " + errMessage(err), true
		}
	}
	if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
		return "failed", "set running: " + errMessage(err), true
	}
	if final, switched, _ := t.replanToPlan(step, sw); switched {
		return cmp.Or(final, "failed"), "the card went to the planner", true
	}
	if back != "running" {
		if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, back).Get(t.ctx, nil); err != nil {
			return "failed", "set " + back + ": " + errMessage(err), true
		}
	}
	return "", "", false
}

// replanCut sends a card whose session stopped for a replan
// (OutcomeReplan) to the planner: a direct card, cut by the check-in or
// stopped by a person, turns plan-track and the plan loop runs on, a
// person's replan that came with a cut joining it; a
// plan's child, or a plan card's successor (versionSuccessorReplansItsPlan),
// goes back to its plan and ends closed. done with the run's end, else
// refused says why not, for a person.
func (t *taskRun) replanCut(res SessionResult) (final, refused string, done bool, err error) {
	if t.source == SourcePlan || t.planCard &&
		workflow.GetVersion(t.ctx, "successor-replans-its-plan", workflow.DefaultVersion, versionSuccessorReplansItsPlan) >= versionSuccessorReplansItsPlan {
		var rc ReplanChildResult
		if err := workflow.ExecuteActivity(t.short, ActivityReplanChild, t.taskID, res.Replan).Get(t.ctx, &rc); err != nil {
			final, err := t.finish("failed", "replan child: "+errMessage(err))
			return final, "", true, err
		}
		if rc.Refused != "" {
			return "", rc.Refused, false, nil
		}
		final, err := t.finish("closed", rc.Reason)
		return final, "", true, err
	}
	reason, work := sanitize.Inbound(res.Reason), sanitize.Inbound(res.Replan)
	sw, step := PlanSwitch{Reason: "cut: " + reason, Work: work}, ReplanStep{Origin: ReplanCut, Card: t.taskID, Work: work}
	if res.Trip == string(TripReplan) {
		var ok bool
		if sw, step, ok = t.takeToPlan(); !ok {
			sw, step = PlanSwitch{Reason: reason, Work: work}, ReplanStep{Origin: ReplanPerson, Comment: reason, Card: t.taskID}
		}
	} else if asked, person, ok := t.takeToPlan(); ok {
		// a person's replan sent while the check-in cut the card joins the cut
		sw, step.By, step.Comment = sw.and(asked), person.By, person.Comment
	}
	if final, switched, err := t.replanToPlan(step, sw); switched {
		return final, "", true, err
	}
	return "", t.planRefused, false, nil
}

// planLoop is the program of a task of session mode plan: planner sessions
// until one answers a valid plan, which RequestPlan files when it asks no
// question (a refusal sends the planner back) and which otherwise waits for
// its answers; the last answer files it when every answer keeps it as
// filed (ConfirmedByAnswers), and any other answer or a writer's comment
// sends the planner back with the last plan, a closed issue ends the task
// closed. Every
// session counts against the session cap, where the card waits for a
// human; a person's answer to a revision buys the session it asks for.
func (t *taskRun) planLoop() (string, error) {
	// the plan loop reads no opening floor: its trips carry no model
	t.floorModel = nil
	if err := workflow.ExecuteActivity(t.short, ActivityEnsureIssue, t.taskID).Get(t.ctx, nil); err != nil {
		return t.finish("failed", "ensure issue: "+errMessage(err))
	}
	var st RunState
	if err := workflow.ExecuteActivity(t.short, ActivityReconcile, t.taskID).Get(t.ctx, &st); err != nil {
		return t.finish("failed", "reconcile: "+errMessage(err))
	}
	switch {
	case st.Skip:
		return st.Status, nil
	case st.IssueClosed:
		return t.finish("closed", ReasonIssueClosed+" before the plan filed its cards")
	}
	u := st.Usage
	var ref PlanRef
	var findings []string
	// the planner reads the author's answers the screening passed: the
	// run's own, which a switch in the middle of a wait has not screened
	// yet, or in a fresh run the healed state's
	if (len(t.posterInfo) > 0 || len(st.PosterInfo) > 0) &&
		workflow.GetVersion(t.ctx, "planner-screens-answers", workflow.DefaultVersion, versionPlanAnswers) >= versionPlanAnswers {
		if len(t.posterInfo) == 0 {
			t.posterInfo, t.answerComments = st.answers()
			t.standing = st.Standing
		}
		final, why, answer := t.screenAnswers()
		if final != "" {
			return t.finish(final, why)
		}
		findings = answer
	}
	healed := st.Status == "waiting-human"
	if healed {
		if err := t.awaitFilingStops(); err != nil {
			return t.finish("failed", "replan stops: "+errMessage(err))
		}
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, requestPlanOptions()), ActivityRequestPlan, t.taskID, 0, t.cfg.PolicyVersion).Get(t.ctx, &ref); err != nil {
			return t.finish("failed", "request plan: "+errMessage(err))
		}
		if final, why, next, stop := planRequested(&ref); stop {
			if final != "" {
				return t.finish(final, why)
			}
			// the re-request's findings join the screening's words, they
			// do not replace them
			findings = slices.Concat(findings, next)
		}
		t.escalation = ref.Comment
	}
	wait := ref.Revision != 0
	var ask Stop // a question for a human: the cap card, or a stop's
	// carried are the findings of a session that could not start: the
	// next one starts with them and what the wait brings
	var carried []string
	reason := "no session answered a plan"
	refusals := 0 // refused sessions in a row
	// onCap is the wait on a cap the next ask holds
	var onCap *capWait
	// a healed run with no plan pending whose planner is out of time with
	// no retry due re-asks as healedReason, so no second alert posts; the
	// wait's branch below takes the time the answer bought
	if healed && !wait {
		if short, retry := t.plannerTime(u); short && !retry {
			ask = restartStop
		}
	}
	if healed && st.Cap != "" && workflow.Now(t.ctx).Before(st.CapUntil) {
		d := st.CapDecision
		ask, onCap = capWaitStop(d, st.Cap), &capWait{until: st.CapUntil, model: t.cfg.Models.Stronger, decision: d, restored: true}
	}
	// the comment the running or next session answers: writers' comments
	// newer than it ask for changes
	floor := t.escalation
	stopsAwaited := false
	// named are the findings the last ask named; waited: the pass before
	// was a wait, whose answer the next pass weighs; asked: an ask opened
	// that wait, a cap's or a stop's; by: the person who ended it
	var named []string
	waited, asked, by := false, false, ""
	for {
		// the draw is the row's, read before every cap check, an
		// extend made while a session ran included
		t.readRaise(&u)
		if waited && !asked && by != "" && t.planAsksAgain(u) &&
			workflow.GetVersion(t.ctx, "plan-answer-grant", workflow.DefaultVersion, versionPlanAnswerGrant) >= versionPlanAnswerGrant {
			before := u
			t.capGrant(&u)
			t.recordGrant(by, policy.Draw{Sessions: u.ExtraAttempts - before.ExtraAttempts, AgentTime: u.ExtraTime - before.ExtraTime}, u)
		}
		if waited && t.planAsksAgain(u) {
			// the answer bought nothing: its words wait for the session
			// a draw starts, and the ask again names what the planner left
			carried, findings = findings, named
		}
		waited = false
		if !wait && ask.Reason == "" && u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded() {
			ask = t.sessionCapCard(t.capHead(), reason, findings)
			if healed {
				ask = restartStop
			}
		}
		if ask.Reason != "" {
			if err := t.ask(ask, EscalationQuestion(ask.Reason), nil); err != nil {
				return t.finish("failed", escalateFailed+errMessage(err))
			}
			ask, wait, asked = Stop{}, true, true
		}
		healed = false
		if wait {
			named = findings
			var final, why string
			var next []string
			answered := false
			by = ""
			// rung 0 took the stop: no one was asked
			if t.resolution == nil {
				final, why, next, answered, by = t.awaitPlan(&ref, floor, onCap)
				if t.resolution == nil {
					t.leavePlanWait(final, why, answered, onCap)
				}
			}
			if final != "" {
				return t.finish(final, why)
			}
			findings, wait, carried = append(carried, next...), false, nil
			if len(findings) == 0 {
				// an answer with no words keeps what the planner left
				findings = named
			}
			// the wait is over: a late resolution of its case, as its
			// webhook copy came first, ends no later wait
			res := t.takeResolution()
			t.caseID = 0
			switch {
			case res == nil:
			case res.Action == ActSuccessor:
				return t.finish(t.closeIntoSuccessor(strings.Join(findings, "\n")))
			case res.Action == ActClose:
				// the close of the plan's issue ends the run
				wait = true
			}
			// an answer that confirmed the revision files its cards with
			// no planner session; one with a writer's change request or
			// words a planner must weave in starts the session below. A
			// run from before the change keeps the session routing its
			// history was written under
			if answered && ref.Revision != 0 && len(findings) == 0 {
				if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, requestPlanOptions()), ActivityRequestPlan, t.taskID, ref.Revision, t.cfg.PolicyVersion).Get(t.ctx, &ref); err != nil {
					return t.finish("failed", "request plan: "+errMessage(err))
				}
				if final, why, next, stop := planRequested(&ref); stop {
					if final != "" {
						return t.finish(final, why)
					}
					findings = append(findings, next...)
				} else {
					wait, asked = true, false
				}
			}
			// the draw is the row's: an extend raised it and the loop's top
			// reads the caps again, so a plain answer to an ask asks again
			waited = !wait
			onCap = nil
			continue
		}
		// remaining is the time the run's sessions share; under
		// versionPlanSessionTime each session has its own, and the run
		// passes none
		remaining, window := time.Duration(0), policy.PlanRunSessions*(t.cfg.Task.PlanSessionTime+policy.PlanSessionStart)
		if t.planSessionTime < versionPlanSessionTime {
			remaining = t.cfg.WallClockCap + u.TimeAdded() - u.AgentTime
			switch short, retry := t.plannerTime(u); {
			case short && retry:
				u.RetryTime = t.cfg.WallClockCap/2 - remaining
				t.recordUsage(u)
				remaining = t.cfg.WallClockCap + u.TimeAdded() - u.AgentTime
			case short:
				ask = t.plannerTimeCard(u)
				continue
			}
			if remaining <= 0 {
				return t.finish("failed", "wall-clock cap reached")
			}
			window = remaining
		}
		if t.surge >= versionSurgeResume {
			if final, why := t.awaitSlot(); final != "" {
				return t.finish(final, why)
			}
		}
		if err := workflow.ExecuteActivity(t.short, ActivitySetState, t.taskID, "running").Get(t.ctx, nil); err != nil {
			return t.finish("failed", "set running: "+errMessage(err))
		}
		floor = t.escalation
		if !stopsAwaited {
			if err := t.awaitReplanStops(); err != nil {
				return t.finish("failed", "replan stops: "+errMessage(err))
			}
			stopsAwaited = true
		}
		began := workflow.Now(t.ctx)
		var res PlanResult
		t.dropRetryPresses()
		args := []any{t.taskID, t.cfg.Models.Stronger, t.cfg.PolicyVersion, findings}
		var room, added time.Duration
		if t.roomWindow >= versionRoomWindow {
			room, added = t.roomExtra(u), u.TimeAdded()
			window += room
		}
		// a run from before the running clock with no answers schedules the
		// inputs it always did
		switch info, comments := t.passedAnswers(); {
		case t.runningClock >= versionRunningClock:
			args = append(args, room, added, info, comments, remaining)
			window += sessionWaitBound
			if t.roomStep >= versionRoomStep {
				args = append(args, true)
			}
		case len(info) > 0:
			args = append(args, room, added, info, comments)
		case t.roomWindow >= versionRoomWindow:
			args = append(args, room, added)
		}
		v, decided, err := t.runSession(t.sessionOptions(window), &res, ActivityRunPlan, args...)
		if err == nil && !decided && res.Refused.Status != 0 {
			ask = t.providerRefused(&refusals, res.Refused, t.cfg.Models.Stronger)
			if final, why, ok := t.decided(); ok {
				final, why, _ = closedBeforeStart(final, why)
				return t.finish(final, why)
			}
			continue
		}
		if err == nil && !decided && res.NotStarted != "" {
			// no planner ran: no attempt, no agent time, the same findings
			if ask = t.notStarted(res.NotStarted); ask.Reason != "" {
				reason, carried = "no node started the planner session's pod", findings
			}
			if final, why, ok := t.decided(); ok {
				final, why, _ = closedBeforeStart(final, why)
				return t.finish(final, why)
			}
			continue
		}
		if err == nil && !decided && res.NoAnswer != "" {
			// no model answer: no attempt, no agent time, the same
			// findings, as the session loop counts one
			if ask = t.noAnswer(res.NoAnswer); ask.Reason != "" {
				reason, carried = "no model call of the planner's step was answered", findings
			}
			if final, why, ok := t.decided(); ok {
				final, why, _ = closedBeforeStart(final, why)
				return t.finish(final, why)
			}
			continue
		}
		t.pendingPods = 0
		capped := err == nil && !decided && res.Capped != nil
		// a session a cap refused at its first call is no attempt
		if !res.StartFailed && !(capped && !res.Capped.Allowed) {
			t.providerAnswered(&refusals, err)
			u.AgentTime += t.sessionCharge(began, 0)
			u.Attempts++
		}
		t.recordUsage(u)
		switch {
		case decided && v.final != "":
			final, why, _ := closedBeforeStart(v.final, v.reason)
			return t.finish(final, why)
		case decided:
			reason, findings, ask = "the gate supervisor stopped the planner session", nil, v.escalate
			t.askFacts = v.escalate.Asked
			continue
		case isTerminal(err):
			return t.finish("failed", "planner session: "+errMessage(err))
		case err != nil:
			reason = "planner session failed: " + errMessage(err)
			final, why, comments := t.planCommentsWhole(floor)
			if final != "" {
				return t.finish(final, why)
			}
			findings = append([]string{"the last planner session failed: " + errMessage(err)}, comments...)
			continue
		case res.StartFailed:
			reason, ask, carried = "the planner session could not start", Stop{Reason: res.Escalate, Kind: res.EscalateKind}, findings
			continue
		case capped:
			// the next session starts with the same findings, at once when
			// capAsk asks nothing, else once a human answers or the cap's
			// wait ends on its own
			reason = "the gateway refused the planner session at a cap"
			if ask, onCap = t.capAsk(*res.Capped, t.cfg.Models.Stronger); ask.Reason != "" {
				carried = findings
			}
			continue
		case res.Escalate != "":
			reason, findings, ask = "the planner asked a human", nil, Stop{Reason: res.Escalate, Kind: res.EscalateKind}
			continue
		case len(res.Findings) > 0:
			final, why, comments := t.planCommentsWhole(floor)
			if final != "" {
				return t.finish(final, why)
			}
			reason, findings = "the planner filed no plan", append(res.Findings, comments...)
			continue
		}
		if err := t.awaitFilingStops(); err != nil {
			return t.finish("failed", "replan stops: "+errMessage(err))
		}
		// a writer's comment made while the session ran, or while the
		// filing waited, asks for changes before the revision may file
		if final, why, comments := t.planCommentsWhole(floor); final != "" {
			return t.finish(final, why)
		} else if len(comments) > 0 {
			reason, findings = "a writer asked for changes while the planner ran", comments
			continue
		}
		if err := workflow.ExecuteActivity(workflow.WithActivityOptions(t.ctx, requestPlanOptions()), ActivityRequestPlan, t.taskID, res.Revision, t.cfg.PolicyVersion).Get(t.ctx, &ref); err != nil {
			return t.finish("failed", "request plan: "+errMessage(err))
		}
		if final, why, next, stop := planRequested(&ref); stop {
			if final != "" {
				return t.finish(final, why)
			}
			reason, findings = "the plan's revision filed no cards", next
			continue
		}
		t.escalation, findings, wait, asked = ref.Comment, nil, true, false
		t.approvalRequested = workflow.Now(t.ctx)
		reason = fmt.Sprintf("plan revision %d waits for its answers", ref.Revision)
	}
}

// replanStopsWait bounds the wait of a replan's planner for the cards the
// replan stops; replanStopsPoll is how often it asks.
const (
	replanStopsWait = 10 * time.Minute
	replanStopsPoll = 15 * time.Second
)

// awaitReplanStops holds the run's first planner session
// until the cards a pending replan stops, and the started cards the
// newest revision drops, have ended, so the planner reads what they left.
// Past replanStopsWait it records the cards still open and lets the
// planner run. It keeps the person's name and note of the replan for
// planComments.
func (t *taskRun) awaitReplanStops() error {
	start := workflow.Now(t.ctx)
	for {
		var w ReplanWait
		if err := workflow.ExecuteActivity(t.short, ActivityReplanStopped, t.taskID).Get(t.ctx, &w); err != nil {
			return err
		}
		t.replanBy, t.replanNote = w.By, w.Comment
		if w.Stopped {
			return nil
		}
		if workflow.Now(t.ctx).Sub(start) >= replanStopsWait {
			if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "replan_stops_late", map[string]any{"open": w.Open}).Get(t.ctx, nil); err != nil {
				workflow.GetLogger(t.ctx).Warn("record replan_stops_late", "task", t.taskID, "error", err)
			}
			return nil
		}
		if err := workflow.Sleep(t.ctx, replanStopsPoll); err != nil {
			return err
		}
	}
}

// awaitFilingStops is awaitReplanStops before a revision files:
// the cards it drops stop meanwhile, and a card that
// starts from one's work copies its branch once its last push is in.
func (t *taskRun) awaitFilingStops() error {
	return t.awaitReplanStops()
}

// plannerTime tells, for a run from before versionPlanSessionTime, a
// plan card's agent time: short
// when less is left than a session needs, retry when its one automatic
// top-up to half the cap is still to come and half the cap is enough for a
// session.
func (t *taskRun) plannerTime(u kernel.TaskUsage) (short, retry bool) {
	least := min(minSession, t.cfg.WallClockCap)
	return t.cfg.WallClockCap+u.TimeAdded()-u.AgentTime < least, u.RetryTime == 0 && t.cfg.WallClockCap/2 >= least
}

// planAsksAgain tells whether the plan loop's next pass asks again for
// want of a draw (versionCases): at the session cap, or out of agent time
// with no automatic session to come.
func (t *taskRun) planAsksAgain(u kernel.TaskUsage) bool {
	if u.Attempts >= t.cfg.MaxSessions+u.SessionsAdded() {
		return true
	}
	short, retry := t.plannerTime(u)
	return t.planSessionTime < versionPlanSessionTime && short && !retry
}

// PlannerOutOfTime is the head of the question of a plan card whose planner is out
// of time with no automatic session to come.
const PlannerOutOfTime = "the planner used its agent time"

// plannerTimeCard is that question: the automatic session used, or the cap
// too short for one, and the answers the stop holds: more room, which
// buys the next session (versionCases), a note and a close.
func (t *taskRun) plannerTimeCard(u kernel.TaskUsage) Stop {
	what := " and its automatic second session without filing a plan"
	if u.RetryTime == 0 {
		what = fmt.Sprintf(" without filing a plan, and its %g-minute cap is too short for an automatic second session", t.cfg.WallClockCap.Minutes())
	}
	return Stop{Reason: PlannerOutOfTime + what + ": more room starts one more planner session, with the answer among its findings, a note alone starts none, and a close ends the card",
		Kind: CaseAgentTimeCap}
}

// ConfirmedByAnswers tells whether a revision asks questions and every
// answer keeps it as filed (AsFiled): it then files with no planner
// session. Any other answer goes back to a planner session.
func ConfirmedByAnswers(qs []PlanQuestion) bool {
	return len(qs) > 0 && !slices.ContainsFunc(qs, func(q PlanQuestion) bool { return !q.AsFiled() })
}

// resolveAnswered resolves the plan's waiting approval once every answer
// is in: a confirmed revision files its cards, any other answer sends the
// planner back.
func resolveAnswered(ctx context.Context, store Store, taskID string, revision int) error {
	reason := fmt.Sprintf("superseded: the planner revises revision %d with the answers", revision)
	qs, err := store.PlanQuestions(ctx, taskID, revision)
	if err != nil {
		return err
	}
	switch {
	case !ConfirmedByAnswers(qs):
	case slices.ContainsFunc(qs, func(q PlanQuestion) bool { return q.Kind != QuestionConfirmation }):
		reason = fmt.Sprintf("superseded: every answer is the choice revision %d was planned on, so it is confirmed and its cards file", revision)
	default:
		reason = fmt.Sprintf("superseded: revision %d is confirmed, its cards file", revision)
	}
	return store.ResolveApprovals(ctx, taskID, ApprovalPlan, "denied", FactoryDecider, reason)
}

// planRequested reads what RequestPlan made of revision ref: filed cards
// end the plan card done (final); a refusal or a revision answered whole
// clears ref and goes back to the planner with findings; either way stop.
// A revision with open questions waits.
func planRequested(ref *PlanRef) (final, why string, findings []string, stop bool) {
	switch {
	case len(ref.Filed) > 0 && ref.Confirmed:
		return "done", fmt.Sprintf("plan revision %d filed %d cards, as its answers confirmed it", ref.Revision, len(ref.Filed)), nil, true
	case len(ref.Filed) > 0:
		return "done", fmt.Sprintf("plan revision %d filed %d cards", ref.Revision, len(ref.Filed)), nil, true
	case len(ref.Refused) > 0 || ref.Answered:
		findings = ref.Refused
		*ref = PlanRef{}
		return "", "", findings, true
	}
	return "", "", nil, false
}

// planComments takes the writers' comments signalled so far: each newer
// than floor, the comment the session answered, asks for changes, except
// the note of the replan that reopened the plan, posted as its person's.
// heard are the comments that ask, by the newest person among their
// writers, "" for none.
func (t *taskRun) planComments(floor int64) (out []string, heard []int64, by string) {
	var sig TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalHumanComment).ReceiveAsync(&sig) {
		detail := map[string]any{"signal": SignalHumanComment, "author": sig.Author, "comment": sig.Comment}
		switch {
		case sig.Comment <= floor:
			detail["ignored"] = "older than the plan or question the planner answered"
		case t.replanBy != "" && sig.Author == t.replanBy && strings.TrimSpace(sig.Body) == strings.TrimSpace(t.replanNote):
			detail["ignored"] = "the replan's own note"
		case slices.Contains(t.planTaken, sig.Comment):
			detail["ignored"] = "the comment of an answer the plan took"
		default:
			out = append(out, "writer "+sig.Author+" asked for changes to the plan: "+sig.Body)
			heard = append(heard, sig.Comment)
			t.planTaken = append(t.planTaken, sig.Comment)
			if isPerson(sig.Author) {
				by = sig.Author
			}
		}
		if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
		}
	}
	return out, heard, by
}

// leavePlanWait ends the case of the plan wait that ended with no answer of
// it (versionPlanCaseHeld), for what moved the plan on: the run's end (final
// with why), the plan's questions answered, the cap's own end, or a writer's
// comment.
func (t *taskRun) leavePlanWait(final, why string, answered bool, onCap *capWait) {
	if t.caseID == 0 || workflow.GetVersion(t.ctx, "plan-case-held", workflow.DefaultVersion, versionPlanCaseHeld) < versionPlanCaseHeld {
		return
	}
	reason := "a writer's comment moved the plan on"
	var said kernel.Moments
	switch {
	case final != "":
		reason = "the run ended: " + why
	case answered:
		reason = "the plan's questions were answered"
	case onCap.over():
		reason, said = onCap.name(), onCap.said()
	}
	t.endCase(reason, said)
}

// planCommentsWhole is planComments with the rest of the burst a comment
// opens: a writer's change request in parts reaches the
// next planner session whole. final is the task's end meanwhile.
func (t *taskRun) planCommentsWhole(floor int64) (final, why string, out []string) {
	out, heard, _ := t.planComments(floor)
	if len(heard) == 0 {
		return "", "", out
	}
	t.awaitBurst([]string{SignalIssueClosed, SignalHumanComment}, func() ([]int64, bool) {
		var ended bool
		if final, why, ended = t.planEnded(); ended {
			return nil, true
		}
		more, heard, _ := t.planComments(floor)
		out = append(out, more...)
		return heard, false
	}, heard)
	return final, why, out
}

// planResolution takes the resolutions of the case the plan waits on
// signalled so far (versionCases), as awaitAnswer takes the card's, and
// of the case that asks its question again, which becomes the plan's
// (versionAskedAgainCase): another case's is dropped, as one rung 0
// resolved in place. A
// resolution's note is a finding unless the webhook's copy of its comment
// came first; ok: one came.
func (t *taskRun) planResolution() (notes []string, ok bool) {
	var done TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalCaseResolved).ReceiveAsync(&done) {
		if c := done.Case; c != nil && t.caseID != 0 && (c.CaseID == t.caseID || t.askedAgainCase(c)) {
			t.caseID = c.CaseID
			res := c.Res
			t.resolution, ok = &res, true
			if note := strings.TrimSpace(res.Note); note != "" && (c.Comment == 0 || !slices.Contains(t.planTaken, c.Comment)) {
				notes = append(notes, "writer "+c.By+" asked for changes to the plan: "+note)
			}
			if c.Comment != 0 {
				t.planTaken = append(t.planTaken, c.Comment)
			}
		}
		done = TaskSignal{}
	}
	return notes, ok
}

// planEnded takes a close of the issue signalled so far: the task's end
// before the plan filed its cards.
func (t *taskRun) planEnded() (final, why string, ok bool) {
	var sig TaskSignal
	if workflow.GetSignalChannel(t.ctx, SignalIssueClosed).ReceiveAsync(&sig) {
		t.counted(SignalIssueClosed, sig)
		return "closed", ReasonIssueClosed + " before the plan filed its cards", true
	}
	return "", "", false
}

// awaitPlan waits, at no cost, for the writers on revision ref (none
// yet: only a writer's comment or an end): the task's end, or the
// findings the next planner session starts with. A writer's comment and
// the rest of its burst, or the answer that leaves no
// question of the revision open, goes back to the
// planner, as does the end of onCap, a wait on a cap, on its own.
// The resolution of the case the plan waits on ends the
// wait at once (versionCases), taken as t.resolution, its note a finding.
// by is the newest person among the writers of the answers to revision ref
// and of the comments that asked, "" for none.
func (t *taskRun) awaitPlan(ref *PlanRef, floor int64, onCap *capWait) (final, why string, findings []string, answered bool, by string) {
	onCap.start(t)
	defer onCap.stop()
	wake := []string{SignalIssueClosed, SignalHumanComment}
	wake = append(wake, SignalPlanAnswered)
	wake = append(wake, SignalCaseResolved)
	answered = false
	resolved := false
	pass := func() (heard []int64, stop bool) {
		if final, why, stop = t.planEnded(); stop {
			return nil, true
		}
		notes, ok := t.planResolution()
		findings, resolved = append(findings, notes...), resolved || ok
		ok, answerer, err := t.planAnswered(ref)
		if err != nil {
			final, why = "failed", "count the plan's open questions: "+errMessage(err)
			return nil, true
		}
		answered = answered || ok
		out, heard, writer := t.planComments(floor)
		findings, by = append(findings, out...), cmp.Or(writer, answerer, by)
		return heard, false
	}
	for {
		sel := workflow.NewSelector(t.ctx)
		for _, n := range wake {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		onCap.add(sel)
		sel.Select(t.ctx)
		heard, stop := pass()
		if stop || !resolved && len(heard) > 0 && t.awaitBurst(wake, pass, heard) {
			if final != "" {
				return final, why, nil, false, ""
			}
			return "", "", findings, answered, by
		}
		if answered || len(findings) > 0 || resolved || onCap.over() {
			return "", "", findings, answered, by
		}
	}
}

// planAnswered takes the answers signalled so far: whether one
// answered a question of revision ref and none of its questions is open
// any more, and by the newest person among those who answered it, "" for
// none. An answer to another revision is recorded and ignored.
func (t *taskRun) planAnswered(ref *PlanRef) (ok bool, by string, err error) {
	current := false
	var sig TaskSignal
	for workflow.GetSignalChannel(t.ctx, SignalPlanAnswered).ReceiveAsync(&sig) {
		detail := map[string]any{"signal": SignalPlanAnswered, "author": sig.Author, "revision": sig.Revision, "index": sig.Index}
		switch {
		case sig.Revision != ref.Revision:
			detail["ignored"] = fmt.Sprintf("the plan changed to revision %d", ref.Revision)
		case !t.approvalRequested.IsZero():
			// the writers' wait ends: its step carries the wait's start
			detail["started"] = rfc3339(t.approvalRequested)
			t.approvalRequested = time.Time{}
		}
		current = current || sig.Revision == ref.Revision
		if sig.Revision == ref.Revision && isPerson(sig.Author) {
			by = sig.Author
		}
		if err := workflow.ExecuteActivity(t.short, ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
			workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
		}
	}
	if !current {
		return false, "", nil
	}
	var open int
	err = workflow.ExecuteActivity(t.short, ActivityOpenPlanQuestions, t.taskID, ref.Revision).Get(t.ctx, &open)
	return err == nil && open == 0, by, err
}

// OpenPlanQuestions is how many of plan revision's questions have no
// answer.
func (r *planning) OpenPlanQuestions(ctx context.Context, taskID string, revision int) (int, error) {
	return r.store.OpenPlanQuestions(ctx, taskID, revision)
}

// projectPins are the image pins of repository's project in v: a plan's
// cards are held to the version in force's, which taskImage resolves with.
func projectPins(v policy.Version, repository string) map[string]policy.ImagePin {
	_, p, _ := v.ProjectOf(repository)
	return p.Images
}

// companionPins reads the pins a plan filing stamps on its cards: the
// default-branch heads of the project's declared companions, read through
// the factory-config token at the filing. A companion that cannot be read
// is a finding that refuses the filing: the pin is the system's own fact,
// so a filing that cannot stamp it stores nothing.
func (r *planning) companionPins(ctx context.Context, v policy.Version, repository string) ([]CardCompanion, []string) {
	_, p, _ := v.ProjectOf(repository)
	if len(p.Companions) == 0 {
		return nil, nil
	}
	token := r.forgejo.Seeded[policy.SecretConfig]
	pins := make([]CardCompanion, 0, len(p.Companions))
	for _, c := range p.Companions {
		owner, name, _ := strings.Cut(c.Repository, "/")
		head, err := r.forgejo.DefaultHead(ctx, token, kernel.Repo{Owner: owner, Name: name})
		if err != nil {
			return nil, []string{"plan: " + companionUnread(c.Repository)}
		}
		pins = append(pins, CardCompanion{Repository: c.Repository, At: head})
	}
	return pins, nil
}

// planShape is the plan track's shape of the process task t follows in
// version v, and the process's name.
func planShape(v policy.Version, t kernel.Task) (policy.PlanShape, string, error) {
	name := t.Process
	if name == "" {
		_, project, _ := v.ProjectOf(t.Repository)
		name = project.Process
	}
	plan, ok := v.Processes[name].Tracks.Track(policy.TrackPlan)
	if !ok || plan.Plan == nil {
		return policy.PlanShape{}, "", terminalError("task %s: process %q has no plan track in configuration version %d", t.ID, name, v.ID)
	}
	return *plan.Plan, name, nil
}

// RunPlan is one planning run under the pinned version, with findings, the
// last plan as its planner reads it again (planView) and the humans'
// answers to its questions. The run is the steps PlanStepsFor names, in
// order: the exploration step, and a session for each planner step. A session
// answers by the filing tool of its step, which checks its part while it
// runs (FilePart); the last step's filing stores the revision, and RunPlan
// returns it. A session that ends without filing says so, with its last
// message beside the finding. A step whose part the plan draft holds
// from an earlier run is not run again, unless its part was refused.
// room is the time the workflow added to the activity's window for raises
// during the run (versionRoomWindow), 0 for none, and added the agent time
// added to the card's cap when the run was scheduled. info are the
// author's answers the workflow's screening passed and comments the
// comments they came in, which the planner steps' briefs quote and whose
// images they carry. remaining is the card's agent time when the run was
// scheduled (versionRunningClock), which the run's steps share by the time
// they ran, 0 for none passed.
func (r *planning) RunPlan(ctx context.Context, taskID, model string, pin int64, findings []string, room, added time.Duration, info []string, comments []int64, remaining time.Duration, roomWaited bool) (PlanResult, error) {
	if roomWaited {
		ctx = context.WithValue(ctx, roomWaitedKey{}, true)
	}
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return PlanResult{}, err
	}
	v, err := r.pinnedVersion(ctx, pin)
	if err != nil {
		return PlanResult{}, err
	}
	shape, _, err := planShape(v, t)
	if err != nil {
		return PlanResult{}, err
	}
	last, revision, err := r.planAt(ctx, taskID, 0)
	if err != nil {
		return PlanResult{}, err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return PlanResult{}, fmt.Errorf("the timeline of %s: %w", taskID, err)
	}
	step, pending, err := pendingIn(tl, taskID)
	if err != nil {
		return PlanResult{}, err
	}
	var answers []string
	if last != nil {
		// the record the filing settles its keys by
		cards, err := r.oldCardsOf(ctx, t, step, pending)
		if err != nil {
			return PlanResult{}, err
		}
		settled := settledCards(*last, cards, filingRound(step, last))
		answered, err := r.answeredQuestions(ctx, taskID, revision)
		if err != nil {
			return PlanResult{}, err
		}
		for _, q := range answered {
			answers = append(answers, q.Text+": "+q.Reply())
		}
		shown := planView(*last, settled)
		shown.Questions = slices.DeleteFunc(slices.Clone(shown.Questions), func(q PlanQuestion) bool { return r.answeredText(t, q, answered) != nil })
		view, err := json.Marshal(shown)
		if err != nil {
			return PlanResult{}, err
		}
		head := fmt.Sprintf("your last plan, revision %d: answer the whole plan again, changed as the findings ask:", revision)
		if n := len(settled); n > 0 {
			as := "they are"
			if n == 1 {
				as = "it is"
			}
			head = fmt.Sprintf("your last plan, revision %d, without the %s of its earlier rounds, which the plan keeps as %s: answer it again, changed as the findings ask:",
				revision, textutil.Plural(n, "merged card", "merged cards"), as)
		}
		findings = append(slices.Clone(findings), head+"\n```json\n"+string(view)+"\n```")
	}
	path := planPath(shape, last, step, pending)
	r.record(ctx, taskID, "plan_run", map[string]any{"path": path})
	draft, err := r.planDraftState(ctx, taskID, path)
	if err != nil {
		return PlanResult{}, err
	}
	extra, findings, err := r.planRecord(ctx, t, tl, findings)
	if err != nil {
		return PlanResult{}, err
	}
	extra.room, extra.added, extra.remaining, extra.posterInfo, extra.answerComments = room, added, remaining, info, comments
	head := t.SHA
	if head == "" {
		if head, err = r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, prBase); err != nil {
			return PlanResult{}, err
		}
	}
	r.takeFiled(taskID) // a filing an earlier run left is stale here
	run := planRun{model, pin, room, added, remaining}
	// a first path's findings belong to the step that failed: the first that runs
	told := false
	for i, name := range path {
		if name == stepRepoMap {
			if stop, err := r.planMap(ctx, t, repo, head, run); err != nil {
				return PlanResult{}, err
			} else if stop != nil {
				return *stop, nil
			}
			continue
		}
		if !draft.runs(path, i) {
			continue
		}
		final := i == len(path)-1
		own := findings
		if last == nil && told {
			own = nil
		}
		told = true
		if name == draft.refused {
			own = append(slices.Clone(own), r.draftBrief(draft.d, own))
		}
		res, filed, err := r.planStep(ctx, t, repo, v, shape, name, run, final, own, answers, extra)
		if err != nil || !filed || final {
			return res, err
		}
	}
	return PlanResult{}, terminalError("task %s: the planner's path %v ends with no planner step", taskID, path)
}

// planStep is one planner step's session: filed tells whether the session
// filed its part, and for the last step res is the revision stored. When it
// did not, res says why: the findings, the stop that asks a human, a provider
// refusal or a start that failed.
func (r *planning) planStep(ctx context.Context, t kernel.Task, repo kernel.Repo, v policy.Version, shape policy.PlanShape, step string, run planRun, final bool, findings, answers []string, extra reportExtra) (res PlanResult, filed bool, err error) {
	r.newBriefSession(t.ID)
	began := time.Now()
	earlier, err := r.earlierParts(ctx, t.ID, step)
	if err != nil {
		return PlanResult{}, false, err
	}
	change := v.StepChangeOf(t.Repository, step)
	tools := prompts.Offered(step, v.Document.Tools(t.RequiredCapabilities, policy.ToolCard(t.Source, t.ToolImage)), change)
	extra.role = step
	if extra.memory, err = r.stepMemory(ctx, t.ID, step); err != nil {
		return PlanResult{}, false, err
	}
	end, err := r.reportSession(ctx, t, repo, run.model, AuthorStanding(t), step, run.pin, planGuide(step, shape, projectPins(r.cfg.Policy(), t.Repository), earlier), findings, answers, extra)
	if err != nil {
		return PlanResult{}, false, err
	}
	text, why := end.report, end.why
	if end.start != nil {
		reason := r.startEscalated(ctx, t.ID, end.start)
		return PlanResult{Escalate: reason, EscalateKind: end.start.caseKind(), StartFailed: true}, false, nil
	}
	if text == "" {
		if refused, err := r.providerRefusal(ctx, t.ID, began, why); err != nil || refused.Status != 0 {
			return PlanResult{Refused: refused}, false, err
		}
	}
	if end.escalate != "" {
		r.record(ctx, t.ID, "plan_escalated", map[string]any{"reason": end.escalate})
		return PlanResult{Escalate: end.escalate, EscalateKind: CaseOther}, false, nil
	}
	if final {
		if res, ok := r.takeFiled(t.ID); ok {
			return res, true, nil
		}
	} else if d, ok, err := r.store.PlanDraft(ctx, t.ID); err != nil {
		return PlanResult{}, false, err
	} else if parts, err := r.heldParts(ctx, t.ID); err != nil {
		return PlanResult{}, false, err
	} else if _, held := parts[step]; ok && held && len(d.Findings) == 0 {
		return PlanResult{}, true, nil
	}
	found := noPlanFindings(step, change, text, why, end.reads, tools)
	r.record(ctx, t.ID, "plan_invalid", map[string]any{"findings": found})
	res = PlanResult{Findings: found, Capped: end.capped}
	if end.pending != nil {
		res.NotStarted = why
	}
	return res, false, nil
}

// startEscalated is the escalation of a plan step whose start failed,
// recorded on the timeline.
func (r *planning) startEscalated(ctx context.Context, taskID string, start *startFailure) string {
	reason := start.escalation(ThenAnswer)
	r.record(ctx, taskID, "plan_escalated", map[string]any{"reason": reason})
	return reason
}

// noPlanFindings are the findings of a planner step that filed nothing: the
// missing filing, the last message it answered or why it answered none, and
// the files it read when it read any, the way on from the step's tools:
// those offered and its built-in ones after the project's change.
func noPlanFindings(step string, change policy.StepChange, text, why string, reads, tools []string) []string {
	found := []string{"plan: the session ended without filing through the " + plannerTools[step] + " tool"}
	if text == "" {
		found = append(found, "plan: the session ended without a last message: "+why)
	} else {
		found = append(found, "the planner's last message: "+textutil.Truncate(strings.TrimSpace(text), maxPlanEcho))
	}
	if len(reads) > 0 {
		p, _ := prompts.ProfileOf(step, change)
		found = append(found, readsFinding(reads, slices.Concat(tools, p.Tools.Builtin)))
	}
	return found
}

// maxDraftBrief bounds the draft plan a session's brief carries.
const maxDraftBrief = 32 << 10

// draftBrief is the starting point a planner session gets when its last
// filing was refused: the plan, cut at maxDraftBrief bytes of its scrubbed
// text, and the findings it was refused for that carried does not hold
// already, matched without their "plan: " head.
func (r *planning) draftBrief(d PlanDraft, carried []string) string {
	held := make(map[string]bool, len(carried))
	for _, f := range carried {
		held[draftFindingKey(f)] = true
	}
	var shown strings.Builder
	for _, f := range d.Findings {
		if !held[draftFindingKey(f)] {
			shown.WriteString("- " + r.Scrub.String(f) + "\n")
		}
	}
	var b strings.Builder
	b.WriteString("your last filing was refused and kept as a draft: fix the findings it was refused for")
	if shown.Len() == 0 {
		b.WriteString(" (listed above)")
	}
	b.WriteString(" and file it again, rather than plan again from the top.\n")
	if shown.Len() > 0 {
		b.WriteString("The findings:\n" + shown.String())
	}
	plan := r.Scrub.String(string(d.Plan))
	cut := ""
	if n := len(plan); n > maxDraftBrief {
		plan = strings.ToValidUTF8(plan[:maxDraftBrief], "")
		cut = fmt.Sprintf("\nthe draft is cut here at %d of its %d bytes, counted after scrubbing", len(plan), n)
	}
	b.WriteString("The draft:\n```json\n" + plan + "\n```" + cut)
	return b.String()
}

func draftFindingKey(f string) string {
	return strings.TrimPrefix(strings.TrimSpace(f), "plan: ")
}

// planDraftNote is the sentence that names the draft a planner's refused
// filing left, for a stop of the agent time cap's kind on a plan card:
// empty for any other kind or with no draft. It is a fact of the ask's case
// and a line of its face, never part of the reason that keys the case.
func (r *planning) planDraftNote(ctx context.Context, taskID string, kind CaseKind) (string, error) {
	if kind != CaseAgentTimeCap {
		return "", nil
	}
	d, ok, err := r.store.PlanDraft(ctx, taskID)
	if err != nil || !ok || len(d.Findings) == 0 {
		return "", err
	}
	return fmt.Sprintf("The planner's last refused filing is kept as a draft, refused for %s.", textutil.Plural(len(d.Findings), "finding", "findings")), nil
}

// planRecord is what plan t's planner session gets of the work before
// it, from its timeline tl. A pending replan's findings go after findings
// as one, since the session's fit drops the oldest first, and its old
// cards' branches go to the clone. The agent's words, the cut's opener and
// the work so far of a card that ran direct, stand in the brief's fence
// beside the old cards' files, and in no finding.
func (r *planning) planRecord(ctx context.Context, t kernel.Task, tl []byte, findings []string) (reportExtra, []string, error) {
	rec, replan, err := r.replanRecord(ctx, t, tl)
	if err != nil {
		return reportExtra{}, nil, err
	}
	var extra reportExtra
	var fenced []string
	prior := harness.PriorState{Session: stepToPlan, Heading: "The work so far on this card, as factoryd copied it when this session started."}
	if replan {
		// one finding, so the fit drops it last and the last plan before it
		findings = append(slices.Clone(findings), strings.Join(rec.findings, "\n"))
		extra.branches = rec.branches
		prior.Session = stepReplan
		prior.Heading = "The records of the plan's old cards, as factoryd copied them when this session started."
		fenced = append([]string{recordHead}, rec.work...)
	}
	if step := lastStep(tl, stepToPlan); step != nil {
		work, _ := step["work_so_far"].(string)
		fenced = append(fenced, workSoFarHead+sanitize.Inbound(work))
	}
	if len(fenced) > 0 {
		prior.Body = strings.Join(fenced, "\n\n")
		extra.record = &carryState{Prior: prior, Files: rec.files}
	}
	return extra, findings, nil
}

// outlined are the endings of the files outline reads.
var outlined = []string{".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".py"}

// readsFinding tells the next planner session, of tools, what the last
// one read; with outline, the code files go through it.
func readsFinding(paths, tools []string) string {
	way := "grep the files for what the plan needs, and read only that part."
	if slices.Contains(tools, policy.ToolDigest) {
		way = "digest the files where the plan needs their detail, and read raw only the part a digest points at."
	}
	code := 0
	for _, p := range paths {
		if slices.Contains(outlined, path.Ext(p)) {
			code++
		}
	}
	if outline := "outline the code files and read only the ranges the plan needs."; code > 0 && slices.Contains(tools, "outline") {
		way = outline + " " + way
		if code == len(paths) {
			way = outline
		}
	}
	return fmt.Sprintf("the planner session read %d files before it ended: %s. Their text ended with it: %s",
		len(paths), textutil.Truncate(strings.Join(paths, ", "), maxPlanEcho), way)
}

// storePlan judges plan p, the whole plan a run's last planner step filed,
// under the version in force and the record f read, and stores it as the task's next revision. The
// plan files the round filingRound names: factoryd stamps it on the plan and
// its cards, overwriting the planner's, and puts the settled cards of earlier
// rounds first, as the newest revision holds them. A refusal is every finding;
// a valid plan is stored and held as the session's answer, which RunPlan
// returns when the session ends.
func (r *planning) storePlan(ctx context.Context, f planFiling, p Plan) (PlanResult, error) {
	t, repo, v, shape, st, taskID := f.t, f.repo, f.v, f.shape, f.st, f.t.ID
	refuse := func(found []string) (PlanResult, error) {
		return PlanResult{Findings: found}, nil
	}
	// st is the revision this one changes, when there is one: the amendment
	// rules judge the pair (piece 10), the replan rules the revision
	// against the plan's record of cards
	round := filingRound(st.step, st.newest)
	p.Round = round
	for i := range p.Cards {
		p.Cards[i].Round = round
	}
	pins, unread := r.companionPins(ctx, v, t.Repository)
	if len(unread) > 0 {
		return refuse(unread)
	}
	refs, err := r.botRefs(ctx, v.Tree, t)
	if err != nil {
		return PlanResult{}, err
	}
	key := planBriefKey(taskID)
	try := r.briefs.Try(key)
	briefs, err := planBriefs(p.Cards, refs, try)
	switch {
	case err != nil:
		r.briefs.Refused(key)
		return refuse([]string{"plan: " + unreadRefs(err)})
	case len(briefs) > 0:
		r.briefs.Refused(key)
	}
	for i := range p.Cards {
		p.Cards[i].Companions = pins
	}
	if st.newest != nil {
		settled := settledCards(*st.newest, st.old, round)
		if found := settledFindings(p, settled); len(found) > 0 {
			return refuse(found)
		}
		p.Cards = append(settled, p.Cards...)
	}
	p, found := judgePlan(p, shape, v.Document.Limits, projectPins(v, t.Repository))
	if found = slices.Concat(found, PromiseBounds(p.Criteria), questionBounds(p.Questions), briefs); len(found) > 0 {
		return refuse(found)
	}
	// a re-file of the newest revision by value: already stored. By
	// value, not by hash: the stored row's hash can drift (a settled
	// card gains its issue number) while the plan is the same.
	if st.newest != nil && reflect.DeepEqual(*st.newest, p) {
		rev, _, err := r.store.PlanRevision(ctx, taskID, st.revision)
		if err != nil {
			return PlanResult{}, err
		}
		gate, _, err := r.confirms(ctx, t, p)
		if err != nil {
			return PlanResult{}, err
		}
		if err := r.store.DeletePlanDraft(ctx, taskID); err != nil {
			return PlanResult{}, err
		}
		r.noteFiled(taskID, PlanResult{Revision: st.revision, SHA256: rev.SHA256, Gate: gate})
		r.briefs.Reset(key)
		return PlanResult{Revision: st.revision, SHA256: rev.SHA256, Gate: gate}, nil
	}
	if st.newest != nil {
		revisions, err := r.planRevisions(ctx, taskID, st.revision, st.read)
		if err != nil {
			return PlanResult{}, err
		}
		found = revisionFindings(revisions, p)
		answered, err := r.answeredQuestions(ctx, taskID, st.revision)
		if err != nil {
			return PlanResult{}, err
		}
		for i, q := range p.Questions {
			if a := r.answeredText(t, q, answered); a != nil {
				found = append(found, fmt.Sprintf("plan: question %d, %q, is answered: %s. Act on the answer and leave the question out", i+1, q.Text, a.Reply()))
			}
		}
	}
	held, err := r.heldFindings(ctx, st, p)
	if err != nil {
		return PlanResult{}, err
	}
	found = append(found, held...)
	if found = append(found, replanFindings(st, p)...); len(found) > 0 {
		return refuse(found)
	}
	raw, sha, err := planSHA(p)
	if err != nil {
		return PlanResult{}, err
	}
	n, err := r.store.AddPlanRevision(ctx, taskID, raw, sha)
	if err != nil {
		return PlanResult{}, err
	}
	if err := r.store.DeletePlanDraft(ctx, taskID); err != nil {
		return PlanResult{}, err
	}
	if r.Namer != nil && t.PlanName == "" {
		go r.namePlan(context.WithoutCancel(ctx), t, p)
	}
	if st.newest != nil && n > st.revision {
		r.recordCriteria(ctx, taskID, n, *st.newest, p)
		r.restartChildren(ctx, t, repo, n, p)
	}
	if st.newest == nil || n > st.revision {
		detail := map[string]any{"revision": n, "cards": len(p.Cards), "sha256": sha}
		r.record(ctx, taskID, "plan_revision", detail)
		r.timeline.RecordRow(ctx, taskID, EventPlanRevision, FactoryDecider, ViaFactoryd, detail)
	}
	gate, _, err := r.confirms(ctx, t, p)
	if err != nil {
		return PlanResult{}, err
	}
	r.noteFiled(taskID, PlanResult{Revision: n, SHA256: sha, Gate: gate})
	r.briefs.Reset(key)
	return PlanResult{Revision: n, SHA256: sha, Gate: gate}, nil
}

// planBriefKey, escalateBriefKey and delegateBriefKey are task id's keys
// in the tally of refused briefs: its planner's plan filing, its agent's
// escalate and its agent's delegate.
func planBriefKey(id string) string     { return "plan " + id }
func escalateBriefKey(id string) string { return "escalate " + id }
func delegateBriefKey(id string) string { return "delegate " + id }

// newBriefSession forgets task id's refused tries: a new session's
// writer starts its filings at the first try.
func (r *planning) newBriefSession(id string) {
	for _, key := range []string{planBriefKey(id), escalateBriefKey(id), delegateBriefKey(id)} {
		r.briefs.Reset(key)
	}
}

// Briefs is the tally of the model writers' refused tries, which the
// delegate hand-over counts in too (DelegationDeps.Tries).
func (r *planning) Briefs() *BriefTally { return &r.briefs }

// planNameBudget bounds one plan's naming, whole.
const planNameBudget = 2 * time.Minute

// namePlan names plan t from its first revision p, off the filing's
// path: the filing tool's answer has 30 seconds and naming may take minutes.
func (r *planning) namePlan(ctx context.Context, t kernel.Task, p Plan) {
	ctx, cancel := context.WithTimeout(ctx, planNameBudget)
	defer cancel()
	var outcome string
	if p.Spec != nil {
		outcome = p.Spec.Outcome
	}
	r.Namer.Name(ctx, t, CardTitle(t), outcome, p.Summary)
}

// planRevisions are plan task id's revisions 1 to n, revision i at
// index i-1, each read from the store unless read holds it already; a
// revision the store does not hold is an empty plan.
func (r *planning) planRevisions(ctx context.Context, id string, n int, read map[int]*Plan) ([]Plan, error) {
	out := make([]Plan, n)
	for i := range out {
		p, held := read[i+1]
		if !held {
			var err error
			if p, _, err = r.planAt(ctx, id, i+1); err != nil {
				return nil, err
			}
		}
		if p != nil {
			out[i] = *p
		}
	}
	return out, nil
}

// revisionFindings judges an amendment against the plan's revisions,
// revision i at index i-1, the last the one it changes (piece 10): an id
// never changes meaning, in any revision, so a changed criterion files
// under a new id that names the old one in replaces, and an id an earlier
// revision dropped comes back only with its old definition. A removed
// criterion's citation goes with it; the coverage rules carry that.
func revisionFindings(revisions []Plan, next Plan) []string {
	prev := map[string]bool{}
	if len(revisions) > 0 {
		for _, c := range revisions[len(revisions)-1].Criteria {
			prev[c.ID] = true
		}
	}
	var found []string
	for _, c := range next.Criteria {
		known := false
		for i := len(revisions) - 1; i >= 0; i-- {
			if slices.ContainsFunc(revisions[i].Criteria, func(e PlanCriterion) bool { return e.ID == c.ID && e != c }) {
				found = append(found, fmt.Sprintf("criterion %s: revision %d holds this id with another definition; a changed criterion files under a new id", c.ID, i+1))
				break
			}
			known = known || slices.Contains(revisions[i].Criteria, c)
		}
		// a criterion an earlier revision holds with this definition
		// carries its replaces marker as history, not as a replacement
		// it is making now
		if c.Replaces == "" || known {
			continue
		}
		if !prev[c.Replaces] {
			found = append(found, "criterion "+c.ID+": replaces "+c.Replaces+", an id the previous revision does not hold")
		}
	}
	return found
}

// recordCriteria writes the revision's records (the recording rule): one
// catch per criterion the revision adds, removes or revises under a new
// id, the churn join's old id, new id and time (piece 10).
func (r *planning) recordCriteria(ctx context.Context, taskID string, revision int, old, next Plan) {
	details := criteriaDelta(old, next)
	if len(details) == 0 {
		return
	}
	if _, err := r.store.PutPlanCatches(ctx, taskID, revision, CatchCriterion, FinderPlanner, details); err != nil {
		log.Printf("plan %s revision %d: its criteria records: %v", taskID, revision, err)
	}
}

// criteriaDelta is what next does to old's criteria, sorted: "<id>
// added", "<id> replaces <old>" for an id old holds, and "<id> removed".
func criteriaDelta(old, next Plan) []string {
	prev := map[string]bool{}
	for _, c := range old.Criteria {
		prev[c.ID] = true
	}
	held := map[string]bool{}
	for _, c := range next.Criteria {
		held[c.ID] = true
	}
	var details []string
	for _, c := range next.Criteria {
		switch {
		case prev[c.ID]:
		case c.Replaces != "" && prev[c.Replaces]:
			details = append(details, c.ID+" replaces "+c.Replaces)
		default:
			details = append(details, c.ID+" added")
		}
	}
	for id := range prev {
		if !held[id] && replacesNothing(next, id) {
			details = append(details, id+" removed")
		}
	}
	slices.Sort(details)
	return details
}

func replacesNothing(p Plan, id string) bool {
	for _, c := range p.Criteria {
		if c.Replaces == id {
			return false
		}
	}
	return true
}

// restartChildren runs the restart rules a new revision carries (piece
// 10) on each key's card (PlanWaits): the checks re-ran with the filing,
// every card that never started takes the new revision's brief, image,
// rung and size, with the line on the old card's work it starts from
// kept, one the new plan drops ends closed with its issue unless it merged
// (Finish leaves a merged card to its chain, which ends it done), a
// started open card the new plan drops (dropped) stops as for a replan,
// its work kept on its branch, a started card it keeps runs on, and a
// final card never reopens.
func (r *planning) restartChildren(ctx context.Context, t kernel.Task, repo kernel.Repo, revision int, p Plan) {
	cards, err := PlanWaits(ctx, r.store, t.ID)
	if err != nil {
		log.Printf("plan %s revision %d: restart its cards: %v", t.ID, revision, err)
		return
	}
	fork := r.forgejo.Fork(repo)
	byRef := map[string]kernel.Task{fromRef(t): t}
	for _, k := range cards {
		byRef[fromRef(k)] = k
	}
	revisions := map[int]*Plan{}
	edges := planEdges(p)
	order := planOrder(p, edges)
	place := map[string]int{}
	card := map[string]PlanCard{}
	for i, c := range order {
		place[c.Key] = i + 1
		card[c.Key] = c
	}
	issue := map[string]int64{}
	for _, k := range cards {
		issue[k.PlanKey] = k.IssueNumber
	}
	of := fmt.Sprintf("plan #%d", t.IssueNumber)
	for _, k := range cards {
		if kernel.Final(k.Status) {
			continue
		}
		c, ok := card[k.PlanKey]
		if k.PlanRevision > 0 {
			if drop, err := r.dropped(ctx, t.ID, k, p, revisions); err != nil {
				log.Printf("card %s: the plan's revision %d: %v", k.ID, revision, err)
			} else if drop {
				if _, err := r.stopForReplan(ctx, k, t, droppedReason(revision)); err != nil {
					log.Printf("card %s: the plan's revision %d drops it: %v", k.ID, revision, err)
				}
			}
			continue
		}
		if !ok {
			if err := r.Finish(ctx, k.ID, "closed", fmt.Sprintf("the plan's revision %d drops the card %s", revision, k.PlanKey)); err != nil {
				log.Printf("card %s: the plan's revision %d drops it: %v", k.ID, revision, err)
			}
			continue
		}
		var deps []Dependency
		for _, d := range dependsOn(order, edges, c.Key) {
			deps = append(deps, Dependency{Issue: issue[d], Key: d})
		}
		// the card's own branch is the old card's work it was filed on; a
		// read that fails rebriefs it without the line
		start := ""
		if from, named := byRef[c.From]; c.From != "" && named {
			switch _, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, taskBranch(k)); {
			case errors.Is(err, kernel.ErrNotFound):
				start = goneLine(from)
			case err != nil:
				log.Printf("card %s: the plan's revision %d rebriefs it without its start line: %v", k.ID, revision, err)
			default:
				start = workLine(from)
			}
		}
		body := r.untrusted(t, CardBody(c, p.Criteria, of, place[c.Key], len(order), k.Author, deps, start))
		if err := r.store.UpdatePlanCardBrief(ctx, k.ID, kernel.Task{Objective: r.untrusted(t, c.Title) + "\n\n" + body, Image: c.Image, Rung: c.Rung,
			Why: r.untrusted(t, c.Why), Summary: r.untrusted(t, c.Summary), BriefUnchecked: c.Unchecked}); err != nil {
			log.Printf("card %s: the plan's revision %d rebriefs it: %v", k.ID, revision, err)
		}
	}
}

// RequestPlan asks revision's questions of plan task taskID (the newest
// revision for 0; none yet answers PlanRef{}, as does the newest while a
// replan asked at it is pending). A revision that asks none
// files its cards (fileRevision) and the plan card ends done in the same
// step, as does one whose every answer keeps it as filed
// (ConfirmedByAnswers); one whose questions all carry other answers goes
// back to the planner; one with open questions posts the plan and waits
// for the writers' answers in Needs you: the plan's request names the revision,
// and the task waits on a human, its work slot freed. pin is the version
// the cards are filed under (0: the one in force).
func (r *planning) RequestPlan(ctx context.Context, taskID string, revision int, pin int64) (PlanRef, error) {
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return PlanRef{}, err
	}
	rev, ok, err := r.store.PlanRevision(ctx, taskID, revision)
	switch {
	case err != nil:
		return PlanRef{}, err
	case !ok && revision == 0:
		return PlanRef{}, nil
	case !ok:
		return PlanRef{}, terminalError("task %s has no plan revision %d", taskID, revision)
	}
	if revision == 0 {
		// a replan asked at the newest revision waits for its planner's
		step, pending, err := r.pendingReplan(ctx, t)
		if err != nil {
			return PlanRef{}, err
		}
		if pending && step.Revision >= rev.Revision {
			return PlanRef{}, nil
		}
	}
	var p Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		return PlanRef{}, terminalError("task %s: plan revision %d: %v", taskID, rev.Revision, err)
	}
	// the round's hold-outs are proposed before a question is stored, a
	// review model call: the questions, the confirmation and the zone then
	// reach Needs you as the plan waits
	if confirm, _, err := r.confirms(ctx, t, p); err != nil {
		return PlanRef{}, err
	} else if confirm {
		if err := r.askHoldouts(ctx, t, rev.Revision, p); err != nil {
			return PlanRef{}, err
		}
	}
	if err := r.AskQuestions(ctx, t, rev.Revision, p.Questions); err != nil {
		return PlanRef{}, err
	}
	if err := r.AskConfirmation(ctx, t, rev.Revision, p); err != nil {
		return PlanRef{}, err
	}
	ref := PlanRef{Revision: rev.Revision, SHA256: rev.SHA256}
	asked, err := r.store.PlanQuestions(ctx, taskID, rev.Revision)
	if err != nil {
		return PlanRef{}, err
	}
	open, err := r.store.OpenPlanQuestions(ctx, taskID, rev.Revision)
	switch {
	case err != nil:
		return PlanRef{}, err
	case len(asked) == 0:
		v, err := r.pinnedVersion(ctx, pin)
		if err != nil {
			return PlanRef{}, err
		}
		res, err := r.fileRevision(ctx, t, repo, v, rev)
		ref.Filed, ref.Refused = res.Issues, res.Refused
		return ref, err
	case open == 0:
		if ConfirmedByAnswers(asked) {
			v, err := r.pinnedVersion(ctx, pin)
			if err != nil {
				return PlanRef{}, err
			}
			res, err := r.fileRevision(ctx, t, repo, v, rev)
			ref.Filed, ref.Refused, ref.Confirmed = res.Issues, res.Refused, true
			return ref, err
		}
		ref.Answered = true
		return ref, nil
	}
	if ref.Comment, err = r.postPlan(ctx, t, repo, rev.Revision, p, nil); err != nil {
		return PlanRef{}, err
	}
	pending, err := r.store.ApprovalRequests(ctx, "pending")
	if err != nil {
		return PlanRef{}, err
	}
	want := PlanSpec{Revision: rev.Revision, SHA256: rev.SHA256}
	spec, err := json.Marshal(want)
	if err != nil {
		return PlanRef{}, err
	}
	if !slices.ContainsFunc(pending, func(a ApprovalRequest) bool {
		var have PlanSpec
		return a.Kind == ApprovalPlan && a.TaskID == taskID && json.Unmarshal(a.Spec, &have) == nil && have == want
	}) {
		id, err := r.store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalPlan, TaskID: taskID, Project: t.Repository, Spec: spec,
			Reason: PlanApprovalReason(rev.Revision, t.IssueNumber, len(p.Cards), open)})
		if err != nil {
			return PlanRef{}, err
		}
		r.record(ctx, taskID, "approval_requested", map[string]any{"approval": id, "revision": rev.Revision, "sha256": rev.SHA256})
		r.timeline.RecordRow(ctx, taskID, EventApprovalRequested, FactoryDecider, ViaFactoryd,
			map[string]any{"approval": id, "kind": ApprovalPlan, "revision": rev.Revision, "cards": len(p.Cards)})
	}
	if t.Status != "waiting-human" {
		if err := r.store.TransitionTask(ctx, taskID, []string{"queued", "running"}, "waiting-human"); err != nil {
			return PlanRef{}, terminalError("task %s is %s, cannot wait for its answers: %v", taskID, t.Status, err)
		}
		mirrorTaskState(ctx, r.forgejo, t, "waiting-human")
		pullQueued(ctx, r.store, r.cfg.Workflows, t.Repository)
	}
	return ref, nil
}

// askQuestions stores revision's questions of plan task t, sanitised as
// the plan's comment is (a clicked choice is posted as the member's
// comment), records one question_asked row each when it stored them, and
// writes them to the recording rule's ledger as the planner's catches: a
// self-attack question's catch carries the attack's kind (piece 5).
func (r *planning) AskQuestions(ctx context.Context, t kernel.Task, revision int, qs []PlanQuestion) error {
	if len(qs) == 0 {
		return nil
	}
	clean := func(text string) string { return r.asked(t, text) }
	asked := make([]PlanQuestion, len(qs))
	for i, q := range qs {
		asked[i] = PlanQuestion{Text: clean(q.Text), Choices: make([]string, len(q.Choices)), Origin: q.Origin,
			Recommended: clean(q.Recommended), Grounds: clean(q.Grounds)}
		for j, c := range q.Choices {
			asked[i].Choices[j] = clean(c)
		}
		for _, line := range q.Changes {
			asked[i].Changes = append(asked[i].Changes, clean(line))
		}
	}
	if inserted, err := r.store.PutPlanQuestions(ctx, t.ID, revision, asked); err != nil || !inserted {
		return err
	}
	var plain, attacks []string
	for _, q := range asked {
		if q.Origin == CatchSelfAttack {
			attacks = append(attacks, q.Text)
		} else {
			plain = append(plain, q.Text)
		}
	}
	if len(plain) > 0 {
		if _, err := r.store.PutPlanCatches(ctx, t.ID, revision, CatchQuestion, FinderPlanner, plain); err != nil {
			return err
		}
	}
	if len(attacks) > 0 {
		if _, err := r.store.PutPlanCatches(ctx, t.ID, revision, CatchSelfAttack, FinderPlanner, attacks); err != nil {
			return err
		}
	}
	for i, q := range asked {
		r.timeline.RecordRow(ctx, t.ID, EventQuestionAsked, FactoryDecider, ViaFactoryd, PlanAskRow(q, revision, i+1))
	}
	return nil
}

// asked is text of a plan's question as AskQuestions stores and shows it.
func (r *planning) asked(t kernel.Task, text string) string {
	return r.Scrub.String(r.untrusted(t, text))
}

// answeredQuestions are the questions humans answered on plan taskID up to
// revision, newest revision first and each text once, by its newest
// answer. A confirmation counts for revision alone: an older one confirmed
// a plan that changed since.
func (r *planning) answeredQuestions(ctx context.Context, taskID string, revision int) ([]PlanQuestion, error) {
	var out []PlanQuestion
	seen := map[string]bool{}
	for n := revision; n >= 1; n-- {
		qs, err := r.store.PlanQuestions(ctx, taskID, n)
		if err != nil {
			return nil, err
		}
		for _, q := range qs {
			if q.Answered() && !seen[q.Text] && (q.Kind != QuestionConfirmation || n == revision) {
				seen[q.Text] = true
				out = append(out, q)
			}
		}
	}
	return out, nil
}

// answeredText is the question of answered that a human already answered
// as plan t's question q, nil for none.
func (r *planning) answeredText(t kernel.Task, q PlanQuestion, answered []PlanQuestion) *PlanQuestion {
	text := r.asked(t, q.Text)
	if i := slices.IndexFunc(answered, func(a PlanQuestion) bool { return a.Kind != QuestionConfirmation && a.Text == text }); i >= 0 {
		return &answered[i]
	}
	return nil
}

// PlanQuestionRow is the question_asked row of question index of
// revision's open questions: its choices as offers, the planner's
// recommendation with its grounds.
func PlanQuestionRow(q PlanQuestion, revision, index int) map[string]any {
	row := map[string]any{"question": q.Text, "choices": q.Choices, "recommended": q.Recommended, "grounds": q.Grounds, "revision": revision, "index": index}
	if len(q.Changes) > 0 {
		row["changes"] = q.Changes
	}
	offers := make([]QuestionChoice, len(q.Choices))
	for j, c := range q.Choices {
		offers[j] = QuestionChoice{Value: c, Label: c}
	}
	if len(offers) > 0 {
		row["offers"] = offers
	}
	if q.Recommended != "" && q.Grounds != "" {
		row["recommendation"], row["recommended_by"] = q.Recommended+": "+q.Grounds, "the planner"
	}
	return row
}

// PlanAskRow is the question_asked row of question index (from 1) of plan
// revision revision, whose case keys on its words and the revision: a
// confirmation's or a question's.
func PlanAskRow(q PlanQuestion, revision, index int) map[string]any {
	if q.Kind == QuestionConfirmation {
		return ConfirmationRow(q, revision, index)
	}
	return PlanQuestionRow(q, revision, index)
}

// ConfirmationRow is the question_asked row of revision's confirmation q,
// asked as question index, with its why.
func ConfirmationRow(q PlanQuestion, revision, index int) map[string]any {
	return map[string]any{"question": q.Text, "why": planConfirmWhy, "revision": revision, "index": index, "kind": QuestionConfirmation}
}

// askConfirmation appends the confirmation question to revision's stored
// questions (the spec-intake concept, piece 5): the spec and the criteria
// shown to the members in Needs you, a confirm fixes the criteria, a
// revise with its words carries them to the next planner round, a comment
// on the issue starts one too. Asked until answered once, and again for a
// revision that changes the spec or a criterion (confirms). A plan
// without criteria carries no spec to confirm. A revision that reads as
// the newest confirmed one (an identical re-file) is asked too, and the
// factory answers it at once in the same filing: its ask row says so,
// which pokes no one, and its answer resolves the ask's case.
func (r *planning) AskConfirmation(ctx context.Context, t kernel.Task, revision int, p Plan) error {
	ask, same, err := r.confirms(ctx, t, p)
	switch {
	case err != nil:
		return err
	case same == revision:
		// confirmed already: by this filing's own answer, whose row an
		// earlier try may not have written, or by a human
		return r.confirmedRow(ctx, t, revision)
	case !ask && same == 0:
		return nil
	}
	q := PlanQuestion{Text: r.untrusted(t, ConfirmationQuestion(revision, p)), Kind: QuestionConfirmation}
	idx, inserted, err := r.store.PutPlanConfirmation(ctx, t.ID, revision, q)
	if err != nil {
		return err
	}
	answer := fmt.Sprintf("the same plan as revision %d, confirmed there", same)
	if inserted {
		asked := PlanAskRow(q, revision, idx)
		if same > 0 {
			asked["settled"] = answer
		}
		r.timeline.RecordRow(ctx, t.ID, EventQuestionAsked, FactoryDecider, ViaFactoryd, asked)
	}
	if same == 0 {
		return nil
	}
	if !inserted {
		// an activity retry: the ask stands, its answer may not
		if idx, _, err = r.store.ConfirmationIndex(ctx, t.ID, revision); err != nil {
			return err
		}
	}
	var stale ErrStalePlan
	switch err := storePlanAnswers(ctx, r.store, t.ID, revision, []PlanAnswer{{Idx: idx, Text: answer, Decision: DecisionConfirm}}, FactoryDecider); {
	case errors.As(err, &stale):
		return nil // a newer revision asks its own
	case err != nil && !errors.Is(err, ErrAnswered):
		return err
	}
	return r.confirmedRow(ctx, t, revision)
}

// confirmedRow writes the plan_question_answered row of revision's
// confirmation when factoryd answered it, keyed so that every try writes
// it once; a human's answer has the console's row.
func (r *planning) confirmedRow(ctx context.Context, t kernel.Task, revision int) error {
	idx, ok, err := r.store.ConfirmationIndex(ctx, t.ID, revision)
	if err != nil || !ok {
		return err
	}
	qs, err := r.store.PlanQuestions(ctx, t.ID, revision)
	if err != nil || idx > len(qs) || qs[idx-1].AnsweredBy != FactoryDecider {
		return err
	}
	return r.timeline.RecordFactRow(ctx, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: EventPlanQuestionAnswered,
		Actor: FactoryDecider, Via: ViaFactoryd, Detail: map[string]any{"revision": revision, "index": idx, "answer": qs[idx-1].Answer, "decision": DecisionConfirm},
		IdentityKey: IdentityKey(EventPlanQuestionAnswered, t.ID, strconv.Itoa(revision), strconv.Itoa(idx))})
}

// confirms reports whether plan p of task t asks the confirmation: it
// carries criteria, and no revision's confirmation was answered yet or p
// changes the spec or a criterion of the newest revision whose
// confirmation was. same is that revision when p reads as it does
// (samePlanText): its confirmation stands for p, which asks none.
func (r *planning) confirms(ctx context.Context, t kernel.Task, p Plan) (ask bool, same int, err error) {
	if len(p.Criteria) == 0 {
		return false, 0, nil
	}
	confirmed, ok, err := r.store.PlanConfirmed(ctx, t.ID)
	if err != nil || !ok || confirmed < 1 {
		return err == nil && !ok, 0, err
	}
	prev, _, err := r.planAt(ctx, t.ID, confirmed)
	switch {
	case err != nil || prev == nil:
		return false, 0, err
	case samePlanText(*prev, p):
		return false, confirmed, nil
	}
	return specChanged(*prev, p), 0, nil
}

// samePlanText tells whether a and b read alike: equal once every text
// field is trimmed and its runs of whitespace folded to one space.
func samePlanText(a, b Plan) bool {
	fa, errA := foldedPlan(a)
	fb, errB := foldedPlan(b)
	return errA == nil && errB == nil && reflect.DeepEqual(fa, fb)
}

// foldedPlan is p as its JSON values, every string trimmed and its runs
// of whitespace folded to one space.
func foldedPlan(p Plan) (any, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	var fold func(v any) any
	fold = func(v any) any {
		switch v := v.(type) {
		case string:
			return strings.Join(strings.Fields(v), " ")
		case []any:
			for i := range v {
				v[i] = fold(v[i])
			}
		case map[string]any:
			for k := range v {
				v[k] = fold(v[k])
			}
		}
		return v
	}
	return fold(v), nil
}

// specChanged tells whether next changes prev's spec, its outcome or its
// glossary, or a criterion, compared by value: revisions apart may hold
// one id with two definitions.
func specChanged(prev, next Plan) bool {
	a, b := cmp.Or(prev.Spec, &Spec{}), cmp.Or(next.Spec, &Spec{})
	if a.Outcome != b.Outcome || !slices.Equal(a.Glossary, b.Glossary) || len(prev.Criteria) != len(next.Criteria) {
		return true
	}
	held := map[string]PlanCriterion{}
	for _, c := range prev.Criteria {
		held[c.ID] = c
	}
	for _, c := range next.Criteria {
		if was, ok := held[c.ID]; !ok || was != c {
			return true
		}
	}
	return false
}

// ConfirmationQuestion is the confirmation question's text: what an
// answer does, the spec inline, the criteria by id and kind, the outline
// later rounds plan, and where the whole plan reads.
func ConfirmationQuestion(revision int, p Plan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Confirmation of the spec and the criteria of plan revision %d: Confirm the plan fixes the spec and the criteria; Ask for changes sends your words to the next planner round. The criteria are fixed only when this is confirmed.",
		revision)
	if p.Spec != nil {
		if o := strings.TrimSpace(p.Spec.Outcome); o != "" {
			fmt.Fprintf(&b, "\nOutcome: %s", o)
		}
		if len(p.Spec.Glossary) > 0 {
			fmt.Fprintf(&b, "\nGlossary: %s", strings.Join(p.Spec.Glossary, "; "))
		}
	}
	ids := make([]string, len(p.Criteria))
	for i, c := range p.Criteria {
		ids[i] = c.ID + " (" + c.Kind + ")"
	}
	fmt.Fprintf(&b, "\nCriteria: %s.", strings.Join(ids, ", "))
	if laterRounds(p) {
		fmt.Fprintf(&b, "\nStill to plan, in later rounds: %s.", strings.Join(p.Outline, "; "))
	}
	b.WriteString("\nThe whole plan is in the plan's comment on this issue.")
	return b.String()
}

// postPlan puts revision's comment on the plan's issue, sanitised, with
// the cards' issues once filed (putMarked).
func (r *planning) postPlan(ctx context.Context, t kernel.Task, repo kernel.Repo, revision int, p Plan, issues map[string]int64) (int64, error) {
	return r.putMarked(ctx, t, repo, planMarker(t.ID, revision), planComment(revision, p, issues))
}

// putMarked puts text on t's issue, sanitised, under marker: it edits the
// bot's comment the marker finds, or posts it, and answers its id.
func (r *planning) putMarked(ctx context.Context, t kernel.Task, repo kernel.Repo, marker, text string) (int64, error) {
	body := r.Scrub.String(r.untrusted(t, text)) + "\n" + marker
	have, err := r.forgejo.ListIssueComments(ctx, repo.Owner, repo.Name, t.IssueNumber)
	if err != nil {
		return 0, err
	}
	for _, c := range have {
		if c.Author == r.forgejo.BotUser && strings.Contains(c.Body, marker) {
			if c.Body == body {
				return c.ID, nil
			}
			return c.ID, r.forgejo.EditIssueComment(ctx, repo.Owner, repo.Name, c.ID, body)
		}
	}
	return r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, body)
}

// planFaceComment is the face of plan case c on the plan's issue: one
// comment per revision, under its own marker, which names the revision's
// questions at the human and c's, each with the answer its face suggests
// and the grounds (a faced one's as its face row holds it, c's as row
// asks it), and ends with next. The revision's first face posts it, each
// later one edits it, so a face that runs again writes no second one. It
// answers the comment's id.
func (r *planning) planFaceComment(ctx context.Context, t kernel.Task, repo kernel.Repo, c Case, row map[string]any, next string) (int64, error) {
	revision, _ := toInt(c.Facts["revision"])
	open, err := r.store.OpenCasesOf(ctx, t.ID)
	if err != nil {
		return 0, err
	}
	asked, err := r.store.TaskEventsOfKind(ctx, t.ID, EventQuestionAsked, 200)
	if err != nil {
		return 0, err
	}
	suggested := func(detail map[string]any) string {
		line := suggestion(detail, offersOf(detail["offers"]))
		if line == "" {
			return ""
		}
		if grounds, _ := detail["recommendation"].(string); grounds != "" {
			line = strings.TrimSuffix(line, ".") + ": " + grounds
		}
		return "   " + line + "\n"
	}
	recs := map[int64]string{c.ID: suggested(row)}
	for _, e := range asked { // newest first: a case's face row
		id, _ := toInt(e.Detail["case_id"])
		if _, done := recs[int64(id)]; done || e.Detail["case_kind"] == nil {
			continue
		}
		recs[int64(id)] = suggested(e.Detail)
	}
	listed := slices.DeleteFunc(open, func(k Case) bool {
		rev, _ := toInt(k.Facts["revision"])
		return !planAsk(k) || rev != revision || k.Status != CaseAtHuman && k.ID != c.ID
	})
	if !slices.ContainsFunc(listed, func(k Case) bool { return k.ID == c.ID }) {
		listed = append(listed, c)
	}
	index := func(k Case) int { n, _ := toInt(k.Facts["index"]); return n }
	slices.SortFunc(listed, func(a, b Case) int { return cmp.Compare(index(a), index(b)) })
	var b strings.Builder
	fmt.Fprintf(&b, "Revision %d of the plan waits for the humans' answers in Needs you on the factory console.\n\n", revision)
	for _, k := range listed {
		question, _ := k.Facts["question"].(string)
		fmt.Fprintf(&b, "%d. %s\n%s", index(k), FirstLine(cmp.Or(question, k.Problem)), recs[k.ID])
	}
	b.WriteString("\n" + next)
	return r.putMarked(ctx, t, repo, fmt.Sprintf("<!-- factoryd questions of plan %s revision %d -->", t.ID, revision), b.String())
}

// stepFiling marks the start of a revision's filing: its cards file from
// there, and a run again under the same replan completes it. The newest
// one names the newest revision that filed.
const stepFiling = "filing"

// fileRevision files the cards of plan task t's revision rev, which asks
// no question, under version v, once however often it runs: until its
// filing started with no replan asked since (stepFiling), it judges the
// revision again, the replan rules against the plan's record as it stands
// now included (a finding refuses the filing, the planner gets it); files
// each card of its round in topological order on the direct track at
// main's head, with the card's author as the cards' (plans do not nest:
// the children are direct cards); records the edges in Forgejo and
// task_deps; puts every card's issue into the plan's comment; for a
// replan, records it, which ends the replan; and takes off main the merged
// cards the revision names in take_off_main (revertTakenOff). Its result
// and children_created hold the issues of the round's cards.
func (r *planning) fileRevision(ctx context.Context, t kernel.Task, repo kernel.Repo, v policy.Version, rev PlanRevision) (ChildrenResult, error) {
	revision := rev.Revision
	shape, process, err := planShape(v, t)
	if err != nil {
		return ChildrenResult{}, err
	}
	p, findings := readPlan("```json\n"+string(rev.Plan)+"\n```", shape, v.Document.Limits, projectPins(r.cfg.Policy(), t.Repository))
	// a card may have ended or merged since the revision was stored: it is
	// judged again, as at its storing; once its filing started under this
	// replan, it passed every check, its own cards are in the record, and
	// it goes on
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return ChildrenResult{}, fmt.Errorf("the timeline of %s: %w", t.ID, err)
	}
	if n, started := openRevision(tl, stepFiling, stepReplan); started && n == revision {
		findings = nil
	} else {
		st, err := r.replanState(ctx, t, tl, revision)
		if err != nil {
			return ChildrenResult{}, err
		}
		findings = append(findings, replanFindings(st, p)...)
	}
	if len(findings) > 0 {
		note := fmt.Sprintf("revision %d files no cards. The planner was told:\n\n%s", revision, "- "+strings.Join(findings, "\n- "))
		r.commentOnce(ctx, t, repo, t.IssueNumber, textutil.Capitalize(r.untrusted(t, note)))
		r.record(ctx, t.ID, "plan_refused", map[string]any{"revision": revision, "findings": findings})
		return ChildrenResult{Refused: findings}, nil
	}
	step, pending, err := r.pendingReplan(ctx, t)
	if err != nil {
		return ChildrenResult{}, err
	}
	old, err := r.oldCardsOf(ctx, t, step, pending)
	if err != nil {
		return ChildrenResult{}, err
	}
	if _, err := r.timeline.AppendOnceFor(ctx, t.ID, stepFiling, revision, map[string]any{"revision": revision}, stepReplan); err != nil {
		return ChildrenResult{}, fmt.Errorf("record %s: %w", stepFiling, err)
	}
	author := cmp.Or(t.Author, r.forgejo.BotUser)
	cards, err := r.fileChildren(ctx, t, repo, v, process, fmt.Sprintf("plan #%d", t.IssueNumber), p, author, t.AuthorWriter, revision, step.Origin, old)
	if err != nil {
		return ChildrenResult{}, err
	}
	round := map[string]bool{}
	for _, c := range roundCards(p) {
		round[c.Key] = true
	}
	byKey := map[string]int64{}
	var issues []int64
	for _, c := range cards {
		byKey[c.PlanKey] = c.IssueNumber
		if round[c.PlanKey] {
			issues = append(issues, c.IssueNumber)
		}
	}
	if _, err := r.postPlan(ctx, t, repo, revision, p, byKey); err != nil {
		return ChildrenResult{}, err
	}
	r.record(ctx, t.ID, "children_created", map[string]any{"revision": revision, "by": author, "issues": issues})
	if pending {
		if err := r.recordReplan(ctx, t, repo, revision, p, step, byKey); err != nil {
			return ChildrenResult{}, err
		}
	}
	if err := r.revertTakenOff(ctx, t, repo, revision, p); err != nil {
		return ChildrenResult{}, err
	}
	return ChildrenResult{Issues: issues}, nil
}

// revertTakenOff takes off main the merged cards of plan task t that
// revision n, p, names in take_off_main and that are still on main; the
// revision's findings let it name no other card. A filing run again finds
// the revert's own pause and goes on with it. A refusal is told on the
// plan, and the cards stay on main.
func (r *planning) revertTakenOff(ctx context.Context, t kernel.Task, repo kernel.Repo, n int, p Plan) error {
	if len(p.TakeOffMain) == 0 {
		return nil
	}
	cards, err := PlanWaits(ctx, r.store, t.ID)
	if err != nil {
		return err
	}
	var dropped []kernel.Task
	var refs, whys []string
	for _, k := range onMain(cards) {
		if slices.Contains(p.TakeOffMain, k.PlanKey) {
			dropped = append(dropped, k)
			refs = append(refs, p.TakeOffLine(fmt.Sprintf("#%d", k.IssueNumber), k.PlanKey))
			whys = append(whys, p.TakeOffLine(k.PlanKey, k.PlanKey))
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	stopBeats := beatUntilDone(ctx, "revert")
	_, err = r.RevertGroup(ctx, t, dropped, fmt.Sprintf("plan revision %d drops them: %s", n, strings.Join(whys, "; ")))
	stopBeats()
	var no ErrNoReplan
	if !errors.As(err, &no) {
		return err
	}
	stay := "they stay"
	if len(dropped) == 1 {
		stay = "it stays"
	}
	r.commentOnce(ctx, t, repo, t.IssueNumber, fmt.Sprintf("Revision %d drops %s (%s), and %s on main. %s",
		n, textutil.Plural(len(dropped), "merged card", "merged cards"), strings.Join(refs, "; "), stay, no))
	return nil
}

// fileChildren files p's cards of task t, its process's, the cards of
// of (plan #n), in topological order as task rows queued on the direct
// track with no base stamp, so a card's first session starts at main's
// head as it is then, after the cards it depends on merged, and bot
// issues found by their markers or filed,
// records the edges in Forgejo and task_deps, then starts each under the
// work bound, where a card waits for the cards it depends on (plans do not
// nest: a plan's card is never a plan). A card cut into successors whose
// chain ends done or merged delivered its work: an edge on it is met, so
// none is recorded, and the issue names the successor. approver authors
// the cards, with writer as its standing: a plan's are its card's, whose
// spec an outside account may have written; the cards in filing order. A
// card whose from
// names one of old, the plan's record (oldCards), starts from its work,
// unless a row of its key started or ended: it files at the old card's
// base, and its branch is the old card's before its issue exists; an old
// card whose branch is gone leaves it to start from main. One whose old
// card was taken off main starts from main too and lands that work again
// from its merge in main's history (againLine). A card of an earlier round
// is merged: its row in old stands for it, and nothing is filed, recorded
// or started for it. The filing that gives a card of the round its issue
// records its plan_replanned row (PlanFilingFact) — the card's issue and
// key, the revision, the filing's origin and its round — before the issue
// is stored: a retry that fails
// anywhere in the moment runs it again and the row's identity holds it to
// one, and a card that already holds its issue — kept by this filing, or
// filed before the rows were — records none, so a legacy card stays
// unknown. A human card's moment comes before its row: the row and its
// ask land with the issue's number, in one transaction.
func (r *planning) fileChildren(ctx context.Context, t kernel.Task, repo kernel.Repo, v policy.Version, process, of string, p Plan, approver string, writer bool, revision int, origin string, old []kernel.Task) ([]kernel.Task, error) {
	edges := planEdges(p)
	order := planOrder(p, edges)
	_, project, _ := v.ProjectOf(t.Repository)
	direct, ok := v.Processes[process].Tracks.Track(policy.TrackDirect)
	if !ok || direct.Class == "" {
		return nil, terminalError("task %s: process %q has no direct track in configuration version %d", t.ID, process, v.ID)
	}
	byRef, rows := map[string]kernel.Task{}, map[string]kernel.Task{}
	for _, k := range old {
		byRef[fromRef(k)] = k
		if k.PlanKey != "" {
			rows[k.PlanKey] = k
		}
	}
	fork := r.forgejo.Fork(repo)
	cards := map[string]kernel.Task{}
	on := map[string]Dependency{} // each key's dependency, read once
	var all []webhookIssue
	for i, c := range order {
		if c.Round < p.Round {
			row, ok := rows[c.Key]
			if !ok {
				return nil, terminalError("card %s of round %d has no task", c.Key, c.Round)
			}
			cards[c.Key] = row
			continue
		}
		var deps []Dependency
		for _, d := range dependsOn(order, edges, c.Key) {
			dep, read := on[d]
			if !read {
				k := cards[d]
				dep = Dependency{TaskID: k.ID, Issue: k.IssueNumber, Key: d}
				end, ok, err := ThroughSuccessors(ctx, r.store, k)
				if err != nil {
					return nil, err
				}
				if ok && end.ID != k.ID && (end.Status == "done" || end.Status == "merged") {
					dep.DeliveredBy = end.IssueNumber
				}
				on[d] = dep
			}
			deps = append(deps, dep)
		}
		title := r.untrusted(t, c.Title)
		// a row of the key that started or ended runs on its own work; one
		// that never started is copied to again, which keeps a branch a
		// filing already put there
		base, start := "", ""
		from, continues := byRef[c.From]
		if row, filed := rows[c.Key]; c.From == "" || filed && (row.PlanRevision > 0 || kernel.Final(row.Status)) {
			continues = false
		}
		// a card that names the card it replaces inherits its raises, its
		// branch gone or not
		inherits := continues
		switch {
		case continues && from.RevertedAt != nil:
			start, continues = againLine(from), false
		case continues:
			switch _, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, taskBranch(from)); {
			case errors.Is(err, kernel.ErrNotFound):
				start, continues = goneLine(from), false
			case err != nil:
				return nil, fmt.Errorf("branch head of %s: %w", from.ID, err)
			default:
				base, start = from.SHA, workLine(from)
			}
		}
		body := r.untrusted(t, CardBody(c, p.Criteria, of, i+1, len(order), approver, deps, start))
		row := kernel.Task{ID: kernel.NewTaskID(), Priority: t.Priority, RiskClass: "standard",
			BudgetEUR: policy.CardBudget(v.Document.Budget, project.Budget, policy.TrackDirect, 0), Status: "queued",
			Track: policy.TrackDirect, RequiredCapabilities: []string{direct.Class}, SHA: base, Process: process,
			Objective: title + "\n\n" + body, Repository: t.Repository, Kind: "agent", Source: SourcePlan, Parent: t.ID, PlanKey: c.Key,
			Rung: c.Rung, Image: cardImage(c.Image), Author: approver, AuthorWriter: writer,
			Why: r.untrusted(t, c.Why), Summary: r.untrusted(t, c.Summary), BriefUnchecked: c.Unchecked}
		if inherits {
			row.Usage.RaisedSessions, row.Usage.RaisedTime = from.Usage.RaisedSessions, from.Usage.RaisedTime
			if ceiling := CardCeiling(v.Document, project); from.CeilingEUR > ceiling {
				row.CeilingEUR = from.CeilingEUR
			}
		}
		human := workflowOnly(c.Directories)
		if human {
			continues, inherits = false, false
			row.Kind, row.Status, row.Track, row.Process, row.RequiredCapabilities, row.SHA = "human", HumanCardStatus(row.Source), "", "", nil, ""
			row.Usage, row.CeilingEUR = kernel.TaskUsage{}, 0
		}
		labels := []string{LabelAgent, "state/queued"}
		if human {
			labels = []string{LabelHuman, "state/" + row.Status}
		}
		// file is the moment the card's filing is: its issue, found by its
		// marker or filed, its plan_replanned row and its labels, before the
		// issue is stored: a retry that fails here or later leaves the issue
		// unstored, runs the moment again and the row's identity holds it to one
		file := func() (int64, error) {
			marker := cardMarker(t.ID, c.Key)
			if all == nil {
				var err error
				if all, err = r.forgejo.Issues(ctx, repo.Owner, repo.Name); err != nil {
					return 0, err
				}
			}
			var number int64
			if i := slices.IndexFunc(all, func(is webhookIssue) bool {
				return is.Poster.UserName == r.forgejo.BotUser && strings.Contains(is.Body, marker)
			}); i >= 0 {
				number = all[i].Index
			} else {
				ref, err := r.forgejo.CreateIssue(ctx, repo.Owner, repo.Name, title, IssueText(BriefText{Why: row.Why, Summary: row.Summary, Body: body})+"\n\n"+marker)
				if err != nil {
					return 0, err
				}
				number = ref.Number
			}
			fact := PlanFilingFact{Plan: t.ID, Revision: revision, Origin: origin, Card: number, Key: c.Key}
			var extra map[string]any
			if c.Round > 0 {
				extra = map[string]any{"round": c.Round}
			}
			if err := r.timeline.RecordFactRow(ctx, fact.Event(t.Repository, number, extra)); err != nil {
				return 0, fmt.Errorf("card %s: record its filing row: %w", c.Key, err)
			}
			return number, r.forgejo.ReplaceIssueLabels(ctx, repo.Owner, repo.Name, number, labels)
		}
		var card kernel.Task
		var err error
		fresh := false
		if human {
			// the issue first: the card's row and its ask land with its
			// number, in one transaction
			if _, filed := rows[c.Key]; !filed {
				row.IssueNumber, err = file()
			}
			if err == nil {
				card, fresh, err = r.store.CreateHumanCard(ctx, row, PlanHumanAsk(t, title))
			}
		} else {
			card, err = r.store.CreatePlanCard(ctx, row)
		}
		if err != nil {
			return nil, err
		}
		// the branch is in place before the issue, whose label event can
		// start the card
		if continues {
			if _, err := r.ContinueBranch(ctx, from, card); err != nil {
				return nil, fmt.Errorf("card %s: continue the branch of %s: %w", c.Key, from.ID, err)
			}
		}
		// the card's dependencies are stored before its issue exists: the
		// issue's label event can start it, and the start must find them
		var ids []string
		for _, d := range deps {
			if d.DeliveredBy == 0 {
				ids = append(ids, d.TaskID)
			}
		}
		if len(ids) > 0 {
			if err := r.store.AddTaskDeps(ctx, card.ID, ids); err != nil {
				return nil, err
			}
		}
		if card.IssueNumber == 0 {
			if card.IssueNumber, err = file(); err != nil {
				return nil, err
			}
			if err := r.store.SetTaskIssue(ctx, card.ID, card.IssueNumber); err != nil {
				return nil, err
			}
			fresh = true
		}
		if fresh {
			r.timeline.recordEvent(ctx, card.ID, EventCardCreated, map[string]any{"by": approver, "issue": card.IssueNumber, "plan": t.ID, "track": policy.TrackDirect, "budget_eur": card.BudgetEUR})
			if inherits {
				r.recordInherited(ctx, from, card)
			}
		}
		cards[c.Key] = card
	}
	for _, c := range order {
		if c.Round < p.Round || len(edges[c.Key]) == 0 {
			continue
		}
		child := cards[c.Key]
		have, err := r.forgejo.IssueDependencies(ctx, repo.Owner, repo.Name, child.IssueNumber)
		if err != nil {
			return nil, err
		}
		for _, d := range dependsOn(order, edges, c.Key) {
			if dep := on[d]; dep.DeliveredBy == 0 && !dependsOnIssue(have, repo, dep.Issue) {
				if err := r.forgejo.AddIssueDependency(ctx, repo, child.IssueNumber, dep.Issue); err != nil {
					return nil, err
				}
			}
		}
	}
	out := make([]kernel.Task, len(order))
	for i, c := range order {
		out[i] = cards[c.Key]
		if out[i].Status != "queued" {
			continue // a card an earlier filing of the plan left
		}
		if err := r.cfg.Workflows.Start(ctx, out[i].ID); err != nil {
			// the heal pass's pull starts it
			log.Printf("task %s: start card %s of %s: %v", t.ID, out[i].ID, of, err)
		}
	}
	return out, nil
}

// recordInherited records the raises card took over from old card from,
// when it holds any: a card_extended row that is no pool draw.
func (r *planning) recordInherited(ctx context.Context, from, card kernel.Task) {
	if u := card.Usage; u.RaisedSessions > 0 || u.RaisedTime > 0 || card.CeilingEUR > 0 {
		r.timeline.recordEvent(ctx, card.ID, EventCardExtended, map[string]any{"inherited_from": from.ID, "inherited_issue": from.IssueNumber, "pool": false,
			"sessions": u.RaisedSessions, "agent_time_s": int64(u.RaisedTime / time.Second),
			"amount_eur": 0.0, "ceiling_eur": card.CeilingEUR})
	}
}

// EditIssueComment replaces comment id's body.
func (f *Forgejo) EditIssueComment(ctx context.Context, owner, repo string, id int64, body string) error {
	payload, err := json.Marshal(map[string]any{"body": body})
	if err != nil {
		return err
	}
	_, err = f.call(ctx, http.MethodPatch, fmt.Sprintf("/api/v1/repos/%s/%s/issues/comments/%d", owner, repo, id), payload, http.StatusOK)
	return err
}

// IssueDependency is an issue another issue depends on: its repository,
// which Forgejo lets differ from the dependent's, its number and its state,
// open or closed.
type IssueDependency struct {
	Repo   kernel.Repo
	Number int64
	State  string
}

// IssueDependencies are the issues issue number of owner/repo depends on
// (Forgejo's blocking dependencies), all pages. A dependency whose answer
// names no repository is of owner/repo.
func (f *Forgejo) IssueDependencies(ctx context.Context, owner, repo string, number int64) ([]IssueDependency, error) {
	deps, err := GetPages[struct {
		Number     int64  `json:"number"`
		State      string `json:"state"`
		Repository struct {
			Owner string `json:"owner"`
			Name  string `json:"name"`
		} `json:"repository"`
	}](ctx, f.call, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/dependencies?", owner, repo, number))
	if err != nil {
		return nil, err
	}
	out := make([]IssueDependency, 0, len(deps))
	for _, d := range deps {
		dep := IssueDependency{Repo: kernel.Repo{Owner: owner, Name: repo}, Number: d.Number, State: d.State}
		if d.Repository.Owner != "" && d.Repository.Name != "" {
			dep.Repo = kernel.Repo{Owner: d.Repository.Owner, Name: d.Repository.Name}
		}
		out = append(out, dep)
	}
	return out, nil
}

// dependsOnIssue tells whether deps hold issue number of repo.
func dependsOnIssue(deps []IssueDependency, repo kernel.Repo, number int64) bool {
	return slices.ContainsFunc(deps, func(d IssueDependency) bool { return d.Repo == repo && d.Number == number })
}

// AddIssueDependency makes issue number of repo depend on issue dependency
// of the same repository (swagger issueCreateIssueDependencies).
func (f *Forgejo) AddIssueDependency(ctx context.Context, repo kernel.Repo, number, dependency int64) error {
	payload, err := json.Marshal(map[string]any{"owner": repo.Owner, "repo": repo.Name, "index": dependency})
	if err != nil {
		return err
	}
	_, err = f.call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/dependencies", repo.Owner, repo.Name, number), payload, http.StatusCreated)
	return err
}

// SetIssueDependency makes issue number of repo depend on issue
// dependency, or with remove no longer, as the bot; an issue already as
// asked is left alone, so a retry or a change made in Forgejo fails
// nothing.
func (f *Forgejo) SetIssueDependency(ctx context.Context, repo kernel.Repo, number, dependency int64, remove bool) error {
	have, err := f.IssueDependencies(ctx, repo.Owner, repo.Name, number)
	if err != nil {
		return err
	}
	has := dependsOnIssue(have, repo, dependency)
	switch {
	case has && !remove, !has && remove:
		return nil
	case !remove:
		return f.AddIssueDependency(ctx, repo, number, dependency)
	}
	return f.RemoveIssueDependency(ctx, repo, number, IssueDependency{Repo: repo, Number: dependency})
}

// RemoveIssueDependency drops issue number of repo's dependency dep, named
// by its own repository (swagger issueRemoveIssueDependencies says 200,
// where the add answers 201, so any 2xx).
func (f *Forgejo) RemoveIssueDependency(ctx context.Context, repo kernel.Repo, number int64, dep IssueDependency) error {
	payload, err := json.Marshal(map[string]any{"owner": dep.Repo.Owner, "repo": dep.Repo.Name, "index": dep.Number})
	if err != nil {
		return err
	}
	_, err = f.call(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/dependencies", repo.Owner, repo.Name, number), payload, anySuccess)
	return err
}
