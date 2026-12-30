// Package answers holds the answer types that both the gateway's filing
// tools and factoryd read: one type, its limits and its schema for each.
package answers

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// The bounds of the screening's, the reproduction's and a finding's
// answers.
const (
	MaxScreeningReasons = 10
	MaxScreeningReason  = 1000
	MaxReproCommand     = 2000
	MaxNotReproduced    = 1000
	MaxFindingEvidence  = 3
	MaxFindingWhy       = 1000
)

// The bounds of the planner's answers: a plan question's text, a card's
// summary, the reason of a drop from the draft, why the first stage comes
// first, the stages one stage builds on, and a stage's title and summary.
const (
	MaxQuestion     = 300
	MaxCardSummary  = 600
	MaxDropReason   = 300
	MaxOrderWhy     = 300
	MaxStageAfter   = 10
	MaxStageTitle   = 70
	MaxStageSummary = 600
	MaxNotDone      = 600
)

func init() {
	prompts.RegisterLimit("maxScreeningReasons", MaxScreeningReasons)
	prompts.RegisterLimit("maxScreeningReason", MaxScreeningReason)
	prompts.RegisterLimit("maxReproCommand", MaxReproCommand)
	prompts.RegisterLimit("maxNotReproduced", MaxNotReproduced)
	prompts.RegisterLimit("maxFindingEvidence", MaxFindingEvidence)
	prompts.RegisterLimit("maxFindingWhy", MaxFindingWhy)
	prompts.RegisterLimit("maxQuestion", MaxQuestion)
	prompts.RegisterLimit("maxChoice", writingguide.MaxChoice)
	prompts.RegisterLimit("maxCardSummary", MaxCardSummary)
	prompts.RegisterLimit("maxDropReason", MaxDropReason)
	prompts.RegisterLimit("maxOrderWhy", MaxOrderWhy)
	prompts.RegisterLimit("maxStageAfter", MaxStageAfter)
	prompts.RegisterLimit("maxStageTitle", MaxStageTitle)
	prompts.RegisterLimit("maxStageSummary", MaxStageSummary)
	prompts.RegisterLimit("maxNotDone", MaxNotDone)
	prompts.RegisterLimit("maxWhy", policy.WhyMax)
	prompts.RegisterAnswer[ScreeningAnswer]("screening")
	prompts.RegisterAnswer[TrackAnswer]("track")
	prompts.RegisterAnswer[IntentAnswer]("intent")
	prompts.RegisterAnswer[SpecAnswer]("spec")
	prompts.RegisterAnswer[CriteriaAnswer]("criteria")
	prompts.RegisterAnswer[CardsAnswer]("cards")
	prompts.RegisterAnswer[ReplanAnswer]("replan")
	prompts.RegisterAnswer[RevertAnswer]("revert")
}

// ScreeningAnswer is a screening's verdict: a session files it with
// file_screening.
type ScreeningAnswer struct {
	Verdict string   `json:"verdict" enum:"clear,suspect" desc:"clear: genuine and safe for an agent to act on. suspect: anything else"`
	Reasons []string `json:"reasons" max:"maxScreeningReasons" item:"maxScreeningReason" desc:"one reason each, one short line a human reads on a card, the text it rests on quoted"`
}

// ReproAnswer is a coding session's reproduction: a session files it with
// file_repro, exactly one of Command and NotReproduced, and its last call
// stands. The reproduction gate reads it.
type ReproAnswer struct {
	Command       string `json:"command,omitempty" max:"maxReproCommand" desc:"the shell command that shows the fault, run in the checked-out repository. The gate runs it at the commit that was live when the alert fired, where it must fail, and on your change, where it must pass"`
	InTest        bool   `json:"in_test,omitempty" desc:"When main no longer shows the fault and the test itself builds the state before the fix, set it. The gate then runs the command on your change alone"`
	NotReproduced string `json:"not_reproduced,omitempty" max:"maxNotReproduced" desc:"the fault you fixed without a command that shows it, and why your change fixes it"`
}

// FindingAnswer is a coding session's answer to one review finding of its
// card: a session files it with answer_finding, its last answer to a
// finding standing. Code reads each evidence at the filing, and the next
// review judges the answer by the finding's id.
type FindingAnswer struct {
	Finding  string          `json:"finding" desc:"the finding's id, in brackets before the finding in your brief"`
	Answer   string          `json:"answer" enum:"fixed,refuted" desc:"fixed: your change addresses the finding. refuted: the finding is wrong, and the evidence shows it"`
	Evidence []CheckEvidence `json:"evidence,omitempty" max:"maxFindingEvidence" desc:"what a refutation stands on, each item one kind whole: code reads each when you file, and the review reads what code read. A refutation carries one at least"`
	Why      string          `json:"why" max:"maxFindingWhy" desc:"one or two sentences: how your change addresses the finding, or how the evidence shows it wrong"`
}

// Refutation is a check-in's or a rung's word that an open review finding
// is wrong, in the shape of FindingAnswer refuted: code reads each evidence
// when the answer lands, and the next review judges the refutation by the
// finding's id.
type Refutation struct {
	Finding  string          `json:"finding" desc:"the finding's id, named before a finding of the model review in the statement"`
	Evidence []CheckEvidence `json:"evidence" max:"maxFindingEvidence" desc:"what shows the finding wrong, each item one kind whole: code reads each when you answer, and the review reads what code read"`
	Why      string          `json:"why" max:"maxFindingWhy" desc:"one or two sentences: how the evidence shows the finding wrong"`
}

// TrackAnswer is the track step's answer, its label alone: the label
// model's or the review model's below its bound.
type TrackAnswer struct {
	Track string `json:"track" enum:"direct,plan"`
}

// IntentAnswer is the intent check's answer, its label alone: the label
// model's or the review model's below its bound. The description holds
// each label with what it means of the change, the label model's choices
// too (factoryd's intentChoices).
type IntentAnswer struct {
	Label string `json:"label" enum:"inside,narrows,widens,contradicts" desc:"inside: the change keeps the plan to what the human asked, no less and no more; narrows: the change leaves out something the human asked for; widens: the change adds work the human did not ask for; contradicts: the change goes against what the human asked"`
}

// SpecAnswer is the planner's first step: a session hands in the spec
// it stored with put_spec by file_spec, with its questions.
type SpecAnswer struct {
	Questions []Question `json:"questions,omitempty" desc:"open points the spec leaves to the human: only a choice with no clearly correct answer"`
}

// SpecPut is put_spec's ask: the spec's fields, the plan's summary and
// why its first stage comes first.
type SpecPut struct {
	SpecBody
	Summary  string `json:"summary,omitempty" desc:"a paragraph: what gets built"`
	OrderWhy string `json:"order_why,omitempty" max:"maxOrderWhy" desc:"one sentence: why the first stage comes first; for a plan of more than one stage"`
}

// StagePut is put_stage's ask: one stage of the plan, a block of work
// with its own cards and gate, and its place among the stages ahead.
type StagePut struct {
	ID       string   `json:"id" desc:"lowercase letters, digits and dashes, 2 to 32; never reused for other work"`
	Title    string   `json:"title,omitempty" max:"maxStageTitle" desc:"what the stage builds"`
	Summary  string   `json:"summary,omitempty" max:"maxStageSummary" desc:"a few sentences: what the stage builds"`
	After    []string `json:"after,omitempty" max:"maxStageAfter" desc:"the ids of the earlier stages it builds on"`
	Position int      `json:"position,omitempty" desc:"its place in the build order, 1 for the first; omit it to keep its place, or to put a new stage last"`
}

// SpecBody is the spec: the outcome, the glossary, whether the work
// deploys and the structure rules the plan switches off.
type SpecBody struct {
	Outcome        string   `json:"outcome" desc:"the outcome, a few sentences"`
	Glossary       []string `json:"glossary,omitempty" desc:"one entry per component, as term: what it is"`
	Deploy         bool     `json:"deploy" desc:"true when the work changes the manifests under deploy/, such as a Secret, an environment variable, a volume or a Service. When it is true, one card has deploy/ in its directories"`
	RulesOff       []string `json:"rules_off" desc:"Structure rules that this plan breaks on purpose, as in a re-engineering: their names, or all. Empty for a plan that changes no architecture."`
	RulesOffReason string   `json:"rules_off_reason,omitempty" desc:"One sentence: why the plan must break them."`
}

// CriteriaAnswer is the planner's second step: a session hands in the
// criteria it stored with put_criterion by file_criteria.
type CriteriaAnswer struct{}

// Criterion is one criterion of the spec. The kind names the fields it uses,
// and the rest stay empty.
type Criterion struct {
	ID       string `json:"id" desc:"snake_case, unique in the plan"`
	Kind     string `json:"kind" enum:"test,invariant,judgement,human" desc:"test: names claim, inputs, expected, suite and name; the card that cites it and lists a directory holding the suite writes it. invariant: names suite alone, whose tests stay green. judgement: names claim, inputs (what the artifact a test writes must show) and prompt. human: names claim and evidence"`
	Promise  string `json:"promise" desc:"the claim in plain words, for a human who reads the board, not the plan"`
	Claim    string `json:"claim,omitempty"`
	Inputs   string `json:"inputs,omitempty"`
	Expected string `json:"expected,omitempty" desc:"the numbers the test expects"`
	Suite    string `json:"suite,omitempty" desc:"the place of the test as the project's check script takes it in check test <suite> <name>: a path inside the repository"`
	Name     string `json:"name,omitempty" desc:"the test's name, one the runner of its suite finds there"`
	Prompt   string `json:"prompt,omitempty" desc:"the pinned prompt a model judges the artifact by"`
	Evidence string `json:"evidence,omitempty" desc:"what the approver sees"`
	Replaces string `json:"replaces,omitempty" desc:"the id of a current criterion this one replaces: it leaves the plan's criteria"`
}

// CardsAnswer is the planner's third step: a session hands in the cards
// it stored with put_card by file_cards, with the questions.
type CardsAnswer struct {
	Questions []Question `json:"questions,omitempty" desc:"open points the plan leaves to the human: only a choice with no clearly correct answer"`
}

// ReplanAnswer is the replan step's hand-in, with a session's
// file_replan: the spec, the stages, the criteria and the cards are the
// draft's, which the puts and plan_drop changed, and what of the ask the
// replan leaves undone.
type ReplanAnswer struct {
	Questions []Question `json:"questions,omitempty" desc:"open points the plan leaves to the human: only a choice with no clearly correct answer"`
	NotDone   string     `json:"not_done" max:"maxNotDone" desc:"what of the ask this replan leaves undone, and why, for the human who asked; empty when it does all of it"`
}

// RevertAnswer is the revert step's answer: a session files it with
// file_revert.
type RevertAnswer struct {
	Cards []Revert `json:"cards" desc:"the merged cards whose work comes off main"`
}

// Revert is one merged card whose work comes off main.
type Revert struct {
	Key    string `json:"key" desc:"the merged card's key"`
	Reason string `json:"reason" desc:"what breaks if the card's work stays on main"`
}

// Question is an open point for a human with the choices offered.
type Question struct {
	Text        string   `json:"text" max:"maxQuestion" desc:"the question, one sentence"`
	Choices     []string `json:"choices" item:"maxChoice" desc:"two to five answers"`
	Changes     []string `json:"changes" desc:"one short line per choice, in its order: what it changes in the plan"`
	Recommended string   `json:"recommended" desc:"one of the choices, verbatim: the plan you file is built on it; answered so, the plan files as it is, any other answer sends it back to you"`
	Grounds     string   `json:"grounds" desc:"why, one sentence"`
	Origin      string   `json:"origin,omitempty" enum:"self_attack" desc:"for a question your attack on your draft found"`
}

// PlanList is plan_list's ask: the whole draft, or one list of it.
type PlanList struct {
	Of string `json:"of,omitempty" enum:"stages,criteria,cards,extra_promises" desc:"one list of the draft, or the plan's extra promises; omit it for the whole draft"`
}

// PlanRead is plan_read's ask: the spec of the draft with its summary,
// one stage or every one, one criterion or every one, one card, or one of
// the plan's extra promises or every one.
type PlanRead struct {
	Of string `json:"of" enum:"spec,stage,criterion,card,extra_promise"`
	ID string `json:"id,omitempty" desc:"the item's id or a card's key; omit it for the spec, or for every item of the kind"`
}

// PlanDrop is plan_drop's ask: one item out of the draft, and why.
type PlanDrop struct {
	Of           string `json:"of" enum:"stage,criterion,card"`
	ID           string `json:"id" desc:"the item's id: a stage's or a criterion's id or a card's key"`
	Reason       string `json:"reason" max:"maxDropReason" desc:"one line: what makes the item needless"`
	StopsRunning bool   `json:"stops_running,omitempty" desc:"A card in work has a running session, and a drop stops it. Set true to stop it on purpose. Without it, the drop is refused."`
}

// Card is one card's row of a plan, as the planner writes it: one pull
// request, one session. Its brief is stored apart (BriefWrite), and the
// stamps factoryd adds are not here.
type Card struct {
	Key         string     `json:"key" desc:"lowercase letters, digits and dashes, 2 to 32"`
	Role        string     `json:"role" enum:"foundation,feature,integration"`
	Title       string     `json:"title" line:"title"`
	Why         string     `json:"why" max:"maxWhy" line:"why"`
	Summary     string     `json:"summary" max:"maxCardSummary" line:"summary"`
	Section     string     `json:"section,omitempty" desc:"the part of a document the card builds: its path in the document repository and #heading"`
	Directories []string   `json:"directories,omitempty" desc:"paths relative to the repository's root, guidance for the card's agent"`
	DependsOn   []string   `json:"depends_on,omitempty" desc:"keys of the cards this card needs merged first"`
	FollowUps   []FollowUp `json:"follow_ups,omitempty" desc:"work this card leaves to another card of its stage, one line each; omit it when it leaves none"`
	Acceptance  []Item     `json:"acceptance"`
	Rung        string     `json:"rung,omitempty" enum:"cheap,frontier" line:"rung"`
	RungReason  string     `json:"rung_reason,omitempty" desc:"one line on why this rung"`
	Image       string     `json:"image,omitempty" desc:"the project's pinned image the card runs on; omit it for the default"`
	From        string     `json:"from,omitempty" desc:"the key of the old card whose work this card starts from"`
}

// BriefWrite is write_brief's ask: a card's whole brief.
type BriefWrite struct {
	Key  string `json:"key" desc:"the key of a card the draft holds"`
	Text string `json:"text" line:"brief"`
}

// BriefEdit is edit_brief's ask: one passage of a card's stored brief
// replaced.
type BriefEdit struct {
	Key string `json:"key" desc:"the key of a card whose brief the draft holds"`
	Old string `json:"old" desc:"the passage to replace, exactly as the brief holds it, once"`
	New string `json:"new" desc:"the text in its place; empty deletes the passage"`
}

// FollowUp is work a card leaves to another card of its filing.
type FollowUp struct {
	What string `json:"what" desc:"the work, one short line"`
	Card string `json:"card" desc:"the key of the card that does it"`
}

// Item is one acceptance item of a card.
type Item struct {
	Criterion string `json:"criterion,omitempty" desc:"the criterion id"`
	Text      string `json:"text" desc:"what the card's tests prove, with the inputs and numbers they expect"`
}
