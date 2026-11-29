// Package writingguide holds the factory's one guide for any text a
// person reads, and its forms, so every step that writes such text
// carries the same copy or the forms its profile names: check-in
// questions, chat answers, notifications, pokes, report lines. Not for
// progress lines, and not for output meant for other agents. Changes to
// the embedded files need the owner's OK.
package writingguide

import _ "embed"

//go:embed writing-guide.md
var Guide string

// The schema text of a card brief's fields at every filing door, one line
// each, and BriefLines, the three as one prompt's sentences.
const (
	TitleLine   = "the work, verb first, plain words, under 70 characters"
	WhyLine     = "one sentence: why this work exists"
	SummaryLine = "what gets built, what it changes, how it is checked, under 600 characters"
	BriefLines  = "title: " + TitleLine + ". why: " + WhyLine + ". summary: " + SummaryLine + "."
)

// AskWhyLine is the schema text of an escalate call's reason, the same
// line at both escalate doors: the session tool and the console chat's.
const AskWhyLine = "why the question comes up now and what waiting for the answer costs"
