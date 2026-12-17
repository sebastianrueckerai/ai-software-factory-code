package cardfaces

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// OffersOfAnswers are answers as an ask row stores them: the key, the
// label and the effect line of each.
func OffersOfAnswers(answers []cases.Answer) []cases.AskOffer {
	out := []cases.AskOffer{}
	for _, a := range answers {
		out = append(out, cases.AskOffer{Value: a.Key(), Label: a.Label, Effect: a.Effect})
	}
	return out
}

// VerdictKey is the key of the answer that action with args presses: a
// verdict on a promise other than met is that answer's variant.
func VerdictKey(action string, args map[string]any) string {
	if v, _ := args["verdict"].(string); action == cases.ActAnswerCriteria && (v == "not_met" || v == "waive") {
		return action + "/" + v
	}
	return action
}

// MostAnswers bounds the answers of one face.
const MostAnswers = 4

// AnswerHolds reports whether answer a can happen on facts f: the human's
// press of a table action with its defaults, each required field written,
// is one the table takes. Any other answer is the card's own, and its own
// door decides it. A human card takes its own choices and its end alone.
func AnswerHolds(a cases.Answer, f cases.Facts) bool {
	act, ok := cases.ActionByName(a.Action)
	switch {
	case !ok || a.Value != "":
		return true
	case cases.ChoiceKind(f.Case.Kind) && a.Action != cases.ActClose && a.Key() != cases.ActNote+"/"+cases.VariantOwnWords:
		return false
	}
	written := map[string]string{}
	for _, field := range a.Fields {
		if field.Required {
			written[field.Name] = "written"
			if len(field.Options) > 0 {
				written[field.Name] = field.Options[0].Value
			}
		}
	}
	res, err := a.Press(f, written, "")
	return err == nil && act.Refusal(f.CaseFacts, 3, res) == ""
}

// HumanActions are the actions of Actions a human may pick, in the
// table's order.
func HumanActions() []string {
	var out []string
	for _, a := range cases.Actions {
		if a.Rungs[3] {
			out = append(out, a.Name)
		}
	}
	return out
}

// The keys of a routine's answers in their other states: the undo of a
// skip, and the two other sides of who its card is for.
const (
	KeyUndoSkip   = cases.AnswerSkipRun + "/" + cases.VariantUndo
	KeyRunAlone   = cases.AnswerNeedsMe + "/" + cases.VariantAlone
	KeyFollowFile = cases.AnswerNeedsMe + "/" + cases.VariantFile
)

// SayKeys are the keys of the answers the agent offered, at most three:
// words that read as an answer of the vocabulary are the vocabulary's, so
// the agent's "End the card" never stands for the card's own end, and words
// a button cannot carry, filed before their door checked them, show on no face.
func SayKeys(f cases.Facts) []string {
	var out []string
	for _, c := range FactStrings(f.Case, "choices") {
		c = strings.TrimSpace(c)
		if !Offerable(c) || len(out) == 3 || slices.ContainsFunc(cases.Vocabulary, func(a cases.Answer) bool { return cases.ChoiceKey(a.Label) == cases.ChoiceKey(c) }) {
			continue
		}
		out = append(out, cases.SayPrefix+c)
	}
	return out
}

// AgentPick is the key of the answer the agent picked through its
// escalate's choice n, numbered from 1; "" for none, or for a choice the
// face does not offer.
func AgentPick(f cases.Facts, n int) string {
	if choices := FactStrings(f.Case, "choices"); n >= 1 && n <= len(choices) {
		if key := cases.SayPrefix + strings.TrimSpace(choices[n-1]); slices.Contains(SayKeys(f), key) {
			return key
		}
	}
	return ""
}

// Offerable says words a writer offered as an answer pass the check of a
// button.
func Offerable(words string) bool { return len(writingguide.ChoiceFaults(words)) == 0 }

// HumanMergeEffect is the effect of a human card's Merge it at head, the
// pull request's head the human reads beside it, "" before it is read.
func HumanMergeEffect(head string) string {
	if head == "" {
		return "Merges the pull request as you. The card ends."
	}
	return "Merges commit " + textutil.ShortSHA(head) + " as you. The card ends."
}

// FloorAnswers are a budget floor's answers: the overrule of the review
// when its findings stand, since no session is needed to drop them.
func FloorAnswers(f cases.Facts) []string {
	if len(f.ReviewFindings) == 0 {
		return []string{cases.ActExtend, cases.ActSuccessor, cases.ActClose, cases.ActNote}
	}
	return []string{cases.ActExtend, cases.ActReverify + "/" + cases.VariantOverrule, cases.ActSuccessor, cases.ActClose, cases.ActNote}
}

// GateFaceAnswers are the answers the face of a gate stop of activity can
// hold; review says a refused review marks the stop.
func GateFaceAnswers(activity string, review bool) []string {
	switch {
	case activity == stepnames.ActivityWaitChecks:
		return []string{cases.ActWaitChecks, cases.ActRerunChecks, cases.ActClose}
	case review:
		return []string{cases.ActExtend, cases.ActReverify + "/" + cases.VariantOverrule, cases.ActSuccessor, cases.ActClose}
	}
	return []string{cases.ActReverify, cases.ActContinue, cases.ActReplan, cases.ActClose}
}

// humanAnswers are the keys of the choices a human card's ask stores; a
// question that stores none takes the human's words.
func humanAnswers(f cases.Facts) []string {
	out := []string{}
	for _, c := range StoredChoices(f.Case) {
		out = append(out, cases.ChoicePrefix+c.Value)
	}
	if len(out) == 0 && cmp.Or(cases.FactString(f.Case, "ask"), f.Case.Problem) != "" {
		out = append(out, cases.ActNote+"/"+cases.VariantOwnWords)
	}
	return out
}

// StoredChoices are the choices the card's ask stores.
func StoredChoices(c cases.Case) []cases.QuestionChoice {
	var out []cases.QuestionChoice
	if raw, err := json.Marshal(c.Facts["offers"]); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return slices.DeleteFunc(out, func(q cases.QuestionChoice) bool { return q.Value == "" })
}
