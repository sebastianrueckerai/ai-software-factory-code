// Package answers holds the answer types that both the gateway's filing
// tools and factoryd read: one type, its limits and its schema for each.
package answers

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// The bounds of the screening's, the map's and the reproduction's answers.
const (
	MaxScreeningReasons = 10
	MaxScreeningReason  = 1000
	MaxMapDirs          = 40
	MaxMapDirPath       = 200
	MaxMapRole          = 160
	MaxMapConventions   = 12
	MaxMapConvention    = 200
	MaxMapCheck         = 200
	MaxReproCommand     = 2000
	MaxNotReproduced    = 1000
)

// The bounds of the planner's answers: a plan question's text and a card's
// summary.
const (
	MaxQuestion    = 300
	MaxCardSummary = 600
)

func init() {
	prompts.RegisterLimit("maxScreeningReasons", MaxScreeningReasons)
	prompts.RegisterLimit("maxScreeningReason", MaxScreeningReason)
	prompts.RegisterLimit("maxMapDirs", MaxMapDirs)
	prompts.RegisterLimit("maxMapDirPath", MaxMapDirPath)
	prompts.RegisterLimit("maxMapRole", MaxMapRole)
	prompts.RegisterLimit("maxMapConventions", MaxMapConventions)
	prompts.RegisterLimit("maxMapConvention", MaxMapConvention)
	prompts.RegisterLimit("maxMapCheck", MaxMapCheck)
	prompts.RegisterLimit("maxMapPlaces", MaxMapPlaces)
	prompts.RegisterLimit("maxReproCommand", MaxReproCommand)
	prompts.RegisterLimit("maxNotReproduced", MaxNotReproduced)
	prompts.RegisterLimit("maxQuestion", MaxQuestion)
	prompts.RegisterLimit("maxChoice", writingguide.MaxChoice)
	prompts.RegisterLimit("maxCardSummary", MaxCardSummary)
	prompts.RegisterLimit("maxWhy", policy.WhyMax)
	prompts.RegisterLimit("maxCriteria", policy.MaxCardAcceptance)
	prompts.RegisterAnswer[ScreeningAnswer]("screening")
	prompts.RegisterAnswer[SizeAnswer]("size")
	prompts.RegisterAnswer[MapAnswer]("map")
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

// SizeAnswer is a sizing's answer, its label alone: the label model's or
// the chat model's below its bound.
type SizeAnswer struct {
	Size string `json:"size" enum:"small,medium,large"`
}

// MapAnswer is the exploration step's answer: a session files it with
// file_map. Its map stands for the repository's layout, its memory for the
// code the card's work touches, and every later step reads both.
type MapAnswer struct {
	Directories []DirNote `json:"directories" max:"maxMapDirs" desc:"the directories that matter, each with its role"`
	Conventions []string  `json:"conventions" max:"maxMapConventions" item:"maxMapConvention" desc:"a convention every card follows, one line each"`
	Check       string    `json:"check" max:"maxMapCheck" desc:"the command that checks a change"`
	Memory      []Place   `json:"memory" max:"maxMapPlaces" desc:"the places of the code the card's work touches or depends on, each with its excerpt"`
}

// Place is one place of the code memory: a range of a file, the lines of it
// that matter and why. The remember tool files one.
type Place struct {
	Path    string `json:"path" desc:"relative to the repository's root"`
	From    int    `json:"from" desc:"the range's first line"`
	To      int    `json:"to" desc:"the range's last line"`
	Excerpt string `json:"excerpt" desc:"the lines of the range that matter, copied as they stand"`
	Why     string `json:"why" desc:"one line: what the card's work needs from this place"`
}

// The bounds of the code memory: the places one exploration files, the
// places a card's memory holds, an excerpt's bytes and a why line's.
const (
	MaxMapPlaces = 20
	MaxPlaces    = 30
	MaxExcerpt   = 1500
	MaxPlaceWhy  = 200
)

// DirNote is one directory of the map and what it is for.
type DirNote struct {
	Path string `json:"path" max:"maxMapDirPath" desc:"relative to the repository's root"`
	Role string `json:"role" max:"maxMapRole" desc:"what the directory holds, in one line"`
}

// SpecAnswer is the planner's first step: a session files it with
// file_spec. The keys are the plan's.
type SpecAnswer struct {
	Spec      SpecBody   `json:"spec"`
	Summary   string     `json:"summary" desc:"a paragraph: what gets built, in which order"`
	Questions []Question `json:"questions,omitempty" desc:"open points the spec leaves to the human: only a choice with no clearly correct answer"`
}

// SpecBody is the spec: the outcome, the glossary and whether the work
// deploys.
type SpecBody struct {
	Outcome  string   `json:"outcome" desc:"the outcome, a few sentences"`
	Glossary []string `json:"glossary,omitempty" desc:"one entry per component, as term: what it is"`
	Deploy   bool     `json:"deploy" desc:"true when the work changes the manifests under deploy/, such as a Secret, an environment variable, a volume or a Service. When it is true, one card has deploy/ in its directories"`
	Sites    []int    `json:"sites,omitempty" desc:"the numbers of the code memory's places that the work changes"`
}

// CriteriaAnswer is the planner's second step: a session files it with
// file_criteria.
type CriteriaAnswer struct {
	Criteria []Criterion `json:"criteria" max:"maxCriteria" desc:"the spec's proof, one object per criterion"`
}

// Criterion is one criterion of the spec. The kind names the fields it uses,
// and the rest stay empty.
type Criterion struct {
	ID       string `json:"id" pattern:"^[a-z][a-z0-9_]{1,31}$" desc:"snake_case, unique in the plan"`
	Kind     string `json:"kind" enum:"test,invariant,judgement,human" desc:"test: names claim, inputs, expected, suite and name; a card whose directories hold the suite writes it. invariant: names suite alone, a package path whose tests stay green. judgement: names claim, inputs (what the artifact a test writes must show) and prompt. human: names claim and evidence"`
	Promise  string `json:"promise" desc:"the claim in plain words, for a human who reads the board, not the plan"`
	Claim    string `json:"claim,omitempty"`
	Inputs   string `json:"inputs,omitempty"`
	Expected string `json:"expected,omitempty" desc:"the numbers the test expects"`
	Suite    string `json:"suite,omitempty" desc:"a package path such as ./..."`
	Name     string `json:"name,omitempty" desc:"the test's name, such as TestSizeBound"`
	Prompt   string `json:"prompt,omitempty" desc:"the pinned prompt a model judges the artifact by"`
	Evidence string `json:"evidence,omitempty" desc:"what the approver sees"`
	Replaces string `json:"replaces,omitempty" desc:"the id of the criterion this one changes"`
}

// CardsAnswer is the planner's third step: a session files it with
// file_cards. Its cards are the round's.
type CardsAnswer struct {
	Outline   []string   `json:"outline,omitempty" desc:"the parts of the work a later round plans, one short line each, in order; omit it when this round finishes the feature"`
	Cards     []Card     `json:"cards" desc:"the cards of this round"`
	Questions []Question `json:"questions,omitempty" desc:"open points the plan leaves to the human: only a choice with no clearly correct answer"`
}

// ReplanAnswer is the replan step's answer: the whole plan again, with a
// session's file_replan. It holds what the step changes and keeps.
type ReplanAnswer struct {
	Spec      SpecBody    `json:"spec"`
	Summary   string      `json:"summary" desc:"a paragraph: what gets built, in which order"`
	Outline   []string    `json:"outline,omitempty" desc:"the parts of the work a later round plans, one short line each, in order"`
	Criteria  []Criterion `json:"criteria" max:"maxCriteria" desc:"the spec's proof, one object per criterion"`
	Cards     []Card      `json:"cards" desc:"the revision's cards: a kept card by its key, a changed card as a new card naming the old one in from"`
	Questions []Question  `json:"questions,omitempty" desc:"open points the plan leaves to the human: only a choice with no clearly correct answer"`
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
	Choices     []string `json:"choices" item:"maxChoice" desc:"two or three answers"`
	Changes     []string `json:"changes" desc:"one short line per choice, in its order: what it changes in the plan"`
	Recommended string   `json:"recommended" desc:"one of the choices, verbatim: the plan you file is built on it; answered so, the plan files as it is, any other answer sends it back to you"`
	Grounds     string   `json:"grounds" desc:"why, one sentence"`
	Origin      string   `json:"origin,omitempty" enum:"self_attack" desc:"for a question your attack on your draft found"`
}

// Card is one card of a plan, as the planner writes it: one pull request,
// one session. The stamps factoryd adds are not here.
type Card struct {
	Key         string     `json:"key" desc:"lowercase letters, digits and dashes, 2 to 32"`
	Role        string     `json:"role" enum:"foundation,feature,integration"`
	Title       string     `json:"title" line:"title"`
	Why         string     `json:"why" max:"maxWhy" line:"why"`
	Summary     string     `json:"summary" max:"maxCardSummary" line:"summary"`
	Section     string     `json:"section,omitempty" desc:"the part of a document the card builds: its path in the document repository and #heading"`
	Brief       string     `json:"brief" line:"brief"`
	Directories []string   `json:"directories,omitempty" desc:"paths relative to the repository's root, guidance for the card's agent"`
	DependsOn   []string   `json:"depends_on,omitempty" desc:"keys of the cards this card needs merged first"`
	FollowUps   []FollowUp `json:"follow_ups,omitempty" desc:"work this card leaves to another card of this filing, one line each; omit it when it leaves none"`
	Acceptance  []Item     `json:"acceptance"`
	Size        string     `json:"size" enum:"small,medium,large" desc:"anything bigger is two cards"`
	Rung        string     `json:"rung,omitempty" enum:"cheap,frontier" desc:"the model the card starts on: cheap for routine, well-specified work, frontier for a large change; omit it to derive it from the size"`
	RungReason  string     `json:"rung_reason,omitempty" desc:"one line"`
	Image       string     `json:"image,omitempty" desc:"the project's pinned image the card runs on; omit it for the default"`
	From        string     `json:"from,omitempty" desc:"the key of the old card whose work this card starts from"`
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
