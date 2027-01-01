package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go.temporal.io/sdk/activity"
	"log"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// The recording rule's first catch kinds (the spec-intake concept,
// roadmap 285): a question's finder is the planner. A self-attack
// question's catch kind is its origin (piece 5).
const (
	CatchQuestion   = "question"
	CatchSelfAttack = "self_attack"
	CatchCriterion  = "criterion"
)

// The plan's caps: a card's directories and acceptance items, and the
// questions.
const (
	maxCardDirs       = 10
	MaxCardAcceptance = policy.MaxCardAcceptance
	maxQuestions      = 5
)

// PlanApprovalReason is the reason of the plan approval of revision of
// issue's plan, its cards, while open questions wait for their answers.
func PlanApprovalReason(revision int, issue int64, cards, open int) string {
	return fmt.Sprintf("plan revision %d of issue #%d, %d cards, waits for %d answers", revision, issue, cards, open)
}

// maxPlanEcho bounds the last message a planner answered without a plan,
// as its next session's finding.
const maxPlanEcho = 2000

// ChildrenResult is the cards a plan's revision filed, or why it filed
// none.
type ChildrenResult struct {
	Issues  []int64
	Refused []string
}

var (
	cardKey = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	// suitePath admits a suite bash check test runs: a package path, never
	// a flag, whose first segment holds a dot only as the whole segment, so
	// go test reads no ... or import path beyond the repository.
	suitePath      = regexp.MustCompile(`^(\.|[A-Za-z0-9_][A-Za-z0-9_-]*)(/[A-Za-z0-9_./-]*)?$`)
	roles          = []string{kernel.RoleFoundation, kernel.RoleFeature, kernel.RoleIntegration}
	criterionKinds = []string{plans.CriterionTest, plans.CriterionInvariant, plans.CriterionJudgement, plans.CriterionHuman}
)

// deployOwnerFinding is the finding on a plan whose spec deploys and whose
// cards own no deploy/.
const deployOwnerFinding = "plan: the spec deploys, and no card has deploy/ in its directories. Add deploy/ to the directories of one card, " +
	"and name in its brief each change to the manifests under deploy/, such as a Secret, an environment variable, a volume or a Service"

// deployOwner is the key of p's first card whose directories hold deploy/
// or a path under it, "" when none does.
func deployOwner(p plans.Plan) string {
	for _, c := range p.Cards {
		for _, d := range c.Directories {
			if d = path.Clean("/" + d); d == "/deploy" || strings.HasPrefix(d, "/deploy/") {
				return c.Key
			}
		}
	}
	return ""
}

// judgePlan judges p against the process's plan shape, the pinned limits
// and the project's image pins (nil: none): p with its images normalised,
// and one line per finding, none for a valid plan. The checks read the
// cards of the stage p cuts (stageCards). The cards of earlier stages are
// settled: only the key duplicates, the keys a card depends on, the cycle,
// the criteria every card cites and the deploy owner read them too.
// take_off_main is replanFindings' to judge.
func judgePlan(p plans.Plan, shape policy.PlanShape, limits policy.Limits, pins map[string]policy.ImagePin) (plans.Plan, []string) {
	return judgePlanWith(p, shape, limits, pins, "")
}

// judgePlanWith is judgePlan with delta the key of a delta card that joins
// the stage: the card may depend on the integration card the stage
// already holds.
func judgePlanWith(p plans.Plan, shape policy.PlanShape, limits policy.Limits, pins map[string]policy.ImagePin, delta string) (plans.Plan, []string) {
	out := cardsFindings(stageCards(p), limits, pins)
	for i := range p.Cards {
		p.Cards[i].Image = cardImage(p.Cards[i].Image)
	}
	for _, c := range p.Criteria {
		out = append(out, criterionFindings(c)...)
	}
	return p, slices.Concat(out, specFindings(p, shape), planSetFindings(p, shape, delta))
}

// cardsFindings are the findings on cards, one filing's whole, that read
// each card alone: its key, then cardFindings and its brief's presence.
func cardsFindings(cards []plans.PlanCard, limits policy.Limits, pins map[string]policy.ImagePin) []string {
	var out []string
	for i, c := range cards {
		if !cardKey.MatchString(c.Key) {
			out = append(out, fmt.Sprintf("plan: card %d: key %q: lowercase letters, digits and dashes, 2 to 32", i+1, c.Key))
		}
	}
	for _, c := range cards {
		out = append(out, cardFindings(c, limits, pins)...)
		if utf8.RuneCountInString(c.Brief) == 0 {
			out = append(out, "plan: card "+c.Key+" has no brief: write it")
		}
	}
	return out
}

// planSetFindings are the findings on p that read its parts together:
// the stage's card count, a key used twice, the stage's foundation and
// integration cards, the dependencies and their cycle, the deploy owner,
// the criteria as a set and their citations, the stages and the
// questions. delta is the key of a delta card that may depend on the
// integration card.
func planSetFindings(p plans.Plan, shape policy.PlanShape, delta string) []string {
	stage := stageCards(p)
	first := stageIndex(p, p.Stage) <= 0
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf("plan: "+format, args...)) }
	switch n := len(stage); {
	case !first && (n < 1 || n > shape.MaxCards):
		add("%d cards; a later stage files 1 to %d", n, shape.MaxCards)
	case first && (n < shape.Minimum() || n > shape.MaxCards):
		add("%d cards; this process allows %d to %d", n, shape.Minimum(), shape.MaxCards)
	}
	keys := map[string]int{}
	stageOf := map[string]string{}
	for _, c := range p.Cards {
		if keys[c.Key]++; keys[c.Key] == 2 {
			add("card key %s is used twice", c.Key)
		}
		stageOf[c.Key] = c.Stage
	}
	foundation, integration := plans.CardsOf(stage, kernel.RoleFoundation), plans.CardsOf(stage, kernel.RoleIntegration)
	switch {
	case !shape.Foundation:
	case !first && len(foundation) > 1:
		add("%d cards with role foundation; a later stage wants at most one", len(foundation))
	case first && len(stage) > 1 && len(foundation) != 1:
		add("%d cards with role foundation; the process wants exactly one", len(foundation))
	}
	if shape.Integration && len(integration) != 1 {
		add("%d cards with role integration; the process wants exactly one", len(integration))
	}
	for _, c := range stage {
		for _, d := range c.DependsOn {
			switch {
			case d == c.Key:
			case keys[d] == 0:
				add("card %s: depends on %q, which is no card of the plan", c.Key, d)
			case stageOf[d] != c.Stage:
				add("card %s: depends on %s, a card of an earlier stage, which is on main before this stage starts: leave it out of depends_on", c.Key, d)
			case c.Key != delta && slices.Contains(integration, d):
				add("card %s: depends on the integration card, which comes last", c.Key)
			}
		}
	}
	if cycle := planCycle(p, plans.PlanEdges(p)); cycle != nil {
		add("the dependencies form a cycle: %s", strings.Join(cycle, " -> "))
	}
	if p.Spec != nil && p.Spec.Deploy && deployOwner(p) == "" {
		out = append(out, deployOwnerFinding)
	}
	out = append(out, criteriaFindings(p, shape)...)
	return append(out, questionFindings(p.Questions)...)
}

// questionFindings are the findings on a plan's questions: 0 to 5, each
// with a text, 2 to 5 distinct choices, none empty, and an origin of
// self_attack or none. The filing tools' schema bounds a choice's length.
func questionFindings(qs []plans.PlanQuestion) []string {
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
// still files its stage and its delta cards.
func questionBounds(qs []plans.PlanQuestion) []string {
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
			if faults := cases.GroundsFaults(q.Grounds); len(faults) > 0 {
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
func PromiseBounds(cs []plans.PlanCriterion) []string {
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
func PromiseOf(c plans.PlanCriterion) string {
	switch {
	case c.Promise != "":
		return c.Promise
	case c.Kind == plans.CriterionInvariant && c.Claim == "":
		return "The tests in " + c.Suite + " stay green."
	}
	return cases.EndSentence(textutil.Capitalize(strings.TrimSpace(c.Claim)))
}

// PromiseLine is criterion c's promise as a list on the face shows it:
// cut to promiseShown characters.
func PromiseLine(c plans.PlanCriterion) string { return textutil.WordCut(PromiseOf(c), promiseShown) }

// acceptanceFindings are a card's acceptance criteria's findings, the
// plan card's and the ready check's alike, on the item lines as
// cardAcceptance writes them and the body carries them back.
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

// itemText is acceptance item it as cardAcceptance writes its line and the
// ready check reads it back: the text alone, the criterion's id behind it
// in brackets when the item cites one.
func itemText(it plans.PlanItem) string {
	if it.Criterion == "" || it.Text == "" {
		return it.Text
	}
	return it.Text + " [" + it.Criterion + "]"
}

// citations keys each criterion id of p to the keys of the cards whose
// items work on it (plans.Plan.Cites), in card order (the spec-intake
// concept, piece 2).
func citations(p plans.Plan) map[string][]string {
	out := map[string][]string{}
	for _, c := range p.Cards {
		for _, k := range p.Criteria {
			if p.Cites(c, k.ID) {
				out[k.ID] = append(out[k.ID], c.Key)
			}
		}
	}
	return out
}

// suiteFindings are a suite's findings, an invariant's and a test's
// alike: a path inside the repository (suitePath) that the project's check
// script takes, with no .. segment. An empty suite is its kind's own finding.
func suiteFindings(suite string) []string {
	switch {
	case slices.Contains(strings.Split(suite, "/"), ".."):
		return []string{fmt.Sprintf("suite %q: a suite is a path inside the repository, with no .. segment", suite)}
	case suite != "" && !suitePath.MatchString(suite):
		return []string{fmt.Sprintf("suite %q: a suite is the place of the test as the project's check script takes it in check test <suite> <name>: a path inside the repository, never a flag", suite)}
	}
	return nil
}

// carries tells whether card c of p writes the test of kind test
// criterion k: an item of c cites k itself, not a criterion k replaced,
// whose citation is history, and a directory of c holds k's suite, a
// path.Clean prefix match like deployOwner's. The integration card of a
// stage of more cards carries k only when no other card of its stage
// cites k: a test only the assembled feature passes is its to write.
func carries(p plans.Plan, c plans.PlanCard, k plans.PlanCriterion) bool {
	if k.Kind != plans.CriterionTest || k.Suite == "" || k.Name == "" || !citesItself(c, k.ID) {
		return false
	}
	suite := path.Clean("/" + k.Suite)
	if !slices.ContainsFunc(c.Directories, func(d string) bool {
		dir := path.Clean("/" + d)
		return suite == dir || strings.HasPrefix(suite, dir+"/")
	}) {
		return false
	}
	return c.Role != kernel.RoleIntegration || !slices.ContainsFunc(p.Cards, func(o plans.PlanCard) bool {
		return o.Key != c.Key && o.Stage == c.Stage && citesItself(o, k.ID)
	})
}

// citesItself: an item of c cites criterion id by that id.
func citesItself(c plans.PlanCard, id string) bool {
	return slices.ContainsFunc(c.Acceptance, func(it plans.PlanItem) bool { return it.Criterion == id })
}

// testWriters is the sentence on card c's issue that says who writes the
// test of kind test criterion k of p (carries), by its name and its
// suite as the gate runs it.
func testWriters(p plans.Plan, c plans.PlanCard, k plans.PlanCriterion) string {
	test := k.Name + " in " + goPackage(k.Suite)
	others := slices.DeleteFunc(carriers(p, k), func(key string) bool { return key == c.Key })
	switch {
	case carries(p, c, k) && len(others) == 0:
		return "This card writes its test " + test + ", and the criteria gate runs it on the card's head before the merge."
	case carries(p, c, k):
		return "This card writes its test " + test + " with " + textutil.AndList(others) + ": the first of them to work on it writes it, the others extend it, " +
			"and the criteria gate runs it on the head of the last of them to merge."
	case len(others) == 1:
		return "Card " + others[0] + " writes its test " + test + "."
	case len(others) > 1:
		return "Cards " + textutil.AndList(others) + " write its test " + test + "."
	}
	return "No card carries its test " + test + "."
}

// carriers are the keys of the cards of p that carry k, in plan order.
func carriers(p plans.Plan, k plans.PlanCriterion) []string {
	var keys []string
	for _, c := range p.Cards {
		if carries(p, c, k) {
			keys = append(keys, c.Key)
		}
	}
	return keys
}

// notCarried is the refusal of kind test criterion k that no card of the
// stage carries.
func notCarried(k plans.PlanCriterion) string {
	return fmt.Sprintf("plan: criterion %s: its test %s in %s is carried by no card: the card that writes it cites the criterion and lists a directory holding %s. "+
		"Cite it on such a card of the stage, or, when only the assembled feature can pass it, cite it on no other card of the stage and list the directory on the integration card, which then writes it",
		k.ID, k.Name, k.Suite, k.Suite)
}

// specFindings are the spec block's findings: a spec plan (a plan this
// process gives an integration card) drafts the spec the humans confirm
// (piece 5), the outcome in a few sentences and a glossary that names
// each component once. Any other plan asks for none.
func specFindings(p plans.Plan, shape policy.PlanShape) []string {
	if !shape.Integration || (p.Spec != nil && strings.TrimSpace(p.Spec.Outcome) != "") {
		return nil
	}
	return []string{"plan: the spec has no outcome: give it in a few sentences. The humans confirm the spec before the criteria are fixed"}
}

// criteriaFindings are a plan's criteria's findings as a set and their
// citations (the spec-intake concept, pieces 1 and 3, roadmap 285): a
// spec plan wants the spec's criteria, at least one, and, when the plan
// carries criteria, every citation of the stage's cards names a
// criterion of the plan and every feature card of the stage cites one;
// factoryd writes the integration card's items (integrationItems). Every
// criterion the stage brought in is cited by
// a card of the stage, and every such kind test criterion is carried by a
// card of the stage (carries). A plan without criteria passes the citation rules; a shape
// without an integration card does not ask for criteria and refuses the
// ones it holds: only the integration or a delta card runs the criteria
// gate, and the plan has neither. Each criterion's own fields are
// criterionFindings'.
func criteriaFindings(p plans.Plan, shape policy.PlanShape) []string {
	return append(criteriaSetFindings(p.Criteria, shape), citationFindings(p)...)
}

// criteriaSetFindings are the findings on the criteria as a set: their
// count, and an id used twice.
func criteriaSetFindings(criteria []plans.PlanCriterion, shape policy.PlanShape) []string {
	var out []string
	if shape.Integration && len(criteria) == 0 {
		out = append(out, "plan: no criteria: the plan's integration card runs them, so give at least one")
	}
	if !shape.Integration && len(criteria) > 0 {
		out = append(out, "plan: criteria want an integration card: no card of this plan runs the criteria gate")
	}
	ids := map[string]int{}
	for _, c := range criteria {
		if ids[c.ID]++; ids[c.ID] == 2 {
			out = append(out, fmt.Sprintf("plan: criterion id %s is used twice", c.ID))
		}
	}
	return out
}

// proofsDir names the directories, at any depth, the prover writes the
// hold-outs' tests in, which the building agents never see.
const proofsDir = "proofs"

// criterionFindings are the findings on criterion c alone: well formed
// for its kind, every field the kind uses present and every other field
// empty.
func criterionFindings(c plans.PlanCriterion) []string {
	var out []string
	if !slices.Contains(criterionKinds, c.Kind) {
		return []string{fmt.Sprintf("plan: criterion %s: kind %q, want one of %v", c.ID, c.Kind, criterionKinds)}
	}
	add := func(format string, args ...any) {
		out = append(out, fmt.Sprintf("plan: criterion "+c.ID+": "+format, args...))
	}
	// unused names the fields kind c.Kind does not use that c sets, and
	// what to do about them
	unused := func(fields ...string) {
		values := map[string]string{"claim": c.Claim, "inputs": c.Inputs, "expected": c.Expected, "suite": c.Suite, "prompt": c.Prompt, "evidence": c.Evidence, "name": c.Name}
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
	case plans.CriterionTest:
		if c.Claim == "" || c.Inputs == "" || c.Expected == "" || c.Suite == "" || c.Name == "" {
			add("kind test names its claim, its inputs, its expected numbers, its suite and its test's name")
		}
		for _, f := range suiteFindings(c.Suite) {
			add("%s", f)
		}
		if slices.Contains(strings.Split(path.Clean(c.Suite), "/"), proofsDir) {
			add("suite %q lies in a %s directory, where the prover writes the extra promises' tests, which no card may list: name the place beside the code the test checks; the card that cites this criterion lists it and writes the test there", c.Suite, proofsDir)
		}
		if c.Name != "" && !proofName.MatchString(c.Name) {
			const name = "a test's name of letters, digits, _ and the / of a subtest, as the runner of its suite finds it"
			add("name %q: %s", c.Name, name)
		}
		unused("prompt", "evidence")
	case plans.CriterionInvariant:
		if c.Suite == "" {
			add("kind invariant names its suite")
		}
		for _, f := range suiteFindings(c.Suite) {
			add("%s", f)
		}
		unused("claim", "inputs", "expected", "prompt", "evidence", "name")
	case plans.CriterionJudgement:
		if c.Claim == "" || c.Inputs == "" || c.Prompt == "" {
			add("kind judgement names its claim, the inputs its artifact shows and its pinned prompt")
		}
		unused("expected", "suite", "evidence", "name")
	case plans.CriterionHuman:
		if c.Claim == "" || c.Evidence == "" {
			add("kind human names its claim and the evidence the approver sees")
		}
		unused("inputs", "expected", "suite", "prompt", "name")
	}
	return out
}

// citationFindings are the findings on how the cards of the stage p cuts
// cite the criteria: every citation names a criterion the plan holds or
// held (plans.Plan.Current), every feature card of the stage cites one,
// and every criterion the stage brought in is cited by a card of the
// stage, its test carried by one. Which card may still cite a criterion
// the plan no longer holds is the record's (recordFindings).
func citationFindings(p plans.Plan) []string {
	var out []string
	if len(p.Criteria) == 0 {
		return out
	}
	stage := stageCards(p)
	for _, c := range stage {
		for i, it := range c.Acceptance {
			if _, known := p.Current(it.Criterion); it.Criterion != "" && !known {
				out = append(out, fmt.Sprintf("plan: card %s: acceptance item %d cites %q, which is no criterion of the plan", c.Key, i+1, it.Criterion))
			}
		}
	}
	cutting := p
	cutting.Cards = stage
	cited := citations(cutting)
	for _, k := range p.Criteria {
		if k.Stage != p.Stage {
			continue
		}
		if len(cited[k.ID]) == 0 {
			out = append(out, fmt.Sprintf("plan: criterion %s is cited by no card", k.ID))
		}
		if k.Kind == plans.CriterionTest && k.Suite != "" && k.Name != "" && len(carriers(cutting, k)) == 0 {
			out = append(out, notCarried(k))
		}
	}
	for _, c := range stage {
		if c.Role == kernel.RoleFoundation || c.Role == kernel.RoleIntegration {
			continue
		}
		if !slices.ContainsFunc(c.Acceptance, func(it plans.PlanItem) bool { return it.Criterion != "" }) {
			out = append(out, fmt.Sprintf("plan: card %s: no acceptance item cites a criterion", c.Key))
		}
	}
	return out
}

// integrationItems is p with the acceptance items of the integration card
// of the stage p cuts written: one per criterion the stage brought in, its
// text the criterion's names (criterionNames), as the gate maps a verdict
// by its citation. Items that cite those criteria stay as they are, a
// planner's texts of a revision filed before factoryd wrote them among
// them. A card that started against an earlier revision keeps the entry
// it started on, st's record says, and items that would cite other
// criteria are the finding that names the fitting action.
func integrationItems(st replanState, p plans.Plan) (plans.Plan, []string) {
	items := []plans.PlanItem{}
	for _, c := range p.Criteria {
		if c.Stage == p.Stage {
			items = append(items, plans.PlanItem{Criterion: c.ID, Text: criterionNames(c)})
		}
	}
	cites := func(items []plans.PlanItem) []string {
		var ids []string
		for _, it := range items {
			ids = append(ids, it.Criterion)
		}
		slices.Sort(ids)
		return ids
	}
	var found []string
	for i, c := range p.Cards {
		if c.Role != kernel.RoleIntegration || c.Stage != p.Stage || slices.Equal(cites(c.Acceptance), cites(items)) {
			continue
		}
		if _, ok := st.started[c.Key]; ok {
			k, _ := st.recordCard(c.Key)
			found = append(found, fmt.Sprintf("plan: the criteria of %s changed, and its integration card %s started against revision %d: %s %s with stops_running true to stop it, and put a new integration card",
				stageWords(p.Stage), c.Key, k.PlanRevision, policy.ToolPlanDrop, c.Key))
			continue
		}
		p.Cards[i].Acceptance = items
	}
	return p, found
}

// workflowPath tells whether p, a path in the repository, sits under a
// workflow directory; an absolute path is none.
func workflowPath(p string) bool {
	_, ok := kernel.WorkflowPath(path.Clean(p))
	return ok
}

// WorkflowOnly tells whether every path in paths sits under a workflow
// directory; no paths is false. The worker refuses a push that changes
// one, so no session lands such a card.
func WorkflowOnly(paths []string) bool {
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(p string) bool { return !workflowPath(p) })
}

// WorkflowQuestion is the person's card of a card whose files all sit
// under a workflow directory: the factory's push rule refuses them, so a
// human does the work its title names and its brief lists.
func WorkflowQuestion(title string) cases.HumanQuestion {
	return cases.HumanQuestion{
		Ask:     textutil.OneLine(title),
		Why:     "The factory's push rule keeps agents out of workflow files, so a human does this card",
		Choices: HumanWorkChoices(false),
	}
}

// cardFindings are one card's findings on its row's own fields: its
// role, its dependencies on itself and of a foundation card, its rung,
// directories and acceptance items, but the integration card's, which
// factoryd writes, and its image among the project's pinned images
// (pins).
func cardFindings(c plans.PlanCard, limits policy.Limits, pins map[string]policy.ImagePin) []string {
	var out []string
	add := func(format string, args ...any) {
		out = append(out, fmt.Sprintf("plan: card %s: "+format, append([]any{c.Key}, args...)...))
	}
	if !slices.Contains(roles, c.Role) {
		add("role %q, want one of %v", c.Role, roles)
	}
	if c.Role == kernel.RoleFoundation && len(c.DependsOn) > 0 {
		add("a foundation card depends on nothing")
	}
	if slices.Contains(c.DependsOn, c.Key) {
		add("depends on itself")
	}
	if _, ok := pins[c.Image]; c.Image != "" && c.Image != "default" && !ok {
		add("image %q is not one of this project's pinned images (%s)", c.Image, cmp.Or(strings.Join(slices.Sorted(maps.Keys(pins)), ", "), "none"))
	}
	if c.Rung != "" && c.Rung != alerts.RungCheap && c.Rung != alerts.RungFrontier {
		add("rung %s: want cheap, frontier or none", c.Rung)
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
	if slices.ContainsFunc(c.Directories, workflowPath) && !WorkflowOnly(c.Directories) {
		add("directories mix workflow paths (%s) with others: put the workflow paths in a card of their own, which a human does", strings.Join(kernel.WorkflowDirs, ", "))
	}
	if c.Role == kernel.RoleIntegration {
		return out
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

// noRung is the finding on card key put with no rung: the planner names
// the rung each card starts on, and the hand-in carries the finding until
// it does.
func noRung(key string) string {
	return fmt.Sprintf("plan: card %s: no rung, %s. Name it with put_card, and give rung_reason, one line on why", key, writingguide.RungLine)
}

// planBriefs passes cards, a plan's new cards, through the filing door
// on the planner's try (cardBrief): err is a read of refs that failed a
// try before the last.
func planBriefs(cards []plans.PlanCard, refs brief.RefResolver, try int) ([]string, error) {
	var out []string
	for i := range cards {
		found, err := cardBrief(&cards[i], refs, try)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

// cardBrief passes card c through the filing door (brief.Admit) on the
// planner's try: its refusals are findings, and a card the last try files
// is stamped unchecked. A section the document repository does not hold
// is a finding on every try: the planner drops it or names one that is
// there. err is a read of refs that failed a try before the last. A shell
// timeout a brief names past the shell tool's ceiling is folded to it
// (clampShellTimeouts).
func cardBrief(c *plans.PlanCard, refs brief.RefResolver, try int) ([]string, error) {
	c.Brief = clampShellTimeouts(c.Brief)
	return cardDoor(c, brief.Admit, true, refs, try)
}

// cardDoor passes card c through admit, the filing door over the parts of
// c it reads, on the planner's try: its refusals are findings on c, and
// with section the refusal of c's section, and c is stamped unchecked
// when the last try files it. A card's job is an ask when its
// directories are workflow paths alone.
func cardDoor(c *plans.PlanCard, admit func(brief.Text, brief.Job, brief.RefResolver, int) (bool, []string, error), section bool, refs brief.RefResolver, try int) ([]string, error) {
	var found []string
	if no := sectionRefusal(c.Section, refs); section && no != "" {
		found = append(found, no)
	}
	job := brief.Work
	if WorkflowOnly(c.Directories) {
		job = brief.Ask
	}
	unchecked, refused, err := admit(brief.Text{Title: c.Title, Why: c.Why, Summary: c.Summary, Body: c.Brief}, job, refs, try)
	c.Unchecked = unchecked
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range append(found, refused...) {
		out = append(out, "plan: card "+c.Key+": "+r)
	}
	return out, nil
}

// sectionRefusal is the refusal of a card's section path#id that names
// no one heading of one document of the document repository; "" when it
// does, or when the card names none.
func sectionRefusal(section string, refs brief.RefResolver) string {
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

// planCycle is the first cycle of edges in the plan's order, as the keys
// along it with the first repeated; nil when there is none.
func planCycle(p plans.Plan, edges map[string][]string) []string {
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

// dependsOn are the keys card key depends on (edges) in filing order.
func dependsOn(order []plans.PlanCard, edges map[string][]string, key string) []string {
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
func planSHA(p plans.Plan) (json.RawMessage, string, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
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

// Line is f as the console lists it under the card that leaves it.
func (f PlanFollowUp) Line() string {
	return fmt.Sprintf("Leaves %s to %s (%s).", strings.TrimSpace(f.What), f.Title, f.Key)
}

// planFollowUps are the work card c leaves to other cards of p, each with
// that card's title.
func planFollowUps(p plans.Plan, c plans.PlanCard) []PlanFollowUp {
	var out []PlanFollowUp
	for _, f := range c.FollowUps {
		title := ""
		if i := slices.IndexFunc(p.Cards, func(o plans.PlanCard) bool { return o.Key == f.Card }); i >= 0 {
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

// specBlock is the plan's spec as the architect and the prover read it:
// the outcome, then the glossary line by line; "" when the plan carries
// no spec.
func specBlock(p plans.Plan) string {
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

// shownSummary bounds the plan's summary in its comment, in bytes.
const shownSummary = 2 << 10

// PlanComment is revision's comment on its plan task's issue, the
// revision's record for a human, which asks for no answer (its face does,
// planFaceComment): the spec's outcome, the summary up to shownSummary,
// what changed against prev, the revision before (nil: none), the stages
// of a plan of more than one, one row per card in filing order, with its
// rung, its issue once filed (issues by key), its stage in a plan of more
// than one and, when p's spec deploys, the deploy owner's mark; then the
// keys it takes off main, the criteria by their promises and the
// questions. A card's brief is on the card's issue, not here.
func PlanComment(revision int, p plans.Plan, prev *plans.Plan, issues map[string]int64) string {
	edges := plans.PlanEdges(p)
	needed, owner := p.Spec != nil && p.Spec.Deploy, deployOwner(p)
	var b strings.Builder
	fmt.Fprintf(&b, "Plan revision %d, written by the planner.", revision)
	if issues != nil {
		b.WriteString(" It asks no question, so its cards are filed: the table names their issues.")
	}
	b.WriteString("\n\n")
	if p.Spec != nil && strings.TrimSpace(p.Spec.Outcome) != "" {
		fmt.Fprintf(&b, "Outcome: %s\n\n", strings.TrimSpace(p.Spec.Outcome))
	}
	fmt.Fprintf(&b, "%s\n\n", textutil.Truncate(strings.TrimSpace(p.Summary), shownSummary))
	if p.NotDone != "" {
		fmt.Fprintf(&b, "%s%s\n\n", notDoneLead, p.NotDone)
	}
	if prev != nil {
		b.WriteString(revisionChanges(revision-1, *prev, p) + "\n\n")
	}
	staged := len(stageList(p)) > 1
	if staged {
		if why := strings.TrimSpace(p.OrderWhy); why != "" {
			b.WriteString("The first stage comes first: " + why + "\n\n")
		}
		b.WriteString("| # | stage | title | state | builds on |\n|---|---|---|---|---|\n")
		for i, st := range stageList(p) {
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s |\n", i+1, cell(stageCell(st.ID)), cell(st.Title), stageState(p, st.ID), cell(orNone(st.After)))
		}
		b.WriteString("\n")
	}
	head, rule := "| # | key | role | title | depends on | rung | issue |", "|---|---|---|---|---|---|---|"
	if staged {
		head, rule = head+" stage |", rule+"---|"
	}
	if needed {
		head, rule = head+" deploy |", rule+"---|"
	}
	b.WriteString(head + "\n" + rule + "\n")
	order := plans.PlanOrder(p, edges)
	for i, c := range order {
		issue := ""
		if n := issues[c.Key]; n != 0 {
			issue = fmt.Sprintf("#%d", n)
		}
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s |", i+1, cell(c.Key), cell(c.Role), cell(c.Title),
			cell(strings.Join(dependsOn(order, edges, c.Key), ", ")), cell(c.Rung), issue)
		if staged {
			fmt.Fprintf(&b, " %s |", cell(stageCell(c.Stage)))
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
		b.WriteString("\n| # | id | kind | promise | cited by |\n|---|---|---|---|---|\n")
		for i, k := range p.Criteria {
			id := cell(k.ID)
			if k.Replaces != "" {
				id += " (replaces " + cell(k.Replaces) + ")"
			}
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s |\n", i+1, id, cell(k.Kind), cell(cmp.Or(k.Promise, criterionNames(k))), cell(strings.Join(cited[k.ID], ", ")))
		}
	}
	if len(p.Questions) > 0 {
		b.WriteString("\nQuestions:\n")
		for i, q := range p.Questions {
			b.WriteString(QuestionLine(i+1, q) + "\n")
		}
	}
	if issues != nil {
		b.WriteString("\nEach card's brief is on its issue.\n")
	} else {
		b.WriteString("\nEach card's brief goes on its issue when the cards are filed.\n")
	}
	return b.String()
}

// revisionChanges is what next changes against prev, revision n: the
// cards it adds, drops and changes by key, the criteria by id, and whether
// its spec changed; "nothing changed" for none.
func revisionChanges(n int, prev, next plans.Plan) string {
	var parts []string
	diff := func(what string, before, after map[string]string, order []string) {
		var added, dropped, changed []string
		for _, k := range order {
			switch was, ok := before[k]; {
			case !ok:
				added = append(added, k)
			case was != after[k]:
				changed = append(changed, k)
			}
		}
		for k := range before {
			if _, ok := after[k]; !ok {
				dropped = append(dropped, k)
			}
		}
		slices.Sort(dropped)
		var said []string
		say := func(verb string, keys []string) {
			if len(keys) > 0 {
				said = append(said, verb+" "+strings.Join(keys, ", "))
			}
		}
		say("added", added)
		say("dropped", dropped)
		say("changed", changed)
		if len(said) > 0 {
			parts = append(parts, what+" "+strings.Join(said, ", "))
		}
	}
	cards := func(p plans.Plan) (map[string]string, []string) {
		m, order := map[string]string{}, []string{}
		for _, c := range p.Cards {
			j, _ := json.Marshal(c)
			m[c.Key], order = string(j), append(order, c.Key)
		}
		return m, order
	}
	criteria := func(p plans.Plan) (map[string]string, []string) {
		m, order := map[string]string{}, []string{}
		for _, c := range p.Criteria {
			j, _ := json.Marshal(c)
			m[c.ID], order = string(j), append(order, c.ID)
		}
		return m, order
	}
	before, _ := cards(prev)
	after, order := cards(next)
	diff("cards", before, after, order)
	before, _ = criteria(prev)
	after, order = criteria(next)
	diff("criteria", before, after, order)
	if specChanged(plans.Plan{Spec: prev.Spec}, plans.Plan{Spec: next.Spec}) {
		parts = append(parts, "the spec changed")
	}
	if len(parts) == 0 {
		parts = []string{"nothing changed"}
	}
	return fmt.Sprintf("Against revision %d: %s.", n, strings.Join(parts, "; "))
}

// QuestionLine is question n of a plan as its comment and the project
// agent list it, each choice with its number and a checked one with how it stands to what was asked.
func QuestionLine(n int, q plans.PlanQuestion) string {
	if q.Kind == plans.QuestionConfirmation {
		return fmt.Sprintf("%d. %s (decide: confirm or revise)", n, q.Text)
	}
	if len(q.Choices) == 0 {
		return fmt.Sprintf("%d. %s", n, q.Text)
	}
	choices := make([]string, len(q.Choices))
	for i, c := range q.Choices {
		choices[i] = fmt.Sprintf("%d. %s", i+1, c)
		if label, checked := q.OfferLabel(i + 1); checked {
			choices[i] += ", which " + plans.OfferWords(label)
		}
	}
	return fmt.Sprintf("%d. %s (choices: %s)", n, q.Text, strings.Join(choices, " / "))
}

// criterionNames is what criterion c names, the fields its kind uses
// joined with ": ": the claim, the inputs, the expected numbers, the
// suite and the test's name for a test, the suite for an invariant, the
// claim for a judgement or a human criterion.
func criterionNames(c plans.PlanCriterion) string {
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
	case plans.CriterionTest:
		return join(c.Claim, c.Inputs, c.Expected, c.Suite, c.Name)
	case plans.CriterionInvariant:
		return c.Suite
	case plans.CriterionJudgement, plans.CriterionHuman:
		return c.Claim
	}
	return join(c.Claim, c.Inputs, c.Expected, c.Suite, c.Name, c.Prompt, c.Evidence)
}

// cardAcceptance are a card's acceptance tests, each citing the
// criterion of plan p it works on (plans.Plan.Current), and each such
// criterion in full, as its issue lists them: a kind test criterion that
// names its test with its claim, inputs and expected numbers and the
// sentence on who writes the test (testWriters).
func cardAcceptance(c plans.PlanCard, p plans.Plan) string {
	var b strings.Builder
	b.WriteString("Acceptance:\n")
	for _, it := range c.Acceptance {
		it.Criterion, _ = p.Current(it.Criterion)
		fmt.Fprintf(&b, "- %s\n", itemText(it))
	}
	head := "Criteria the items cite:\n"
	for _, k := range p.Criteria {
		if !p.Cites(c, k.ID) {
			continue
		}
		names := criterionNames(k)
		if k.Kind == plans.CriterionTest && k.Suite != "" && k.Name != "" {
			names = strings.Join(slices.DeleteFunc([]string{k.Claim, k.Inputs, k.Expected}, func(f string) bool { return f == "" }), ": ") + ". " + testWriters(p, c, k)
		}
		fmt.Fprintf(&b, "%s- %s (%s): %s\n", head, k.ID, k.Kind, names)
		head = ""
	}
	return b.String()
}

// planCardFields are the fields of plan card c's issue.
func planCardFields(c plans.PlanCard) alerts.CardFields {
	f := alerts.CardFields{Rung: c.Rung, Directories: c.Directories}
	if c.Rung != "" {
		f.RungReason = cmp.Or(strings.TrimSpace(c.RungReason), "the planner's choice")
	}
	return f
}

// CardBody is card c's issue body before its marker: card i of n of of
// (plan #n), filed for author, with the issues of the cards it depends on
// (deps, their keys by issue; a card not filed yet by its key alone; a
// met one with the successor that delivered it), the criteria of plan p its items cite, and start, the line on the old card's
// work it starts from, after the facts ("" for none). The plan's spec is
// in every card's brief (CardBrief), not in its body.
func CardBody(c plans.PlanCard, p plans.Plan, of string, i, n int, author string, deps []plans.Dependency, start string) string {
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
		c.Key, of, i, n, author, strings.TrimSpace(c.Brief), cmp.Or(strings.Join(on, ", "), "none"), strings.TrimSuffix(cardAcceptance(c, p), "\n"))
	if start != "" {
		body += "\n" + start
	}
	return alerts.CardText(body, planCardFields(c))
}

// PlanCardBrief is card key of plan p as its issue carries it, filed or
// not: its brief, then its acceptance and the criteria its items cite;
// false when p holds no card key.
func PlanCardBrief(p plans.Plan, key string) (string, bool) {
	i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == key })
	if i < 0 {
		return "", false
	}
	return strings.TrimSpace(p.Cards[i].Brief) + "\n\n" + strings.TrimSuffix(cardAcceptance(p.Cards[i], p), "\n"), true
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
	return fmt.Sprintf("The branch of #%d is gone: start from what this card's branch holds.", k.IssueNumber)
}

// againLine is the start line of a card that lands again the work of k,
// taken off main. inStage says that its merge brought a whole stage.
func againLine(k kernel.Task, inStage bool) string {
	if inStage {
		return fmt.Sprintf("Lands again the work of #%[1]d (%[2]s), which was taken off main with its whole stage: take the part of #%[1]d, pull request #%[3]d, from the salvage branch, salvage in your clone "+
			"(git diff %[4]s^1 %[4]s shows the whole stage), make it build green, and land it.", k.IssueNumber, k.PlanKey, k.PRNumber, k.MergeCommit)
	}
	return fmt.Sprintf("Lands again the work of #%d (%s), which was taken off main: apply its changes from the salvage branch, salvage in your clone "+
		"(git diff %s^1 %s shows them), make it build green, and land it.", k.IssueNumber, k.PlanKey, k.MergeCommit, k.MergeCommit)
}

// PlanGuide is the guide a planner step's brief carries beside its
// paragraph: what the step needs of the plan's shape and of the project.
// The earlier steps' items are the draft's rows in the brief, read
// through plan_read. The shape's mechanical rules (counts, keys, bounds,
// cycles) are the draft's findings, not this prose. pins are the
// project's images a card may name, autonomy the project's autonomy state.
func PlanGuide(step string, shape policy.PlanShape, pins map[string]policy.ImagePin, autonomy string) string {
	g := ""
	if step == stepPlanCriteria || step == StepPlanReplan {
		g = humanClaimLine
		if autonomy == policy.AutonomyFullAuto {
			g = fullAutoLine
		}
	}
	if step == stepPlanCards || step == StepPlanReplan {
		g += cardGuide(shape, pins)
	}
	return strings.TrimSpace(g)
}

// The two lines say who checks a claim no test in the sandbox can check, as
// a step that puts criteria reads them by the project's autonomy level.
const (
	humanClaimLine = "A claim no test in the sandbox can check is a human criterion. "
	fullAutoLine   = "This project runs at full auto: no human checks a criterion. A claim no test in the sandbox can check is no criterion of this plan. "
)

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
		g += "The integration card of each stage turns the spec's acceptance tests into tests under acceptance/ and makes them pass. " +
			"When the criteria fall into two sets whose cards share nothing" + butFoundation + ", you may ask in a question whether they should be two plans. "
	}
	if shape.Minimum() == 1 {
		g += "A change that fits one card answers one card, its own integration. "
	}
	if shape.Foundation || shape.Integration {
		g += "factoryd adds the foundation and integration edges itself: list in depends_on only the dependencies among feature cards. "
	}
	return g + "The factory and CI run bash check; do not ask a card to verify with a tool the check does not run."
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
// under the policy d plus its opened proofs' lines. The session's facts
// state it, and the merge gate records the final diff against it.
func EffectiveLineBound(d policy.Document, u kernel.TaskUsage) int {
	return d.Tracks.Direct.LineBound + u.ProofLines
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

// AnswerPlan is the console's answer by a human to question idx of plan
// revision revision, which AnswerPlanQuestions takes as a batch of one.
func AnswerPlan(ctx context.Context, store Store, wf Workflows, taskID string, revision, idx int, decision, answer, by string) error {
	return AnswerPlanQuestions(ctx, store, wf, taskID, revision, []PlanAnswer{{Idx: idx, Text: answer, Decision: decision}}, by)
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
	case decision != plans.DecisionConfirm && decision != DecisionRevise:
		return ErrDecisionRequired
	case decision == DecisionRevise && strings.TrimSpace(answer) == "":
		return ErrReviseWords
	}
	return nil
}

// AnswerPlanQuestions is the console's batch answer by a human to every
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
		if err := wf.Signal(ctx, taskID, plans.SignalPlanAnswered, activityio.TaskSignal{Author: by, Revision: revision, Index: a.Idx}); err != nil {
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

// ErrNoPlanWaiting is pendingPlan's refusal of a task with no pending
// request of kind plan, as against a store that could not be read.
var ErrNoPlanWaiting = errors.New("has no plan waiting for answers")

// pendingPlan is the task's pending approval request of kind plan.
func pendingPlan(ctx context.Context, store Store, taskID string) (kernel.ApprovalRequest, error) {
	pending, err := store.ApprovalRequests(ctx, "pending")
	if err != nil {
		return kernel.ApprovalRequest{}, err
	}
	for _, a := range pending {
		if a.Kind == kernel.ApprovalPlan && a.TaskID == taskID {
			return a, nil
		}
	}
	return kernel.ApprovalRequest{}, fmt.Errorf("task %s %w", taskID, ErrNoPlanWaiting)
}

// ErrDecisionRequired refuses a confirmation answered with words alone:
// the words are findings, the decision is the field.
var ErrDecisionRequired = errors.New("the confirmation needs a decision: confirm or revise")

// ErrDecisionReserved refuses a decision on a real question: the field is
// the confirmation's alone.
var ErrDecisionReserved = errors.New("a decision belongs to the confirmation question")

// ErrReviseWords refuses a revise without words: they go to the next
// planner round as findings.
var ErrReviseWords = errors.New("a revise carries its words to the planner's next run")

// ConfirmedByAnswers tells whether a revision asks questions and every
// answer keeps it as filed (AsFiled): it then files with no planner
// session. Any other answer goes back to a planner session.
func ConfirmedByAnswers(qs []plans.PlanQuestion) bool {
	return len(qs) > 0 && !slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return !q.AsFiled() })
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
	case slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind != plans.QuestionConfirmation }):
		reason = fmt.Sprintf("superseded: every answer is the choice revision %d was planned on, so it is confirmed and its cards file", revision)
	default:
		reason = fmt.Sprintf("superseded: revision %d is confirmed, its cards file", revision)
	}
	return store.ResolveApprovals(ctx, taskID, kernel.ApprovalPlan, kernel.RequestSuperseded, kernel.FactoryDecider, reason)
}

// OpenPlanQuestions is how many of plan revision's questions have no
// answer.
func (r *planning) OpenPlanQuestions(ctx context.Context, taskID string, revision int) (int, error) {
	return r.store.OpenPlanQuestions(ctx, taskID, revision)
}

// ProjectPins are the image pins of repository's project in v: a plan's
// cards are held to the version in force's, which taskImage resolves with.
func ProjectPins(v policy.Version, repository string) map[string]policy.ImagePin {
	_, p, _ := v.ProjectOf(repository)
	return p.Images
}

// companionPins reads the pins a plan filing stamps on its cards: the
// default-branch heads of the project's declared companions, read through
// the factory-config token at the filing. A companion that cannot be read
// is a finding that refuses the filing: the pin is the system's own fact,
// so a filing that cannot stamp it stores nothing.
func (r *planning) companionPins(ctx context.Context, v policy.Version, repository string) ([]plans.CardCompanion, []string) {
	_, p, _ := v.ProjectOf(repository)
	if len(p.Companions) == 0 {
		return nil, nil
	}
	token := r.forgejo.Seeded[policy.SecretConfig]
	pins := make([]plans.CardCompanion, 0, len(p.Companions))
	for _, c := range p.Companions {
		owner, name, _ := strings.Cut(c.Repository, "/")
		head, err := r.forgejo.DefaultHead(ctx, token, kernel.Repo{Owner: owner, Name: name})
		if err != nil {
			return nil, []string{"plan: " + companionUnread(c.Repository)}
		}
		pins = append(pins, plans.CardCompanion{Repository: c.Repository, At: head})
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
		return policy.PlanShape{}, "", activityio.TerminalError("task %s: process %q has no plan track in configuration version %d", t.ID, name, v.ID)
	}
	return *plan.Plan, name, nil
}

// planRun is what the sessions of a planning run share: the planner's
// model, the policy version the task pinned, the headroom the activity
// holds for raises and the card's agent time the run's sessions share.
type planRun struct {
	model                  string
	pin                    int64
	room, added, remaining time.Duration
}

// RunPlan is one planning run under the pinned version, with findings and
// the humans' answers to its questions. The run is the steps PlanStepsFor
// names, in order: a session for each planner step. A run on a revision
// works on the draft that copies it (StartPlanDraft), and each session's
// brief carries the draft's rows (indexBrief). A session stores its
// step's items by the draft tools and hands them in by the filing tool
// of its step (FilePart); the last step's hand-in stores the revision,
// and RunPlan returns it. A session that ends without a passed hand-in
// says so, with its last message beside the finding. A step whose
// hand-in passed in an earlier run is not run again.
// room is the time the workflow added to the activity's window for raises
// during the run (versionRoomWindow), 0 for none, and added the agent time
// added to the card's cap when the run was scheduled. info are the
// author's answers the workflow's screening passed and comments the
// comments they came in, which the planner steps' briefs quote and whose
// images they carry. remaining is the card's agent time when the run was
// scheduled (versionRunningClock), which the run's steps share by the time
// they ran, 0 for none passed.
func (r *planning) RunPlan(ctx context.Context, taskID, model string, pin int64, findings []string, room, added time.Duration, info []string, comments []int64, remaining time.Duration, roomWaited bool) (plans.PlanResult, error) {
	if roomWaited {
		ctx = context.WithValue(ctx, roomWaitedKey{}, true)
	}
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return plans.PlanResult{}, err
	}
	v, err := r.pinnedVersion(ctx, pin)
	if err != nil {
		return plans.PlanResult{}, err
	}
	shape, _, err := planShape(v, t)
	if err != nil {
		return plans.PlanResult{}, err
	}
	last, revision, err := r.planAt(ctx, taskID, 0)
	if err != nil {
		return plans.PlanResult{}, err
	}
	if res, ok, err := r.handedInBefore(ctx, t, last); err != nil || ok {
		return res, err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return plans.PlanResult{}, fmt.Errorf("the timeline of %s: %w", taskID, err)
	}
	step, pending, err := pendingIn(tl, taskID)
	if err != nil {
		return plans.PlanResult{}, err
	}
	var answers []string
	if last != nil {
		answered, err := r.answeredQuestions(ctx, taskID, revision)
		if err != nil {
			return plans.PlanResult{}, err
		}
		for _, q := range answered {
			answers = append(answers, answerLine(q))
		}
		if err := r.StartPlanDraft(ctx, taskID); err != nil {
			return plans.PlanResult{}, err
		}
	}
	path := planPath(shape, last, step, pending)
	r.record(ctx, taskID, "plan_run", map[string]any{"path": path})
	draft, err := r.planDraftState(ctx, taskID)
	if err != nil {
		return plans.PlanResult{}, err
	}
	extra, findings, err := r.planRecord(ctx, t, tl, findings)
	if err != nil {
		return plans.PlanResult{}, err
	}
	extra.room, extra.added, extra.remaining, extra.posterInfo, extra.answerComments = room, added, remaining, info, comments
	r.takeFiled(taskID) // a filing an earlier run left is stale here
	run := planRun{model, pin, room, added, remaining}
	// the findings of a first path and of a stage turn belong to the step
	// that failed, or opens the turn: the first that runs
	told, once := false, last == nil || pending && step.Origin == kernel.ReplanStage
	for i, name := range path {
		if !draft.runs(path, i) {
			continue
		}
		final := i == len(path)-1
		own := findings
		if once && told {
			own = nil
		}
		told = true
		index, err := r.indexBrief(ctx, t, repo, name)
		if err != nil {
			return plans.PlanResult{}, err
		}
		own = append(slices.Clone(own), index)
		res, filed, err := r.planStep(ctx, t, repo, v, shape, name, run, final, own, answers, extra)
		if err != nil || !filed || final {
			return res, err
		}
	}
	return plans.PlanResult{}, activityio.TerminalError("task %s: the planner's path %v ends with no planner step", taskID, path)
}

// handedInBefore is the run's answer when its session handed the plan in
// while no attempt of the activity watched it: newest, the newest
// revision, came after the activity's schedule, and only a run's last
// hand-in stores one. The session's pod goes.
func (r *planning) handedInBefore(ctx context.Context, t kernel.Task, newest *plans.Plan) (plans.PlanResult, bool, error) {
	info := activity.GetInfo(ctx)
	if info.Attempt <= 1 || newest == nil {
		return plans.PlanResult{}, false, nil
	}
	rev, ok, err := r.store.PlanRevision(ctx, t.ID, 0)
	if err != nil || !ok || !rev.CreatedAt.After(info.ScheduledTime) {
		return plans.PlanResult{}, false, err
	}
	gate, _, err := r.confirms(ctx, t, *newest)
	if err != nil {
		return plans.PlanResult{}, false, err
	}
	r.takeFiled(t.ID)
	return plans.PlanResult{Revision: rev.Revision, SHA256: rev.SHA256, Gate: gate}, true, r.dropLive(ctx, t.ID)
}

// planStep is one planner step's session: filed tells whether the session
// filed its part, and for the last step res is the revision stored. When it
// did not, res says why: the findings, the stop that asks a human, a provider
// refusal or a start that failed.
func (r *planning) planStep(ctx context.Context, t kernel.Task, repo kernel.Repo, v policy.Version, shape policy.PlanShape, step string, run planRun, final bool, findings, answers []string, extra reportExtra) (res plans.PlanResult, filed bool, err error) {
	r.newBriefSession(t.ID)
	began := time.Now()
	change := v.StepChangeOf(t.Repository, step)
	tools := prompts.Offered(step, v.Document.Tools(t.RequiredCapabilities, t.Source, t.ToolImage), change)
	extra.role = step
	end, err := r.reportSession(ctx, t, repo, run.model, AuthorStanding(t), step, run.pin, PlanGuide(step, shape, ProjectPins(r.cfg.Policy(), t.Repository), r.autonomyOf(t)), findings, answers, extra)
	if err != nil {
		return plans.PlanResult{}, false, err
	}
	text, why := end.report, end.why
	if end.start != nil {
		reason := r.startEscalated(ctx, t.ID, end.start)
		return plans.PlanResult{Escalate: reason, EscalateKind: end.start.CaseKind(), StartFailed: true}, false, nil
	}
	if text == "" {
		if refused, err := r.providerRefusal(ctx, t.ID, began, why); err != nil || refused.Status != 0 {
			return plans.PlanResult{Refused: refused}, false, err
		}
	}
	if end.escalate != "" {
		r.record(ctx, t.ID, "plan_escalated", map[string]any{"reason": end.escalate})
		return plans.PlanResult{Escalate: end.escalate, EscalateKind: casekinds.CaseOther}, false, nil
	}
	if final {
		if res, ok := r.takeFiled(t.ID); ok {
			return res, true, nil
		}
	} else if d, _, err := r.store.PlanDraft(ctx, t.ID); err != nil {
		return plans.PlanResult{}, false, err
	} else if slices.Contains(d.Handed, step) {
		return plans.PlanResult{}, true, nil
	}
	found := noPlanFindings(step, change, text, why, end.work, tools)
	r.record(ctx, t.ID, "plan_invalid", map[string]any{"findings": found})
	res = plans.PlanResult{Findings: found, Capped: end.capped}
	if end.pending != nil {
		res.NotStarted = why
	}
	return res, false, nil
}

// startEscalated is the escalation of a plan step whose start failed,
// recorded on the timeline.
func (r *planning) startEscalated(ctx context.Context, taskID string, start *sessionfacts.StartFailure) string {
	reason := start.Escalation(sessionfacts.ThenAnswer)
	r.record(ctx, taskID, "plan_escalated", map[string]any{"reason": reason})
	return reason
}

// noPlanFindings are the findings of a planner step that filed nothing: the
// missing filing, the last message it answered or why it answered none,
// the way on from a step cut at its output limit, and the files it read
// with the way on from the step's tools when reading is what the work
// measured: those offered and its built-in ones after the project's
// change.
func noPlanFindings(step string, change policy.StepChange, text, why string, work sessionWork, tools []string) []string {
	found := []string{"plan: the session ended without filing through the " + plannerTools[step] + " tool"}
	if text == "" {
		found = append(found, "plan: the session ended without a last message: "+why)
	} else {
		found = append(found, "the planner's last message: "+textutil.Truncate(strings.TrimSpace(text), maxPlanEcho))
	}
	if work.last.cut() != "" {
		found = append(found, "plan: a model step cut at its output limit loses the answer it was writing: "+cmp.Or(prompts.CutWay(tools), "file earlier and smaller"))
	}
	p, _ := prompts.ProfileOf(step, change)
	if read := readsFinding(work, slices.Concat(tools, p.Tools.Builtin)); read != "" {
		found = append(found, read)
	}
	return found
}

// indexBrief is the brief of step's draft as factoryd holds it when the
// session starts: the draft's rows as step reads them (draftRows), the
// spec's summary whole for a step that puts criteria, whose expected
// values follow it, but for the revert what the step's hand-in would do
// with it, and the
// findings its last refused hand-in had that the dry run does not show.
func (r *planning) indexBrief(ctx context.Context, t kernel.Task, repo kernel.Repo, step string) (string, error) {
	f, err := r.readPlanFiling(ctx, t, repo)
	if err != nil {
		return "", err
	}
	d, _, err := r.store.PlanDraft(ctx, t.ID)
	if err != nil {
		return "", err
	}
	p, found, err := dryHandIn(f, step, d)
	if err != nil {
		return "", err
	}
	text := draftRows(f, p, d, step, "")
	if s, ok := draftSpecOf(d); ok && s.Summary != "" && stepHolds(step, policy.ToolPutCriterion) {
		text += "The spec's summary:\n" + s.Summary + "\n"
	}
	if step != stepPlanRevert {
		text += handInTail(found)
	}
	var also []string
	for _, x := range d.Findings {
		if !slices.Contains(found, x) {
			also = append(also, x)
		}
	}
	switch {
	case len(also) == 0:
	case step == stepPlanRevert:
		text += "Your last filing was refused for these:\n  - " + strings.Join(also, "\n  - ")
	default:
		text += "\nThe last filing was refused for these too:\n  - " + strings.Join(also, "\n  - ")
	}
	return r.Scrub.String(strings.TrimSpace(text)), nil
}

// planDraftNote is the sentence that names the draft of a plan card: the
// items its draft holds, or the findings of its last refused hand-in,
// for a stop of the agent time cap's kind on a plan card: empty for any
// other kind or with no draft. It is a fact of the ask's case and a line
// of its face, never part of the reason that keys the case.
func (r *planning) planDraftNote(ctx context.Context, taskID string, kind casekinds.CaseKind) (string, error) {
	if kind != casekinds.CaseAgentTimeCap {
		return "", nil
	}
	d, ok, err := r.store.PlanDraft(ctx, taskID)
	if err != nil || !ok {
		return "", err
	}
	if len(d.Items) > 0 {
		return draftHolds(d), nil
	}
	if len(d.Findings) == 0 {
		return "", nil
	}
	return fmt.Sprintf("The planner's last filing was refused for %s.", textutil.Plural(len(d.Findings), "finding", "findings")), nil
}

// draftHolds is the sentence that counts draft d's items by kind, the
// cards' rows and their briefs apart, and those stored with findings.
func draftHolds(d PlanDraft) string {
	var held []string
	found := 0
	for _, kind := range []string{draftSpec, draftCriterion, draftCard, draftBrief} {
		n := 0
		for _, it := range d.Items {
			if it.Kind == kind {
				n++
				found += min(len(it.Findings), 1)
			}
		}
		switch {
		case n == 0:
		case kind == draftSpec:
			held = append(held, "a spec")
		default:
			held = append(held, textutil.Plural(n, kind, plural(kind)))
		}
	}
	return fmt.Sprintf("The planner's draft holds %s, %d of them with findings.", textutil.AndList(held), found)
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
		// one finding: the fit drops it whole, before the draft's rows each step's brief adds last
		findings = append(slices.Clone(findings), strings.Join(rec.findings, "\n"))
		extra.branches = rec.branches
		prior.Session = plans.StepReplan
		prior.Heading = "The records of the plan's old cards, as factoryd copied them when this session started."
		fenced = append([]string{recordHead}, rec.work...)
	}
	if step := alerts.LastStep(tl, stepToPlan); step != nil {
		work, _ := step["work_so_far"].(string)
		fenced = append(fenced, workSoFarHead+sanitize.Inbound(work))
	}
	if len(fenced) > 0 {
		prior.Body = strings.Join(fenced, "\n\n")
		extra.record = &sessionfacts.CarryState{Prior: prior, Files: rec.files}
	}
	return extra, findings, nil
}

// outlined are the endings of the files outline reads.
var outlined = []string{".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".py"}

// readHeavy is the result bytes past which a session's reads crowd its
// context: 64k tokens at 4 bytes a token.
const readHeavy = 256 << 10

// readsFinding tells the next planner session, of tools, what the last
// one read and the way to read less, when its tool calls took half its
// time or past readHeavy bytes, "" else: light reads change nothing the
// next session does. With outline, the code files go through it.
func readsFinding(work sessionWork, tools []string) string {
	paths := work.reads
	if len(paths) == 0 || work.toolTime*2 < work.ran && work.toolBytes < readHeavy {
		return ""
	}
	read := fmt.Sprintf("the planner session read %d files before it ended, %d bytes in %s of tool calls: %s. Their text ended with it",
		len(paths), work.toolBytes, work.toolTime.Round(time.Millisecond), textutil.Truncate(strings.Join(paths, ", "), maxPlanEcho))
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
	return read + ": " + way
}

// judgeFiling judges plan p, the whole plan a run's last planner step
// filed, under the version in force and the record f read: cards are the
// findings p's cards were stored with on their own.
// The plan cuts the stage filingStage names (handInFindings). found
// refuses it; else raw and sha are the plan to store as the task's next
// revision, the newest's stored row for a re-file of the newest by value.
func (r *planning) judgeFiling(ctx context.Context, f planFiling, p plans.Plan, cards []string) (_ plans.Plan, raw json.RawMessage, sha string, found []string, err error) {
	t, st, taskID := f.t, f.st, f.t.ID
	pins, unread := r.companionPins(ctx, f.v, t.Repository)
	if len(unread) > 0 {
		return p, nil, "", unread, nil
	}
	for i := range p.Cards {
		p.Cards[i].Companions = pins
	}
	if p, found = handInFindings(f, p, cards); len(found) > 0 {
		return p, nil, "", found, nil
	}
	// a re-file of the newest revision by value: already stored. By
	// value, not by hash: the stored row's hash can drift (a settled
	// card gains its issue number) while the plan is the same.
	if st.newest != nil && reflect.DeepEqual(*st.newest, p) {
		rev, _, err := r.store.PlanRevision(ctx, taskID, st.revision)
		return p, rev.Plan, rev.SHA256, nil, err
	}
	if st.newest != nil {
		answered, err := r.answeredQuestions(ctx, taskID, st.revision)
		if err != nil {
			return p, nil, "", nil, err
		}
		for i, q := range p.Questions {
			if a := r.answeredText(t, q, answered); a != nil {
				found = append(found, fmt.Sprintf("plan: question %d, %q, is answered: %s. Act on the answer and leave the question out", i+1, q.Text, a.Reply()))
			}
		}
	}
	if len(found) > 0 {
		return p, nil, "", found, nil
	}
	raw, sha, err = planSHA(p)
	return p, raw, sha, nil, err
}

// filed follows revision n of plan p, hash sha, which f's hand-in
// stored: a new revision names the plan, carries its criteria and
// restarts the cards it changes, and the stored revision is held as the
// session's answer, which RunPlan returns when the session ends.
func (r *planning) filed(ctx context.Context, f planFiling, p plans.Plan, n int, sha string) (plans.PlanResult, error) {
	t, st, taskID := f.t, f.st, f.t.ID
	if n > st.revision {
		if r.Namer != nil && t.PlanName == "" {
			go r.namePlan(metrics.Detached(ctx), t, p)
		}
		if st.newest != nil {
			r.recordCriteria(ctx, taskID, n, *st.newest, p)
			r.restartChildren(ctx, t, f.repo, n, p)
		}
		detail := map[string]any{"revision": n, "cards": len(p.Cards), "sha256": sha}
		r.record(ctx, taskID, "plan_revision", detail)
		r.timeline.RecordRow(ctx, taskID, kernel.EventPlanRevision, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
	}
	gate, _, err := r.confirms(ctx, t, p)
	if err != nil {
		return plans.PlanResult{}, err
	}
	res := plans.PlanResult{Revision: n, SHA256: sha, Gate: gate}
	r.noteFiled(taskID, res)
	r.briefs.Reset(planBriefKey(taskID))
	return res, nil
}

// handInFindings are the findings the hand-in of plan f's p, a run's
// whole plan, refuses it for: items, the findings p's spec, stages,
// criteria and cards were stored with on their own, then the follow-ups',
// the stages' and the questions', and every finding its filing raises
// (filingFindings) on the whole plan, the items a run's draft copied
// untouched included, each finding once; and p as the hand-in stores it.
// The plan cuts the stage filingStage names: factoryd stamps it on the
// plan, and on each card and criterion the newest revision does not hold,
// so what an earlier stage brought in keeps its stage.
func handInFindings(f planFiling, p plans.Plan, items []string) (plans.Plan, []string) {
	st := f.st
	p = stamped(st.newest, p, filingStage(st.step, st.newest, p.Stages))
	p.Replaced = replacedSince(st.newest, p)
	p, started := integrationItems(st, p)
	p, filing := filingFindings(st, p, f.shape, f.v.Document.Limits, ProjectPins(f.v, f.t.Repository))
	found := slices.Concat(items, started, followUpFindings(stageCards(p)), stageSetFindings("plan", p, f.shape), questionBounds(p.Questions), filing)
	seen := map[string]bool{}
	return p, slices.DeleteFunc(found, func(line string) bool {
		was := seen[line]
		seen[line] = true
		return was
	})
}

// filingFindings are the findings the filing of plan p refuses it for
// under record st: the plan's (judgePlan) and the record's
// (recordFindings, replanFindings); and p with its images normalised.
func filingFindings(st replanState, p plans.Plan, shape policy.PlanShape, limits policy.Limits, pins map[string]policy.ImagePin) (plans.Plan, []string) {
	p, found := judgePlan(p, shape, limits, pins)
	return p, slices.Concat(found, recordFindings(st, p), replanFindings(st, p))
}

// replacedSince is the Replaced stamp of next, the revision after prev
// (nil: none): prev's, and each criterion of prev that next does not
// hold to the one of next that replaces it, "" for one next retires. An
// id next holds is no former one.
func replacedSince(prev *plans.Plan, next plans.Plan) map[string]string {
	if prev == nil {
		return nil
	}
	out := maps.Clone(prev.Replaced)
	for _, c := range prev.Criteria {
		if slices.ContainsFunc(next.Criteria, func(n plans.PlanCriterion) bool { return n.ID == c.ID }) {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[c.ID] = ""
		if i := slices.IndexFunc(next.Criteria, func(n plans.PlanCriterion) bool { return n.Replaces == c.ID }); i >= 0 {
			out[c.ID] = next.Criteria[i].ID
		}
	}
	for _, c := range next.Criteria {
		delete(out, c.ID)
	}
	return out
}

// planBriefKey, escalateBriefKey and delegateBriefKey are task id's keys
// in the tally of refused briefs: its planner's plan filing, its agent's
// escalate and its agent's delegate.
func planBriefKey(id string) string     { return "plan " + id }
func escalateBriefKey(id string) string { return "escalate " + id }
func delegateBriefKey(id string) string { return "delegate " + id }

// cardBriefKey is the key of card key of task id's plan draft in the
// tally: each card stored by its own put counts its own tries.
func cardBriefKey(id, key string) string { return planBriefKey(id) + " card " + key }

// newBriefSession forgets task id's refused tries: a new session's
// writer starts its filings, and each card of its draft, at the first try.
func (r *planning) newBriefSession(id string) {
	for _, key := range []string{planBriefKey(id), escalateBriefKey(id), delegateBriefKey(id)} {
		r.briefs.Reset(key)
	}
	r.briefs.ResetPrefix(cardBriefKey(id, ""))
}

// Briefs is the tally of the model writers' refused tries, which the
// delegate hand-over counts in too (DelegationDeps.Tries).
func (r *planning) Briefs() *brief.Tally { return &r.briefs }

// planNameBudget bounds one plan's naming, whole.
const planNameBudget = 2 * time.Minute

// namePlan names plan t from its first revision p, off the filing's
// path: the filing tool's answer has 30 seconds and naming may take minutes.
func (r *planning) namePlan(ctx context.Context, t kernel.Task, p plans.Plan) {
	ctx, cancel := context.WithTimeout(ctx, planNameBudget)
	defer cancel()
	var outcome string
	if p.Spec != nil {
		outcome = p.Spec.Outcome
	}
	r.Namer.Name(ctx, t, brief.CardTitle(t), outcome, p.Summary)
}

// planRevisions are plan task id's revisions 1 to n, revision i at
// index i-1, each read from the store unless read holds it already; a
// revision the store does not hold is an empty plan.
func (r *planning) planRevisions(ctx context.Context, id string, n int, read map[int]*plans.Plan) ([]plans.Plan, error) {
	out := make([]plans.Plan, n)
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

// recordCriteria writes the revision's records (the recording rule): one
// catch per criterion the revision adds, removes or revises under a new
// id, the churn join's old id, new id and time (piece 10).
func (r *planning) recordCriteria(ctx context.Context, taskID string, revision int, old, next plans.Plan) {
	delta := criteriaDelta(old, next)
	if len(delta) == 0 {
		return
	}
	details := intentLines(delta)
	if _, err := r.store.PutPlanCatches(ctx, taskID, revision, CatchCriterion, plans.FinderPlanner, details); err != nil {
		log.Printf("plan %s revision %d: its criteria records: %v", taskID, revision, err)
	}
}

// criteriaDelta is what next does to old's criteria, sorted by line: "<id>
// added", "<id> replaces <old>" for an id old holds, and "<id> removed",
// each with the promise before and after.
func criteriaDelta(old, next plans.Plan) []IntentChange {
	prev := map[string]plans.PlanCriterion{}
	for _, c := range old.Criteria {
		prev[c.ID] = c
	}
	held := map[string]bool{}
	for _, c := range next.Criteria {
		held[c.ID] = true
	}
	var details []IntentChange
	for _, c := range next.Criteria {
		was, replaced := prev[c.Replaces]
		switch _, same := prev[c.ID]; {
		case same:
		case replaced:
			details = append(details, IntentChange{What: c.ID + " replaces " + c.Replaces, Before: PromiseOf(was), After: PromiseOf(c)})
		default:
			details = append(details, IntentChange{What: c.ID + " added", After: PromiseOf(c)})
		}
	}
	for id, c := range prev {
		if !held[id] && replacesNothing(next, id) {
			details = append(details, IntentChange{What: id + " removed", Before: PromiseOf(c)})
		}
	}
	slices.SortFunc(details, func(a, b IntentChange) int { return cmp.Compare(a.What, b.What) })
	return details
}

func replacesNothing(p plans.Plan, id string) bool {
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
func (r *planning) restartChildren(ctx context.Context, t kernel.Task, repo kernel.Repo, revision int, p plans.Plan) {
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
	revisions := map[int]*plans.Plan{}
	edges := plans.PlanEdges(p)
	order := plans.PlanOrder(p, edges)
	place := map[string]int{}
	card := map[string]plans.PlanCard{}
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
		var deps []plans.Dependency
		for _, d := range dependsOn(order, edges, c.Key) {
			deps = append(deps, plans.Dependency{Issue: issue[d], Key: d})
		}
		// the card's own branch is the old card's work it was filed on; a
		// read that fails rebriefs it without the line
		start := ""
		if from, named := byRef[c.From]; c.From != "" && named {
			switch _, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(k)); {
			case errors.Is(err, kernel.ErrNotFound):
				start = goneLine(from)
			case err != nil:
				log.Printf("card %s: the plan's revision %d rebriefs it without its start line: %v", k.ID, revision, err)
			default:
				start = workLine(from)
			}
		}
		body := r.untrusted(t, CardBody(c, p, of, place[c.Key], len(order), k.Author, deps, start))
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
func (r *planning) RequestPlan(ctx context.Context, taskID string, revision int, pin int64) (plans.PlanRef, error) {
	// an attempt silent past its heartbeat timeout runs on while its retry
	// writes the same plan
	defer beatUntilDone(ctx, "request plan")()
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return plans.PlanRef{}, err
	}
	rev, ok, err := r.store.PlanRevision(ctx, taskID, revision)
	switch {
	case err != nil:
		return plans.PlanRef{}, err
	case !ok && revision == 0:
		return plans.PlanRef{}, nil
	case !ok:
		return plans.PlanRef{}, activityio.TerminalError("task %s has no plan revision %d", taskID, revision)
	}
	if revision == 0 {
		// a replan asked at the newest revision waits for its planner's
		step, pending, err := r.pendingReplan(ctx, t)
		if err != nil {
			return plans.PlanRef{}, err
		}
		if pending && step.Revision >= rev.Revision {
			return plans.PlanRef{}, nil
		}
	}
	var p plans.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		return plans.PlanRef{}, activityio.TerminalError("task %s: plan revision %d: %v", taskID, rev.Revision, err)
	}
	// the round's hold-outs are proposed before a question is stored, a
	// review model call: the questions, the confirmation and the zone then
	// reach Needs you as the plan waits
	if confirm, _, err := r.confirms(ctx, t, p); err != nil {
		return plans.PlanRef{}, err
	} else if confirm && len(p.Criteria) > 0 {
		if err := r.askHoldouts(ctx, t, rev.Revision, p); err != nil {
			return plans.PlanRef{}, err
		}
	}
	checked, due, err := r.checkIntent(ctx, t, rev.Revision, p)
	if err != nil {
		return plans.PlanRef{}, err
	}
	if err := r.AskQuestions(ctx, t, rev.Revision, p); err != nil {
		return plans.PlanRef{}, err
	}
	if err := r.AskConfirmation(ctx, t, rev.Revision, p, checked); err != nil {
		return plans.PlanRef{}, err
	}
	if due {
		if err := r.askIntent(ctx, t, rev.Revision, checked); err != nil {
			return plans.PlanRef{}, err
		}
	}
	ref := plans.PlanRef{Revision: rev.Revision, SHA256: rev.SHA256}
	asked, err := r.store.PlanQuestions(ctx, taskID, rev.Revision)
	if err != nil {
		return plans.PlanRef{}, err
	}
	open, err := r.store.OpenPlanQuestions(ctx, taskID, rev.Revision)
	switch {
	case err != nil:
		return plans.PlanRef{}, err
	case len(asked) == 0:
		v, err := r.pinnedVersion(ctx, pin)
		if err != nil {
			return plans.PlanRef{}, err
		}
		res, err := r.fileRevision(ctx, t, repo, v, rev)
		ref.Filed, ref.Refused = res.Issues, res.Refused
		return ref, err
	case open == 0:
		if ConfirmedByAnswers(asked) {
			v, err := r.pinnedVersion(ctx, pin)
			if err != nil {
				return plans.PlanRef{}, err
			}
			res, err := r.fileRevision(ctx, t, repo, v, rev)
			ref.Filed, ref.Refused, ref.Confirmed = res.Issues, res.Refused, true
			return ref, err
		}
		ref.Answered = true
		return ref, nil
	}
	if ref.Comment, err = r.postPlan(ctx, t, repo, rev.Revision, p, nil); err != nil {
		return plans.PlanRef{}, err
	}
	pending, err := r.store.ApprovalRequests(ctx, "pending")
	if err != nil {
		return plans.PlanRef{}, err
	}
	want := plans.PlanSpec{Revision: rev.Revision, SHA256: rev.SHA256}
	spec, err := json.Marshal(want)
	if err != nil {
		return plans.PlanRef{}, err
	}
	if !slices.ContainsFunc(pending, func(a kernel.ApprovalRequest) bool {
		var have plans.PlanSpec
		return a.Kind == kernel.ApprovalPlan && a.TaskID == taskID && json.Unmarshal(a.Spec, &have) == nil && have == want
	}) {
		id, err := r.store.OpenApproval(ctx, kernel.ApprovalRequest{Kind: kernel.ApprovalPlan, TaskID: taskID, Project: t.Repository, Spec: spec,
			Reason: PlanApprovalReason(rev.Revision, t.IssueNumber, len(p.Cards), open)})
		if err != nil {
			return plans.PlanRef{}, err
		}
		r.record(ctx, taskID, "approval_requested", map[string]any{"approval": id, "revision": rev.Revision, "sha256": rev.SHA256})
		r.timeline.RecordRow(ctx, taskID, kernel.EventApprovalRequested, kernel.FactoryDecider, kernel.ViaFactoryd,
			map[string]any{"approval": id, "kind": kernel.ApprovalPlan, "revision": rev.Revision, "cards": len(p.Cards)})
	}
	if t.Status != "waiting-human" {
		// waiting-human: an attempt beside this one moved it after t was read
		if err := r.store.TransitionTask(ctx, taskID, []string{"queued", "running", "waiting-human"}, "waiting-human"); err != nil {
			return plans.PlanRef{}, activityio.TerminalError("task %s is %s, cannot wait for its answers: %v", taskID, t.Status, err)
		}
		forge.MirrorTaskState(ctx, r.forgejo, t, "waiting-human")
		PullQueued(ctx, r.store, r.cfg.Workflows)
	}
	return ref, nil
}

// AskQuestions stores the questions of revision, plan p of plan task t, each
// choice with its label against what was asked (labelOffers), sanitised as
// the plan's comment is (a clicked choice is posted as the human's
// comment), records one question_asked row each when it stored them, and
// writes them to the recording rule's ledger as the planner's catches: a
// self-attack question's catch carries the attack's kind (piece 5).
func (r *planning) AskQuestions(ctx context.Context, t kernel.Task, revision int, p plans.Plan) error {
	qs := p.Questions
	if len(qs) == 0 {
		return nil
	}
	if stored, err := r.store.PlanQuestions(ctx, t.ID, revision); err != nil || len(stored) > 0 {
		return err
	}
	clean := func(text string) string { return r.asked(t, text) }
	asked := make([]plans.PlanQuestion, len(qs))
	for i, q := range qs {
		asked[i] = plans.PlanQuestion{Text: clean(q.Text), Choices: make([]string, len(q.Choices)), Origin: q.Origin,
			Recommended: clean(q.Recommended), Grounds: clean(q.Grounds)}
		for j, c := range q.Choices {
			asked[i].Choices[j] = clean(c)
		}
		for _, line := range q.Changes {
			asked[i].Changes = append(asked[i].Changes, clean(line))
		}
	}
	if err := r.labelOffers(ctx, t, p, asked); err != nil {
		return err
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
		if _, err := r.store.PutPlanCatches(ctx, t.ID, revision, CatchQuestion, plans.FinderPlanner, plain); err != nil {
			return err
		}
	}
	if len(attacks) > 0 {
		if _, err := r.store.PutPlanCatches(ctx, t.ID, revision, CatchSelfAttack, plans.FinderPlanner, attacks); err != nil {
			return err
		}
	}
	for i, q := range asked {
		r.timeline.RecordRow(ctx, t.ID, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd, PlanAskRow(q, revision, i+1))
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
func (r *planning) answeredQuestions(ctx context.Context, taskID string, revision int) ([]plans.PlanQuestion, error) {
	var out []plans.PlanQuestion
	seen := map[string]bool{}
	for n := revision; n >= 1; n-- {
		qs, err := r.store.PlanQuestions(ctx, taskID, n)
		if err != nil {
			return nil, err
		}
		for _, q := range qs {
			if q.Answered() && !seen[q.Text] && (q.Kind != plans.QuestionConfirmation || n == revision) {
				seen[q.Text] = true
				out = append(out, q)
			}
		}
	}
	return out, nil
}

// answeredText is the question of answered that a human already answered
// as plan t's question q, nil for none.
func (r *planning) answeredText(t kernel.Task, q plans.PlanQuestion, answered []plans.PlanQuestion) *plans.PlanQuestion {
	text := r.asked(t, q.Text)
	if i := slices.IndexFunc(answered, func(a plans.PlanQuestion) bool { return a.Kind != plans.QuestionConfirmation && a.Text == text }); i >= 0 {
		return &answered[i]
	}
	return nil
}

// PlanQuestionRow is the question_asked row of question index of
// revision's open questions: its choices as offers, the planner's
// recommendation with its grounds.
func PlanQuestionRow(q plans.PlanQuestion, revision, index int) map[string]any {
	row := map[string]any{"question": q.Text, "choices": q.Choices, "recommended": q.Recommended, "grounds": q.Grounds, "revision": revision, "index": index}
	if len(q.Changes) > 0 {
		row["changes"] = q.Changes
	}
	if len(q.OfferLabels) > 0 {
		row["offer_labels"] = q.OfferLabels
	}
	offers := make([]cases.QuestionChoice, len(q.Choices))
	for j, c := range q.Choices {
		offers[j] = cases.QuestionChoice{Value: c, Label: c}
	}
	if len(offers) > 0 {
		row["offers"] = offers
	}
	switch {
	case q.Kind == plans.QuestionIntent:
		row["kind"], row["change"] = q.Kind, q.Change
	case q.Recommended != "" && q.Grounds != "":
		row["recommendation"], row["recommended_by"] = q.Recommended+": "+q.Grounds, "the planner"
	}
	return row
}

// PlanAskRow is the question_asked row of question index (from 1) of plan
// revision revision, whose case keys on its words and the revision: a
// confirmation's or a question's.
func PlanAskRow(q plans.PlanQuestion, revision, index int) map[string]any {
	if q.Kind == plans.QuestionConfirmation {
		return ConfirmationRow(q, revision, index)
	}
	return PlanQuestionRow(q, revision, index)
}

// ConfirmationRow is the question_asked row of revision's confirmation q,
// asked as question index, with its why, and the change it asks to keep
// (AsksIntent).
func ConfirmationRow(q plans.PlanQuestion, revision, index int) map[string]any {
	row := map[string]any{"question": q.Text, "why": cardfaces.PlanConfirmWhy, "revision": revision, "index": index, "kind": plans.QuestionConfirmation}
	if q.AsksIntent() {
		row["change"] = q.Change
	}
	return row
}

// askConfirmation appends the confirmation question to revision's stored
// questions (the spec-intake concept, piece 5): the spec and the criteria
// shown to the humans in Needs you, a confirm fixes the criteria, a
// revise with its words carries them to the next planner round, a comment
// on the issue starts one too. Asked until answered once, and again for a
// revision that changes the spec or a criterion (confirms). A plan
// without criteria carries no spec to confirm. A revision that reads as
// the newest confirmed one (an identical re-file) is asked too, and the
// factory answers it at once in the same filing: its ask row says so,
// which pokes no one, and its answer resolves the ask's case. The
// confirmation carries the revision's intent check, checked: its label,
// and the change when the label is not inside, so a confirm keeps the
// change and the revision asks no intent question beside it (askIntent);
// such a confirmation is a human's, an identical re-file's too.
func (r *planning) AskConfirmation(ctx context.Context, t kernel.Task, revision int, p plans.Plan, checked IntentChecked) error {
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
	dropped, err := r.droppedRules(ctx, t.ID, revision, p)
	if err != nil {
		return err
	}
	q := plans.PlanQuestion{Text: r.untrusted(t, ConfirmationQuestion(revision, p, dropped)), Kind: plans.QuestionConfirmation, Intent: checked.Label}
	if len(checked.Change) > 0 && checked.Label != policy.IntentInside {
		q.Change, same = checked.Change, 0
	}
	idx, inserted, err := r.store.AppendPlanQuestion(ctx, t.ID, revision, q)
	if err != nil {
		return err
	}
	answer := fmt.Sprintf("the same plan as revision %d, confirmed there", same)
	if inserted {
		asked := PlanAskRow(q, revision, idx)
		if same > 0 {
			asked["settled"] = answer
		}
		r.timeline.RecordRow(ctx, t.ID, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd, asked)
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
	switch err := storePlanAnswers(ctx, r.store, t.ID, revision, []PlanAnswer{{Idx: idx, Text: answer, Decision: plans.DecisionConfirm}}, kernel.FactoryDecider); {
	case errors.As(err, &stale):
		return nil // a newer revision asks its own
	case err != nil && !errors.Is(err, ErrAnswered):
		return err
	}
	return r.confirmedRow(ctx, t, revision)
}

// droppedRules are the structure rules the revision before revision
// switched off and p does not.
func (r *planning) droppedRules(ctx context.Context, id string, revision int, p plans.Plan) ([]string, error) {
	if revision < 2 {
		return nil, nil
	}
	prev, _, err := r.planAt(ctx, id, revision-1)
	if err != nil || prev == nil || prev.Spec == nil {
		return nil, err
	}
	keep := cmp.Or(p.Spec, &plans.Spec{}).RulesOff
	if slices.Contains(keep, plans.RulesAll) {
		return nil, nil
	}
	return slices.DeleteFunc(slices.Clone(prev.Spec.RulesOff), func(rule string) bool { return slices.Contains(keep, rule) }), nil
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
	if err != nil || idx > len(qs) || qs[idx-1].AnsweredBy != kernel.FactoryDecider {
		return err
	}
	return r.timeline.RecordFactRow(ctx, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventPlanQuestionAnswered,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"revision": revision, "index": idx, "answer": qs[idx-1].Answer, "decision": plans.DecisionConfirm},
		IdentityKey: kernel.IdentityKey(kernel.EventPlanQuestionAnswered, t.ID, strconv.Itoa(revision), strconv.Itoa(idx))})
}

// confirms reports whether plan p of task t asks the confirmation: it
// carries criteria or switches structure rules off, and no revision's
// confirmation was answered yet or p
// changes the spec or a criterion of the newest revision whose
// confirmation was. same is that revision when p reads as it does
// (samePlanText): its confirmation stands for p, which asks none.
func (r *planning) confirms(ctx context.Context, t kernel.Task, p plans.Plan) (ask bool, same int, err error) {
	if len(p.Criteria) == 0 && (p.Spec == nil || len(p.Spec.RulesOff) == 0) {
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
func samePlanText(a, b plans.Plan) bool {
	fa, errA := foldedPlan(a)
	fb, errB := foldedPlan(b)
	return errA == nil && errB == nil && reflect.DeepEqual(fa, fb)
}

// foldedPlan is p as its JSON values, every string trimmed and its runs
// of whitespace folded to one space.
func foldedPlan(p plans.Plan) (any, error) {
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

// specChanged tells whether next changes prev's spec: its outcome, its
// glossary, the structure rules it switches off with their reason, its
// stages, or a criterion, compared by value, as revisions apart may hold
// one id with two definitions (specDelta).
func specChanged(prev, next plans.Plan) bool {
	return len(specDelta(prev, next, nil)) > 0
}

// ConfirmationQuestion is the confirmation question's text: what an
// answer does, the spec's outcome, what of the ask the replan left
// undone, the rest of the spec inline with the structure rules it
// switches off and those it dropped, the criteria by id and kind, the
// stages of a plan of more than one, and where its cards and criteria
// read.
func ConfirmationQuestion(revision int, p plans.Plan, dropped []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Confirmation of the spec and the criteria of plan revision %d: Confirm accepts them as this revision states them, and Ask for changes sends your words to the planner. A later revision that changes them asks again.",
		revision)
	if p.Spec != nil {
		if o := strings.TrimSpace(p.Spec.Outcome); o != "" {
			fmt.Fprintf(&b, "\nOutcome: %s", o)
		}
	}
	if p.NotDone != "" {
		fmt.Fprintf(&b, "\n%s%s", notDoneLead, p.NotDone)
	}
	if p.Spec != nil {
		if len(p.Spec.RulesOff) > 0 {
			fmt.Fprintf(&b, "\n%s", RulesOffConfirmation(*p.Spec))
		}
		if len(dropped) > 0 {
			fmt.Fprintf(&b, "\nThis plan no longer switches off: %s.", strings.Join(dropped, ", "))
		}
		if len(p.Spec.Glossary) > 0 {
			fmt.Fprintf(&b, "\nGlossary: %s", strings.Join(p.Spec.Glossary, "; "))
		}
	}
	ids := make([]string, len(p.Criteria))
	for i, c := range p.Criteria {
		ids[i] = c.ID + " (" + c.Kind + ")"
	}
	if len(ids) > 0 {
		fmt.Fprintf(&b, "\nCriteria: %s.", strings.Join(ids, ", "))
	}
	if names := StageNames(p); len(names) > 0 {
		fmt.Fprintf(&b, "\nStages: %s.", strings.Join(names, ", "))
	}
	b.WriteString("\nThe plan's comment on this issue lists its cards and criteria. " + DraftCards + " The factory files a draft as an issue only after this revision is confirmed.")
	return b.String()
}

// DraftCards says what a card of a revision is before its filing, on the
// confirmation and the plan read, which each add when it files.
const DraftCards = "A card with no issue is a draft whose brief is written."

// notDoneLead leads what of the ask a replan left undone, on the plan's
// comment and its confirmation.
const notDoneLead = "Left undone of the ask: "

// RulesOffConfirmation is the confirmation question's line of a spec that
// switches structure rules off.
func RulesOffConfirmation(s plans.Spec) string {
	return strings.TrimSpace(fmt.Sprintf("This plan switches off structure rules: %s. %s", s.RulesOffLine(), s.RulesOffReason))
}

// postPlan puts revision's comment on the plan's issue, with the cards'
// issues once filed, how each offered answer stands to what was asked and
// what changed against the revision before (putComment).
func (r *planning) postPlan(ctx context.Context, t kernel.Task, repo kernel.Repo, revision int, p plans.Plan, issues map[string]int64) (int64, error) {
	var prev *plans.Plan
	if revision > 1 {
		rev, ok, err := r.store.PlanRevision(ctx, t.ID, revision-1)
		if err != nil {
			return 0, err
		}
		if ok {
			prev = &plans.Plan{}
			if err := json.Unmarshal(rev.Plan, prev); err != nil {
				return 0, fmt.Errorf("plan %s revision %d: %w", t.ID, revision-1, err)
			}
		}
	}
	if len(p.Questions) > 0 {
		// the labels of the offered answers stand with the stored questions,
		// which hold the revision's own first
		stored, err := r.store.PlanQuestions(ctx, t.ID, revision)
		if err != nil {
			return 0, err
		}
		p.Questions = slices.Clone(p.Questions)
		for i := range min(len(p.Questions), len(stored)) {
			p.Questions[i].OfferLabels = stored[i].OfferLabels
		}
	}
	text := PlanComment(revision, p, prev, issues)
	if in, err := r.inside(ctx, t.ID, revision); err != nil {
		return 0, err
	} else if in {
		head, rest, _ := strings.Cut(text, "\n\n")
		text = head + " " + insideLine + "\n\n" + rest
	}
	return r.putComment(ctx, t, repo, revision, commentPlan, text)
}

// The kinds of a revision's comments on its plan's issue.
const (
	commentPlan      = "plan"
	commentQuestions = "questions"
)

// stepPlanComment records the id of a revision's comment of a kind on the
// plan's issue, so the factory edits it by its id and never finds it by
// listing the issue's comments.
const stepPlanComment = "plan_comment"

// stepPlanCommentPosts says a revision's comment of a kind is about to be
// posted: with no stepPlanComment after it, the attempt that wrote it may
// have posted the comment and died.
const stepPlanCommentPosts = "plan_comment_posts"

// putComment puts text on t's issue, sanitised, as revision's comment of
// kind: it edits the comment whose id the plan's timeline records
// (stepPlanComment), or posts one and records its id, also in place of a
// recorded one Forgejo no longer has. Only a run after one that died at its
// post looks for the comment on the issue, by its mark. It answers the
// comment's id.
func (r *planning) putComment(ctx context.Context, t kernel.Task, repo kernel.Repo, revision int, kind, text string) (int64, error) {
	body := r.Scrub.String(r.untrusted(t, text))
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return 0, fmt.Errorf("the timeline of %s: %w", t.ID, err)
	}
	id, posts := planCommentOf(tl, revision, kind)
	if id != 0 {
		if err := r.forgejo.EditIssueComment(ctx, repo.Owner, repo.Name, id, body); !errors.Is(err, kernel.ErrNotFound) {
			return id, err
		}
	}
	mark := fmt.Sprintf("plan %s revision %d %s", t.ID, revision, kind)
	if posts {
		id, err = r.forgejo.CommentMarked(ctx, repo.Owner, repo.Name, t.IssueNumber, body, mark)
	} else if err = r.timeline.Append(ctx, t.ID, stepPlanCommentPosts, map[string]any{"revision": revision, "kind": kind}); err == nil {
		id, err = r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, forge.Marked(body, mark))
	}
	if err != nil {
		return 0, err
	}
	return id, r.timeline.Append(ctx, t.ID, stepPlanComment, map[string]any{"revision": revision, "kind": kind, "comment": id})
}

// planCommentOf is the id of revision's comment of kind that timeline tl
// records last, 0 for none; posts says a post of it began since and has no
// id.
func planCommentOf(tl []byte, revision int, kind string) (id int64, posts bool) {
	for line := range bytes.SplitSeq(tl, []byte("\n")) {
		var m struct {
			Step, Kind string
			Revision   int
			Comment    int64
		}
		if json.Unmarshal(line, &m) != nil || m.Revision != revision || m.Kind != kind {
			continue
		}
		switch m.Step {
		case stepPlanComment:
			id, posts = m.Comment, false
		case stepPlanCommentPosts:
			posts = true
		}
	}
	return id, posts
}

// planFaceComment is the face of plan case c on the plan's issue: one
// comment per revision (putComment), which names the revision's
// questions at the human and c's, each with the answer its face suggests
// and the grounds (a faced one's as its face row holds it, c's as row
// asks it), and ends with next. The revision's first face posts it, each
// later one edits it, so a face that runs again writes no second one. It
// answers the comment's id.
func (r *planning) planFaceComment(ctx context.Context, t kernel.Task, repo kernel.Repo, c cases.Case, row map[string]any, next string) (int64, error) {
	revision, _ := sessionfacts.ToInt(c.Facts["revision"])
	open, err := r.store.OpenCasesOf(ctx, t.ID)
	if err != nil {
		return 0, err
	}
	asked, err := r.store.TaskEventsOfKind(ctx, t.ID, kernel.EventQuestionAsked, 200)
	if err != nil {
		return 0, err
	}
	suggested := func(detail map[string]any) string {
		line := Suggestion(detail, OffersOf(detail["offers"]))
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
		id, _ := sessionfacts.ToInt(e.Detail["case_id"])
		if _, done := recs[int64(id)]; done || e.Detail["case_kind"] == nil {
			continue
		}
		recs[int64(id)] = suggested(e.Detail)
	}
	listed := slices.DeleteFunc(open, func(k cases.Case) bool {
		rev, _ := sessionfacts.ToInt(k.Facts["revision"])
		return !planAsk(k) || rev != revision || k.Status != cases.CaseAtHuman && k.ID != c.ID
	})
	if !slices.ContainsFunc(listed, func(k cases.Case) bool { return k.ID == c.ID }) {
		listed = append(listed, c)
	}
	index := func(k cases.Case) int { n, _ := sessionfacts.ToInt(k.Facts["index"]); return n }
	slices.SortFunc(listed, func(a, b cases.Case) int { return cmp.Compare(index(a), index(b)) })
	var b strings.Builder
	fmt.Fprintf(&b, "Revision %d of the plan waits for the humans' answers in Needs you on the factory console.\n\n", revision)
	for _, k := range listed {
		question, _ := k.Facts["question"].(string)
		fmt.Fprintf(&b, "%d. %s\n%s", index(k), textutil.FirstLine(cmp.Or(question, k.Problem)), recs[k.ID])
	}
	b.WriteString("\n" + next)
	return r.putComment(ctx, t, repo, revision, commentQuestions, b.String())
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
// each card of its stage in topological order on the direct track at
// main's head, with the card's author as the cards' (plans do not nest:
// the children are direct cards); records the edges in Forgejo and
// task_deps; puts every card's issue into the plan's comment; for a
// replan, records it, which ends the replan; and takes off main the merged
// cards the revision names in take_off_main (revertTakenOff). Its result
// and children_created hold the issues of the stage's cards.
func (r *planning) fileRevision(ctx context.Context, t kernel.Task, repo kernel.Repo, v policy.Version, rev plans.PlanRevision) (ChildrenResult, error) {
	revision := rev.Revision
	shape, process, err := planShape(v, t)
	if err != nil {
		return ChildrenResult{}, err
	}
	p, err := revisionPlan(rev)
	if err != nil {
		return ChildrenResult{}, err
	}
	// a card may have ended or merged since the revision was stored: it is
	// judged again, as at its hand-in; once its filing started under this
	// replan, it passed every check, its own cards are in the record, and
	// it goes on
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return ChildrenResult{}, fmt.Errorf("the timeline of %s: %w", t.ID, err)
	}
	// no card of the revision starts on a branch that its replan drops
	switch open, err := r.dropStage(ctx, t); {
	case err != nil:
		return ChildrenResult{}, err
	case len(open) > 0:
		return ChildrenResult{}, fmt.Errorf("card %s still works on the branch of the stage that this replan drops: the revision files once it ended", strings.Join(open, ", "))
	}
	var findings []string
	if n, started := openRevision(tl, stepFiling, plans.StepReplan); !started || n != revision {
		st, err := r.replanState(ctx, t, tl, revision)
		if err != nil {
			return ChildrenResult{}, err
		}
		p, findings = filingFindings(st, p, shape, v.Document.Limits, ProjectPins(r.cfg.Policy(), t.Repository))
		if len(findings) == 0 {
			// the take-off is part of the judgment: one that conflicts goes back
			// to the planner before anything files
			conflict, err := r.takeOffStage(ctx, t, takenOff(p, slices.DeleteFunc(slices.Clone(st.old), func(k kernel.Task) bool {
				// one marked by a filing that stopped before the card ended comes again
				return !k.OffMain() || k.MergeCommit == "" || k.RevertedAt != nil && k.Status != "merged"
			})))
			if err != nil {
				return ChildrenResult{}, err
			}
			if conflict.ID != "" {
				findings = []string{fmt.Sprintf("the revision takes %[1]s off, and later work of the stage changed the same lines, so the factory cannot revert its merge alone. Leave %[1]s out of the cards to take off main, and put a card that removes its work", conflict.PlanKey)}
			}
		}
	}
	if len(findings) > 0 {
		note := fmt.Sprintf("revision %d files no cards. The planner was told:\n\n%s", revision, "- "+strings.Join(findings, "\n- "))
		r.commentOnce(ctx, t, repo, t.IssueNumber, textutil.Capitalize(r.untrusted(t, note)))
		r.planRefused(ctx, t.ID, stepFiling, findings)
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
	if _, err := r.timeline.AppendOnceFor(ctx, t.ID, stepFiling, revision, map[string]any{"revision": revision}, plans.StepReplan); err != nil {
		return ChildrenResult{}, fmt.Errorf("record %s: %w", stepFiling, err)
	}
	author := cmp.Or(t.Author, r.forgejo.BotUser)
	switches, err := r.rulesSwitches(ctx, t, repo, revision, p)
	if err != nil {
		return ChildrenResult{}, err
	}
	cards, err := r.fileChildren(ctx, t, repo, v, process, fmt.Sprintf("plan #%d", t.IssueNumber), p, author, t.AuthorWriter, revision, step.Origin, old, switches)
	if err != nil {
		return ChildrenResult{}, err
	}
	stage := map[string]bool{}
	for _, c := range stageCards(p) {
		stage[c.Key] = true
	}
	byKey := map[string]int64{}
	var issues []int64
	for _, c := range cards {
		byKey[c.PlanKey] = c.IssueNumber
		if stage[c.PlanKey] {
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
		// the pending replan kept the cards from starting (replanWait)
		PullQueued(ctx, r.store, r.cfg.Workflows)
	}
	if err := r.revertTakenOff(ctx, t, repo, revision, p); err != nil {
		return ChildrenResult{}, err
	}
	return ChildrenResult{Issues: issues}, nil
}

// takenOff are the cards of cards that revision p names in take_off_main.
func takenOff(p plans.Plan, cards []kernel.Task) []kernel.Task {
	var out []kernel.Task
	for _, k := range cards {
		if slices.Contains(p.TakeOffMain, k.PlanKey) {
			out = append(out, k)
		}
	}
	return out
}

// revertTakenOff takes off main the merged cards of plan task t that
// revision n, p, names in take_off_main and that are still on main; the
// revision's findings let it name no other card. A filing run again finds
// the revert's own pause and goes on with it. A refusal is told on the
// plan, and the cards stay on main.
func (r *planning) revertTakenOff(ctx context.Context, t kernel.Task, repo kernel.Repo, n int, p plans.Plan) error {
	if len(p.TakeOffMain) == 0 {
		return nil
	}
	cards, err := PlanWaits(ctx, r.store, t.ID)
	if err != nil {
		return err
	}
	main := onMain(cards)
	named := byMerge(takenOff(p, main))
	var dropped []kernel.Task
	var refs, whys []string
	for _, k := range main {
		if _, off := named[k.MergeCommit]; !off {
			continue
		}
		dropped = append(dropped, k)
		// the integration card of a stage comes off with the stage's one merge
		if slices.Contains(p.TakeOffMain, k.PlanKey) {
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
	var no plans.ErrNoReplan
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

// stageBase is the branch the cards of the stage that p cuts start from:
// the stage's own, when an integration card is to merge the work of other
// cards. Main, when the stage has no such pair of cards, or when its
// integration card's row says that the stage works on main or merged already.
func (r *planning) stageBase(ctx context.Context, t kernel.Task, p plans.Plan, revision int, rows map[string]kernel.Task) (string, error) {
	cards := stageCards(p)
	i := slices.IndexFunc(cards, func(c plans.PlanCard) bool { return c.Role == kernel.RoleIntegration })
	if i < 0 || len(cards) < 2 {
		return kernel.MainBranch, nil
	}
	if row, filed := rows[cards[i].Key]; filed {
		return row.BaseBranch(), nil
	}
	return r.store.OpenStageBranch(ctx, t.Repository, t.ID, stageBranchName(t.ID, revision))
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
// from its merge in main's history (againLine). A card of an earlier stage
// is merged: its row in old stands for it, and nothing is filed, recorded
// or started for it. The filing that gives a card of the stage its issue
// records its plan_replanned row (PlanFilingFact) — the card's issue and
// key, the revision, the filing's origin and its stage's ordinal — before the issue
// is stored: a retry that fails
// anywhere in the moment runs it again and the row's identity holds it to
// one, and a card that already holds its issue — kept by this filing, or
// filed before the rows were — records none, so a legacy card stays
// unknown. A human card's moment comes before its row: the row and its
// ask land with the issue's number, in one transaction. Each card of the
// stage depends on each of switches too, the pull requests that switch
// the plan's structure rules off.
func (r *planning) fileChildren(ctx context.Context, t kernel.Task, repo kernel.Repo, v policy.Version, process, of string, p plans.Plan, approver string, writer bool, revision int, origin string, old []kernel.Task, switches []kernel.Task) ([]kernel.Task, error) {
	edges := plans.PlanEdges(p)
	order := plans.PlanOrder(p, edges)
	_, project, _ := v.ProjectOf(t.Repository)
	direct, ok := v.Processes[process].Tracks.Track(policy.TrackDirect)
	if !ok || direct.Class == "" {
		return nil, activityio.TerminalError("task %s: process %q has no direct track in configuration version %d", t.ID, process, v.ID)
	}
	byRef, rows := map[string]kernel.Task{}, map[string]kernel.Task{}
	var off []kernel.Task // their work came off the stage's branch, so no card waits for it
	for _, k := range old {
		if k.OffMain() && k.RevertedAt != nil {
			off = append(off, k)
		}
		byRef[fromRef(k)] = k
		if k.PlanKey != "" {
			rows[k.PlanKey] = k
		}
	}
	branch, err := r.stageBase(ctx, t, p, revision, rows)
	if err != nil {
		return nil, err
	}
	fork := r.forgejo.Fork(repo)
	cards := map[string]kernel.Task{}
	on := map[string]plans.Dependency{} // each key's dependency, read once
	var all []forge.WebhookIssue
	for i, c := range order {
		if earlierStage(p, c) {
			row, ok := rows[c.Key]
			if !ok {
				return nil, activityio.TerminalError("card %s of stage %s has no task", c.Key, stageCell(c.Stage))
			}
			cards[c.Key] = row
			continue
		}
		var deps []plans.Dependency
		for _, d := range dependsOn(order, edges, c.Key) {
			dep, read := on[d]
			if !read {
				k := cards[d]
				dep = plans.Dependency{TaskID: k.ID, Issue: k.IssueNumber, Key: d}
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
		for _, sw := range switches {
			deps = append(deps, plans.Dependency{TaskID: sw.ID, Issue: sw.IssueNumber, Key: kernel.SourceRulesSwitch})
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
			start, continues = againLine(from, slices.ContainsFunc(old, func(k kernel.Task) bool { return k.ID != from.ID && k.MergeCommit == from.MergeCommit })), false
		case continues:
			switch _, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(from)); {
			case errors.Is(err, kernel.ErrNotFound):
				start, continues = goneLine(from), false
			case err != nil:
				return nil, fmt.Errorf("branch head of %s: %w", from.ID, err)
			default:
				base, start = from.SHA, workLine(from)
			}
		}
		body := r.untrusted(t, CardBody(c, p, of, i+1, len(order), approver, deps, start))
		row := kernel.Task{ID: kernel.NewTaskID(), Priority: t.Priority, RiskClass: "standard",
			BudgetEUR: policy.CardBudget(v.Document.Budget, project.Budget, policy.TrackDirect, 0), Status: "queued",
			Track: policy.TrackDirect, RequiredCapabilities: []string{direct.Class}, SHA: base, Process: process,
			Objective: title + "\n\n" + body, Repository: t.Repository, Kind: "agent", Source: kernel.SourcePlan, Parent: t.ID, PlanKey: c.Key,
			Base: branch, Integration: branch != kernel.MainBranch && c.Role == kernel.RoleIntegration, Rung: c.Rung, Image: cardImage(c.Image), Author: approver, AuthorWriter: writer,
			Why: r.untrusted(t, c.Why), Summary: r.untrusted(t, c.Summary), BriefUnchecked: c.Unchecked}
		if inherits {
			row.Usage.RaisedSessions, row.Usage.RaisedTime = from.Usage.RaisedSessions, from.Usage.RaisedTime
			if ceiling := CardCeiling(v.Document, project); from.CeilingEUR > ceiling {
				row.CeilingEUR = from.CeilingEUR
			}
		}
		human := WorkflowOnly(c.Directories)
		if human {
			continues, inherits = false, false
			// a human pushes a workflow file to main
			row.Base, row.Integration = "", false
			row.Kind, row.Status, row.Track, row.Process, row.RequiredCapabilities, row.SHA = "human", cases.HumanCardStatus(row.Source), "", "", nil, ""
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
			if i := slices.IndexFunc(all, func(is forge.WebhookIssue) bool {
				return is.Poster.UserName == r.forgejo.BotUser && strings.Contains(is.Body, marker)
			}); i >= 0 {
				number = all[i].Index
			} else {
				ref, err := r.forgejo.CreateIssue(ctx, repo.Owner, repo.Name, title, brief.IssueText(brief.Text{Why: row.Why, Summary: row.Summary, Body: body})+"\n\n"+marker)
				if err != nil {
					return 0, err
				}
				number = ref.Number
			}
			fact := metrics.PlanFilingFact{Plan: t.ID, Revision: revision, Origin: origin, Card: number, Key: c.Key}
			if err := r.timeline.RecordFactRow(ctx, fact.Event(t.Repository, number, map[string]any{"stage": stageIndex(p, c.Stage) + 1})); err != nil {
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
		for _, k := range off {
			if err := r.store.RemoveTaskDeps(ctx, card.ID, []string{k.ID}); err != nil {
				return nil, err
			}
			if card.IssueNumber != 0 {
				if err := r.forgejo.SetIssueDependency(ctx, repo, card.IssueNumber, k.IssueNumber, true); err != nil {
					return nil, err
				}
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
			r.timeline.RecordEvent(ctx, card.ID, kernel.EventCardCreated, map[string]any{"by": approver, "issue": card.IssueNumber, "plan": t.ID, "track": policy.TrackDirect, "budget_eur": card.BudgetEUR})
			if inherits {
				r.recordInherited(ctx, from, card)
			}
		}
		cards[c.Key] = card
	}
	for _, c := range order {
		if earlierStage(p, c) || len(edges[c.Key]) == 0 && len(switches) == 0 {
			continue
		}
		child := cards[c.Key]
		have, err := r.forgejo.IssueDependencies(ctx, repo.Owner, repo.Name, child.IssueNumber)
		if err != nil {
			return nil, err
		}
		var issues []int64
		for _, d := range dependsOn(order, edges, c.Key) {
			if dep := on[d]; dep.DeliveredBy == 0 {
				issues = append(issues, dep.Issue)
			}
		}
		for _, sw := range switches {
			issues = append(issues, sw.IssueNumber)
		}
		for _, n := range issues {
			if !forge.DependsOnIssue(have, repo, n) {
				if err := r.forgejo.AddIssueDependency(ctx, repo, child.IssueNumber, n); err != nil {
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
		r.timeline.RecordEvent(ctx, card.ID, kernel.EventCardExtended, map[string]any{"inherited_from": from.ID, "inherited_issue": from.IssueNumber, "pool": false,
			"sessions": u.RaisedSessions, "agent_time_s": int64(u.RaisedTime / time.Second),
			"amount_eur": 0.0, "ceiling_eur": card.CeilingEUR})
	}
}

// Suggestion is the line of an ask row's suggested answer, offers its
// answers: who suggests which label, "" for none.
func Suggestion(detail map[string]any, offers []cases.AskOffer) string {
	r := cardfaces.RecommendationOf(detail)
	if r.Action == "" {
		return ""
	}
	label := ""
	for _, o := range offers {
		if o.Value == r.Action || cases.ChoicePrefix+o.Value == r.Action {
			label = o.Label
		}
	}
	if label == "" {
		a, ok := cases.AnswerOf(r.Action)
		if !ok {
			return ""
		}
		label = a.Label
	}
	return textutil.Capitalize(r.By) + " suggests “" + label + "”."
}

// OffersOf are the answers an ask row stores under offers.
func OffersOf(raw any) []cases.AskOffer {
	var out []cases.AskOffer
	if b, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// The face shows at most promiseShown characters of a criterion's promise
// in a list. The plan keeps it whole.
const promiseShown = 80

// PlanHumanAsk is the ask of plan's work card for a human, titled title: a
// workflow files card the plan waits for, which the human may hand back
// to its planner.
func PlanHumanAsk(plan kernel.Task, title string) cases.HumanAsk {
	q := WorkflowQuestion(title)
	q.Why = fmt.Sprintf("The factory's push rule keeps agents out of workflow files, so a human does this card, and plan #%d waits for it", plan.IssueNumber)
	q.Waits = "The plan waits for it."
	q.Check = "The factory does not check this. The card closes, and the plan goes on."
	q.Choices = cases.Choices(cases.ActClose+"/"+cases.VariantDone, cases.ActHandBack, cases.KeyPark)
	return cases.HumanAsk{Q: q, By: "factoryd", Asker: kernel.SourcePlan, Via: kernel.ViaFactoryd, Facts: map[string]any{"plan": plan.ID}}
}

// ErrHoldoutsOpen refuses a confirmation answer while its round's
// proposals wait for the human's okay or drop.
var ErrHoldoutsOpen = errors.New("this revision's extra promises wait to be kept or dropped")
