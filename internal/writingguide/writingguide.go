// Package writingguide holds the forms a writer's prompt carries: a
// writing job's own short form, the rules its text can break and the
// job's own. Not for progress lines, and not for output meant for other
// agents. Changes to the embedded files need the owner's OK.
package writingguide

// The schema text of a card brief's fields at every filing door, one line
// each, and BriefLines, the three as one prompt's sentences.
const (
	TitleLine   = "the work, verb first, plain words, under 70 characters"
	WhyLine     = "one sentence: why this work exists"
	SummaryLine = "what gets built, what it changes, how it is checked, under 600 characters"
	BriefLines  = "title: " + TitleLine + ". why: " + WhyLine + ". summary: " + SummaryLine + "."
)

// CardBriefLine is the schema text of a planned card's brief, the
// planner's and the delta planner's.
const CardBriefLine = "markdown: what to build and how it is checked"

// RungLine is the schema text of a planned card's rung, the planner's and
// the delta planner's, and the planner's finding on a card without one.
const RungLine = "the model the card starts on: cheap starts it on small, for routine, well-specified work; frontier starts it on big, for hard work"

// EscalateReasonLine is the schema text of the session tool's escalate
// reason, the story the escalate skill asks for.
const EscalateReasonLine = "the story in three short lines: what was planned, what happened with its numbers and exact error text, and what is left"
