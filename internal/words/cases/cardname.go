package cases

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// CardLogName is how a log line names card t: its issue, else its task id.
func CardLogName(t kernel.Task) string { return CardIssueOrID(kernel.Event{TaskID: t.ID}, t) }

// ShownName is how a comment, a result or a refusal a human reads names
// card t: its issue; its title, quoted, for a card with no issue, as one
// that waits for its face is; its task id for a card with neither.
func ShownName(t kernel.Task) string {
	if t.IssueNumber != 0 {
		return fmt.Sprintf("#%d", t.IssueNumber)
	}
	return cmp.Or(CardName(t, 0), t.ID)
}

// LabelOf is action's label in the vocabulary.
func LabelOf(action string) string {
	a, _ := AnswerOf(action)
	return a.Label
}

// nameTitleMax bounds the title a line names a card by, in runes.
const nameTitleMax = 70

// CardName is how a line names card t: its issue, which links it, and its
// title cut at a word to nameTitleMax runes; the title alone, quoted, for
// a card with no issue; "" for neither. issue stands in for a card with
// no issue of its own.
func CardName(t kernel.Task, issue int64) string {
	if t.IssueNumber != 0 {
		issue = t.IssueNumber
	}
	title := textutil.WordCut(brief.CardTitle(t), nameTitleMax)
	switch {
	case issue != 0 && title != "":
		return fmt.Sprintf("#%d (%s)", issue, title)
	case issue != 0:
		return fmt.Sprintf("#%d", issue)
	case title != "":
		return "“" + title + "”"
	}
	return ""
}

// CardIssueOrID is how the agent's wake names e's card: its issue, else its
// task id.
func CardIssueOrID(e kernel.Event, t kernel.Task) string {
	switch {
	case t.IssueNumber != 0:
		return fmt.Sprintf("#%d", t.IssueNumber)
	case e.IssueNumber != 0:
		return fmt.Sprintf("#%d", e.IssueNumber)
	}
	return e.TaskID
}

// AnswerWords is action as a human reads it: the label of its answer in
// the vocabulary in quotes, “Give more room”, and an action no face
// offers in words.
func AnswerWords(action string) string {
	label := LabelOf(action)
	if i := slices.IndexFunc(Vocabulary, func(a Answer) bool { return a.Action == action }); label == "" && i >= 0 {
		label = Vocabulary[i].Label
	}
	return "“" + cmp.Or(label, strings.ReplaceAll(action, "_", " ")) + "”"
}
