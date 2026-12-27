package factoryd

import (
	"fmt"
	"slices"
	"strings"

	"regexp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

func init() {
	for name, n := range map[string]int{
		"maxReviewSummary":  maxReviewSummary,
		"maxReviewFindings": maxReviewFindings,
		"maxReviewFinding":  gateresults.MaxReviewFinding,
		"maxPreCheck":       maxPreCheck,
		"maxAuditField":     maxAuditField,
		"maxAuditWhy":       maxAuditWhy,
		"maxGateText":       maxGateText,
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
	prompts.RegisterAnswer[NameAnswer]("plan-name")
	prompts.RegisterAnswer[LivenessAnswer]("liveness")
	prompts.RegisterAnswer[ScreenedAnswer]("screened-answer")
	prompts.RegisterAnswer[ThinAnswer]("thin-issue")
	prompts.RegisterAnswer[AskedAnswer]("asked-question")
	prompts.RegisterAnswer[SeveralAnswer]("several-asks")
	prompts.RegisterAnswer[ProofJudgmentAnswer]("proof-judgment")
	prompts.RegisterAnswer[FieldRepairAnswer]("field-repair")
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

// ReviewAnswer is the model review's answer. It carries one decision, the
// findings: none approves the merge, any holds it and sends the card back
// to its session (parseReview), so no answer approves over a finding. A
// follow-up holds nothing. The parser decodes Review, which holds these
// fields and the review's record.
type ReviewAnswer struct {
	Summary           string              `json:"summary" max:"maxReviewSummary" desc:"what the change does and what you found"`
	Findings          []string            `json:"findings" max:"maxReviewFindings" item:"maxReviewFinding" desc:"The faults that hold the merge. Name the file in each. Any finding sends the change back to its agent. A later review can hold only what the fix breaks, so name every fault now. Leave it empty when you would merge the change as it is."`
	FollowUps         []string            `json:"follow_ups,omitempty" max:"maxReviewFindings" item:"maxReviewFinding" desc:"The points that do not hold the merge. Name the file in each. The review comment lists them. When the input holds fix, list faults only: a wish or a remark on style has no place here."`
	StrictImprovement bool                `json:"strict_improvement" desc:"true only when the change fixes a real fault and is a strict improvement with no drawback (nothing anyone could rely on gets worse)"`
	Claims            []gateresults.Claim `json:"claims,omitempty" desc:"one per finding that says a name is absent, undefined, never called or not implemented, or that a named Go test passes or fails at the base or the head; the factory searches the repository at the head and at main for a symbol, runs a test at its ref, and drops a finding the search or run contradicts; none for other findings"`
	FixLines          []FixLine           `json:"fix_lines,omitempty" desc:"only when the input holds fix: one per finding, the line of fix that makes the fault"`
	LastFindings      []LastFindingRuling `json:"last_findings,omitempty" desc:"one per finding of the last review the input lists, by its id; none when it lists none"`
}

// FixLine names the changed line that makes a re-review's new finding.
type FixLine struct {
	Finding int    `json:"finding" desc:"the index of the finding in findings, from 0"`
	Line    string `json:"line" desc:"one line that fix adds or removes, copied whole"`
}

// LastFindingRuling is the review's ruling on one finding of its last
// review, by the finding's id.
type LastFindingRuling struct {
	ID      string `json:"id" desc:"the finding's id, as the input lists it"`
	Verdict string `json:"verdict" enum:"kept,withdrawn" desc:"withdrawn: the new head addresses the finding, or its refutation holds. kept: the finding still stands"`
	Why     string `json:"why,omitempty" max:"maxReviewFinding" desc:"kept: why the finding stands, and for a refuted one why the refutation's evidence does not hold. withdrawn: what settled it"`
}

// Faults are what the review's schema cannot say, input the call's: each
// finding of the last review the input lists ruled once by its id, a kept
// one with its why, and each new finding of a re-review on a line that
// changed since the last one.
func (a ReviewAnswer) Faults(input any) []prompts.Fault {
	var listed []reviewLastFinding
	var fix *reviewFix
	switch in := input.(type) {
	case ReviewInput:
		fix = in.Fix
		if in.LastReview != nil {
			listed = in.LastReview.Findings
		}
	case reviewPartInput:
		listed, fix = in.LastFindings, in.Fix
	}
	var out []prompts.Fault
	for i := range a.Findings {
		if fix != nil && !slices.ContainsFunc(a.FixLines, func(l FixLine) bool { return l.Finding == i && fix.changes(l.Line) }) {
			out = append(out, prompts.Fault{Line: fmt.Sprintf("findings[%d]: fix_lines holds no changed line of fix for this finding. If a line of fix makes the fault, copy that line into fix_lines. If the code was there at %s, move the finding to follow_ups", i, textutil.ShortSHA(fix.Since))})
		}
	}
	ruled := map[string]bool{}
	for i, r := range a.LastFindings {
		switch {
		case !slices.ContainsFunc(listed, func(f reviewLastFinding) bool { return f.ID == r.ID }):
			out = append(out, prompts.Fault{Line: fmt.Sprintf("last_findings[%d].id: %s is the id of no finding the input lists", i, r.ID)})
		case ruled[r.ID]:
			out = append(out, prompts.Fault{Line: fmt.Sprintf("last_findings[%d].id: %s is ruled twice: rule each finding once", i, r.ID)})
		case r.Verdict == gateresults.RulingKept && strings.TrimSpace(r.Why) == "":
			out = append(out, prompts.Fault{Line: fmt.Sprintf("last_findings[%d].why: empty: a kept finding says why it stands", i)})
		}
		ruled[r.ID] = true
	}
	for _, f := range listed {
		if !ruled[f.ID] {
			out = append(out, prompts.Fault{Line: fmt.Sprintf("last_findings: no ruling on %s: rule each finding the input lists, kept or withdrawn", f.ID)})
		}
	}
	return out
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
func (a AuditAnswer) Faults(any) []prompts.Fault {
	var out []prompts.Fault
	for i, f := range a.Findings {
		if f.Item < 1 || f.Item > len(auditItems) {
			out = append(out, prompts.Fault{Line: fmt.Sprintf("findings[%d].item: %d is not a checklist number from 1 to %d", i, f.Item, len(auditItems))})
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
func (a GateDecisionAnswer) Faults(any) []prompts.Fault {
	if a.Action == string(sessionfacts.ActionEscalate) && strings.TrimSpace(a.Recommendation) == "" {
		return []prompts.Fault{{Line: "recommendation: empty"}}
	}
	return nil
}

// DeltaAnswer is the delta planner's answer: one card.
type DeltaAnswer struct {
	Card DeltaCard `json:"card"`
}

// DeltaCard is the delta card as the planner writes it.
type DeltaCard struct {
	Title       string           `json:"title" line:"title"`
	Why         string           `json:"why" line:"why"`
	Summary     string           `json:"summary" line:"summary"`
	Brief       string           `json:"brief" line:"brief"`
	Directories []string         `json:"directories" desc:"the directories the card works in"`
	DependsOn   []string         `json:"depends_on" desc:"keys of the plan's existing cards"`
	Acceptance  []plans.PlanItem `json:"acceptance" desc:"every criterion the card closes"`
	Rung        string           `json:"rung" enum:"cheap,frontier" line:"rung"`
	RungReason  string           `json:"rung_reason,omitempty" desc:"one line on why this rung"`
	Image       string           `json:"image,omitempty" desc:"the project's pinned image the card runs on"`
}

// HoldoutAnswer is the hold-out proposer's answer.
type HoldoutAnswer struct {
	Holdouts []holdoutProposal `json:"holdouts" max:"maxHoldouts" desc:"the claims the criteria of propose_for miss; none when they cover the outcome"`
}

// Faults are what the proposals' schema cannot say, input the call's
// (holdoutInput): each id in the criterion charset and taken by no
// criterion, earlier hold-out or other proposal, each claim one
// statement, as a question is an ask and a second sentence a background
// or a compound, and no claim the same as a standing hold-out's or
// another proposal's once folded (foldedClaim).
func (a HoldoutAnswer) Faults(input any) []prompts.Fault {
	in, _ := input.(holdoutInput)
	var out []prompts.Fault
	seen, said := map[string]bool{}, map[string]bool{}
	for i, h := range a.Holdouts {
		switch id := holdoutIDOf(h.ID); {
		case !criterionID.MatchString(id):
			out = append(out, prompts.Fault{Line: fmt.Sprintf("holdouts[%d].id: %s is not 2 to 32 lowercase letters, digits and underscores, a letter first", i, h.ID)})
		case in.taken[id] || seen[id]:
			out = append(out, prompts.Fault{Line: fmt.Sprintf("holdouts[%d].id: %s is taken: name it apart", i, id)})
		}
		seen[holdoutIDOf(h.ID)] = true
		if claim := SingleSpaced(h.Claim); strings.ContainsRune(claim, '?') || len(textutil.SentenceBreaks(claim)) > 0 {
			out = append(out, prompts.Fault{Line: fmt.Sprintf("holdouts[%d].claim: one statement, no question and no second sentence", i)})
		}
		folded := foldedClaim(h.Claim)
		switch s, ok := in.claims[folded]; {
		case ok:
			out = append(out, prompts.Fault{Line: fmt.Sprintf("holdouts[%d].claim: repeats extra promise %s, %s already: propose another claim, or none", i, s.ID, s.State)})
		case said[folded]:
			out = append(out, prompts.Fault{Line: fmt.Sprintf("holdouts[%d].claim: repeats another proposal of this answer: give each claim once", i)})
		}
		said[folded] = true
	}
	return out
}

// JudgementAnswer is a judgement criterion's verdict.
type JudgementAnswer struct {
	Verdict string `json:"verdict" enum:"met,unmet"`
	Reason  string `json:"reason" max:"maxReviewFinding" desc:"one sentence on what the artifact shows; a human reads it on a card"`
}

// NameAnswer is the plan namer's name.
type NameAnswer struct {
	Name string `json:"name" max:"planNameMax" accept:"planNameAccept" desc:"short plain words saying what the plan does, fixes or enables, one line, no trailing period"`
}

// Faults are what a name's schema cannot say (planNameFault), input the
// naming ask (namingAsk).
func (a NameAnswer) Faults(input any) []prompts.Fault {
	ask, _ := input.(namingAsk)
	if f := planNameFault(a.Name, ask.taken); f != "" {
		return []prompts.Fault{{Line: "name: " + f}}
	}
	return nil
}

// LivenessAnswer is the small class's answer to a rollout's liveness ask.
type LivenessAnswer struct {
	OK bool `json:"ok" desc:"true"`
}

// criterionID admits a criterion's id and a hold-out's, which shares its charset.
var criterionID = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)

// maxJudgmentText bounds a judgment's reason and recommendation.
const maxJudgmentText = 400
