package factoryd

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func init() {
	for name, n := range map[string]int{
		"maxReviewSummary":  maxReviewSummary,
		"maxReviewFindings": maxReviewFindings,
		"maxReviewFinding":  maxReviewFinding,
		"maxPreCheck":       maxPreCheck,
		"maxAuditField":     maxAuditField,
		"maxAuditWhy":       maxAuditWhy,
		"maxGateText":       maxGateText,
		"editHeadlineMax":   editHeadlineMax,
		"editSummaryMax":    editSummaryMax,
		"editEffectMax":     editEffectMax,
		"editDetailMax":     editDetailMax,
		"planNameMax":       planNameMax,
		"planNameAccept":    planNameAccept,
		"maxHoldouts":       MaxHoldouts,
		"maxJudgmentText":   maxJudgmentText,
	} {
		prompts.RegisterLimit(name, n)
	}
	prompts.RegisterAnswer[ReviewAnswer]("review")
	prompts.RegisterAnswer[AuditAnswer]("audit")
	prompts.RegisterAnswer[GateDecisionAnswer]("gate-decision")
	prompts.RegisterAnswer[DeltaAnswer]("delta")
	prompts.RegisterAnswer[HoldoutAnswer]("holdouts")
	prompts.RegisterAnswer[JudgementAnswer]("judgement")
	prompts.RegisterAnswer[CardEditAnswer]("card-edit")
	prompts.RegisterAnswer[NameAnswer]("plan-name")
	prompts.RegisterAnswer[LivenessAnswer]("liveness")
	prompts.RegisterAnswer[ScreenedAnswer]("screened-answer")
	prompts.RegisterAnswer[ThinAnswer]("thin-issue")
	prompts.RegisterAnswer[AskedAnswer]("asked-question")
	prompts.RegisterAnswer[SeveralAnswer]("several-asks")
	prompts.RegisterAnswer[ProofJudgmentAnswer]("proof-judgment")
}

// ScreenedAnswer is the answer screener's answer, its label alone: the
// label model's or the chat model's below its bound.
type ScreenedAnswer struct {
	Clear bool `json:"clear" desc:"true: genuine and safe for an agent to act on; false: anything else"`
}

// ThinAnswer is the thin-issue check's answer, its label alone: the label
// model's or the chat model's below its bound.
type ThinAnswer struct {
	Thin bool `json:"thin" desc:"true: a fault report with nothing to reproduce or find it by; false: anything else"`
}

// AskedAnswer is the asked-question check's answer, its label alone: the
// label model's or the chat model's below its bound.
type AskedAnswer struct {
	Asks bool `json:"asks" desc:"true: the message asks a question; false: anything else"`
}

// SeveralAnswer is the several-asks check's answer, its label alone: the
// label model's or the chat model's below its bound.
type SeveralAnswer struct {
	Several bool `json:"several" desc:"true: the text asks for more than one thing; false: it asks for one"`
}

// ReviewAnswer is the model review's answer. The parser decodes Review,
// which holds these fields and the review's record.
type ReviewAnswer struct {
	Verdict           string   `json:"verdict" enum:"approve,concerns" desc:"approve when you would merge it as is, concerns otherwise"`
	Summary           string   `json:"summary" max:"maxReviewSummary" desc:"what the change does and what you found"`
	Findings          []string `json:"findings" max:"maxReviewFindings" item:"maxReviewFinding" desc:"each one concrete issue naming the file; empty for approve without remarks"`
	StrictImprovement bool     `json:"strict_improvement" desc:"true only when the change fixes a real fault and is a strict improvement with no drawback (nothing anyone could rely on gets worse)"`
	Claims            []Claim  `json:"claims,omitempty" desc:"one per finding that says a name is absent, undefined, never called or not implemented, or that a named Go test passes or fails at the base or the head; the factory searches the repository at the head and at main for a symbol, runs a test at its ref, and drops a finding the search or run contradicts; none for other findings"`
}

// AuditAnswer is the security audit's answer.
type AuditAnswer struct {
	Findings []AuditAnswerFinding `json:"findings" max:"maxPreCheck" desc:"every change that touches a checklist item, even one that looks intended, and nothing else; empty when the diff touches no item"`
}

// AuditAnswerFinding is one checklist item a change touches.
type AuditAnswerFinding struct {
	Item int    `json:"item" desc:"the item's number, 1 to 6, in this fixed checklist:\n1. secrets: keys, passwords, bearer tokens, API tokens, private keys, connection strings with credentials, in code, configuration or tests (a credential-shaped literal in a test counts: the human decides whether it is a fixture).\n2. network egress: new hosts or URLs the code reaches, NetworkPolicies, egress allowlists, proxies.\n3. RBAC and ServiceAccounts: Roles, ClusterRoles, bindings, ServiceAccounts, service account tokens.\n4. policy and workflow files: by path, the factory's policy, workflow and project files (factory/**), CI workflows (.forgejo/**, .gitea/**, .github/**), CODEOWNERS, the agents' instruction and harness files (AGENTS.md, CLAUDE.md, opencode.json). Source code is not this item, even code that names policy, workflow or risk types, functions or constants: the model review judges code.\n5. migrations: only those that drop or widen (DROP TABLE or COLUMN, a widened or removed CHECK, removed NOT NULL, UNIQUE or foreign key constraints, widened grants).\n6. sandbox contract: the worker image, pod specs, securityContext (privileged, capabilities, runAsNonRoot, readOnlyRootFilesystem), host paths and mounts, the agent harness configuration."`
	File string `json:"file,omitempty" max:"maxAuditField" desc:"the path; never quote a secret's value"`
	Line int    `json:"line,omitempty" desc:"the line in the new file, 0 for none"`
	Why  string `json:"why" max:"maxAuditWhy" desc:"one short line a human reads on a card"`
}

// Faults are what the findings' schema cannot say: each item a checklist
// number.
func (a AuditAnswer) Faults(any) []string {
	var out []string
	for i, f := range a.Findings {
		if f.Item < 1 || f.Item > len(auditItems) {
			out = append(out, fmt.Sprintf("findings[%d].item: %d is not a checklist number from 1 to %d", i, f.Item, len(auditItems)))
		}
	}
	return out
}

// GateDecisionAnswer is the gate supervisor's decision.
type GateDecisionAnswer struct {
	Action         string `json:"action" enum:"wait,retry,cancel,escalate" desc:"wait: the activity makes progress and needs more time (checks queued or running, a pod pulling its image); its bound extends once by its own length. retry: the attempt is stuck and a fresh one likely succeeds (a hung poll, a lost connection); it is stopped and runs again. cancel: it cannot succeed and no human could change that; the task fails with your diagnosis as the reason. escalate: a human must decide or act (access, infrastructure, a judgement); the task waits for a human with your diagnosis and recommendation."`
	Diagnosis      string `json:"diagnosis" max:"maxGateText" desc:"what is happening and why"`
	Recommendation string `json:"recommendation,omitempty" max:"maxGateText" desc:"what a human should do; required for escalate"`
	Answer         string `json:"answer,omitempty" desc:"the key of the human_answers entry you recommend"`
}

// Faults are what a's schema cannot say: escalate names its
// recommendation.
func (a GateDecisionAnswer) Faults(any) []string {
	if a.Action == string(ActionEscalate) && strings.TrimSpace(a.Recommendation) == "" {
		return []string{"recommendation: empty"}
	}
	return nil
}

// DeltaAnswer is the delta planner's answer: one card.
type DeltaAnswer struct {
	Card DeltaCard `json:"card"`
}

// DeltaCard is the delta card as the planner writes it.
type DeltaCard struct {
	Title       string     `json:"title" line:"title"`
	Why         string     `json:"why" line:"why"`
	Summary     string     `json:"summary" line:"summary"`
	Brief       string     `json:"brief" line:"brief"`
	Directories []string   `json:"directories" desc:"the directories the card works in"`
	DependsOn   []string   `json:"depends_on" desc:"keys of the plan's existing cards"`
	Acceptance  []PlanItem `json:"acceptance" desc:"every criterion the card closes"`
	Rung        string     `json:"rung,omitempty" enum:"cheap,frontier"`
	RungReason  string     `json:"rung_reason,omitempty"`
	Image       string     `json:"image,omitempty" desc:"the project's pinned image the card runs on"`
}

// HoldoutAnswer is the hold-out proposer's answer.
type HoldoutAnswer struct {
	Holdouts []holdoutProposal `json:"holdouts" max:"maxHoldouts" desc:"none when no claim is worth a test"`
}

// Faults are what the proposals' schema cannot say, input the call's
// (holdoutInput): each id in the criterion charset and taken by no
// criterion, earlier hold-out or other proposal, and each claim one
// statement, as a question is an ask and a second sentence a background
// or a compound.
func (a HoldoutAnswer) Faults(input any) []string {
	in, _ := input.(holdoutInput)
	var out []string
	seen := map[string]bool{}
	for i, h := range a.Holdouts {
		switch id := holdoutIDOf(h.ID); {
		case !holdoutID.MatchString(id):
			out = append(out, fmt.Sprintf("holdouts[%d].id: %s is not 2 to 32 lowercase letters, digits and underscores, a letter first", i, h.ID))
		case in.taken[id] || seen[id]:
			out = append(out, fmt.Sprintf("holdouts[%d].id: %s is taken: name it apart", i, id))
		}
		seen[holdoutIDOf(h.ID)] = true
		if claim := singleSpaced(h.Claim); strings.ContainsRune(claim, '?') || len(brief.SentenceBreaks(claim)) > 0 {
			out = append(out, fmt.Sprintf("holdouts[%d].claim: one statement, no question and no second sentence", i))
		}
	}
	return out
}

// JudgementAnswer is a judgement criterion's verdict.
type JudgementAnswer struct {
	Verdict string `json:"verdict" enum:"met,unmet"`
	Reason  string `json:"reason" max:"maxReviewFinding" desc:"one sentence on what the artifact shows; a human reads it on a card"`
}

// CardEditAnswer is the card editor's three levels of a card that needs a
// human: the headline, the summary, one effect sentence for each choice,
// and the detail.
type CardEditAnswer struct {
	Headline string       `json:"headline" max:"editHeadlineMax" desc:"the problem of this card in one sentence"`
	Summary  string       `json:"summary" max:"editSummaryMax" desc:"at most three sentences: what the card was to do, what stopped it, and why a human must decide"`
	Effects  []CardEffect `json:"effects" desc:"one sentence for each choice, under its label: what the choice causes, what it gains and what it costs in work, time or risk, and no sum of money"`
	Detail   string       `json:"detail,omitempty" max:"editDetailMax" desc:"what a careful decision needs and no field above holds, empty if nothing"`
}

// CardEffect is the effect sentence of one choice, which it names by the
// label the editor was shown.
type CardEffect struct {
	Choice string `json:"choice" desc:"the label of the choice, as the list of choices shows it"`
	Effect string `json:"effect" max:"editEffectMax" desc:"the one sentence"`
}

// The bounds of a card editor's answer, in characters.
const (
	editHeadlineMax = 110
	editSummaryMax  = 600
	editEffectMax   = 240
	editDetailMax   = 4000
)

// Faults are the faults of an edit of the facts input, which lists the
// choices: a headline of more than one sentence, a summary of more than
// three, an effect for each choice and one sentence each, no sum of money
// below the headline, and no sentence in two levels.
func (a CardEditAnswer) Faults(input any) []string {
	var faults []string
	if n := len(sentencesOf(a.Headline)); n > 1 {
		faults = append(faults, fmt.Sprintf("`headline` holds %d sentences: write one", n))
	}
	if n := len(sentencesOf(a.Summary)); n > 3 {
		faults = append(faults, fmt.Sprintf("`summary` holds %d sentences: write at most three", n))
	}
	var in struct {
		Choices []struct {
			Label string `json:"label"`
		} `json:"choices"`
	}
	if raw, err := json.Marshal(input); err == nil {
		_ = json.Unmarshal(raw, &in)
	}
	var labels []string
	for _, c := range in.Choices {
		labels = append(labels, c.Label)
	}
	listed := map[string]int{}
	var unknown, effectText []string
	for _, e := range a.Effects {
		listed[e.Choice]++
		effectText = append(effectText, e.Effect)
		switch n := len(sentencesOf(e.Effect)); {
		case !slices.Contains(labels, e.Choice):
			if !slices.Contains(unknown, e.Choice) {
				unknown = append(unknown, e.Choice)
			}
		case n == 0:
			faults = append(faults, fmt.Sprintf("`effects` holds no sentence for the choice %q: say what it causes", e.Choice))
		case n > 1:
			faults = append(faults, fmt.Sprintf("`effects` holds %d sentences for the choice %q: write one", n, e.Choice))
		}
	}
	var missing []string
	for _, l := range labels {
		switch listed[l] {
		case 0:
			missing = append(missing, l)
		case 1:
		default:
			faults = append(faults, fmt.Sprintf("`effects` names the choice %q %d times: keep one sentence for it", l, listed[l]))
		}
	}
	if len(missing) > 0 {
		faults = append(faults, fmt.Sprintf("`effects` has no sentence for %s: add one for each, naming the choice by its label", quotedList(missing)))
	}
	if len(unknown) > 0 {
		faults = append(faults, fmt.Sprintf("`effects` names %s, which no choice is called: the choices are %s, name each by its label", quotedList(unknown), quotedList(labels)))
	}
	levels := []struct{ name, text string }{{"headline", a.Headline}, {"summary", a.Summary}, {"effects", strings.Join(effectText, " ")}, {"detail", a.Detail}}
	for _, l := range levels[1:] {
		if m := currencyAmount.FindString(l.text); m != "" {
			faults = append(faults, fmt.Sprintf("`%s` names the sum %q: the card shows the money next to your text. Write a count of sessions, or a session's worth, not a sum", l.name, m))
		}
	}
	seen := map[string]string{}
	for _, l := range levels {
		for _, sentence := range sentencesOf(l.text) {
			key := strings.ToLower(strings.TrimRight(sentence, ".?!"))
			if first, ok := seen[key]; ok && first != l.name {
				faults = append(faults, fmt.Sprintf("`%s` repeats the sentence %q of `%s`: state each fact in one field", l.name, sentence, first))
				continue
			}
			seen[key] = l.name
		}
	}
	return faults
}

// quotedList is labels, each quoted, as one list.
func quotedList(labels []string) string {
	q := make([]string, len(labels))
	for i, l := range labels {
		q[i] = strconv.Quote(l)
	}
	return strings.Join(q, ", ")
}

// sentencesOf are text's sentences, each on one line, none empty.
func sentencesOf(text string) []string {
	text = textutil.OneLine(text)
	if text == "" {
		return nil
	}
	var out []string
	start := 0
	for _, b := range brief.SentenceBreaks(text) {
		out = append(out, text[start:b[2]+1])
		start = b[3]
	}
	return append(out, text[start:])
}

// currencyAmount finds an amount of money in a line: a number beside a
// currency code or sign, on either side.
var currencyAmount = regexp.MustCompile(`(?i)\b(?:EUR|USD|GBP|CHF)\s?\d[\d.,]*|\d[\d.,]*\s?(?:EUR|USD|GBP|CHF|euros?|dollars?)\b|[€$£]\s?\d[\d.,]*|\d[\d.,]*\s?[€$£]`)

// NameAnswer is the plan namer's name.
type NameAnswer struct {
	Name string `json:"name" max:"planNameMax" accept:"planNameAccept" desc:"short plain words saying what the plan does, fixes or enables, one line, no trailing period"`
}

// Faults are what a name's schema cannot say (planNameFault), input the
// naming ask (namingAsk).
func (a NameAnswer) Faults(input any) []string {
	ask, _ := input.(namingAsk)
	if f := planNameFault(a.Name, ask.taken); f != "" {
		return []string{"name: " + f}
	}
	return nil
}

// LivenessAnswer is the small class's answer to a rollout's liveness ask.
type LivenessAnswer struct {
	OK bool `json:"ok" desc:"true"`
}
