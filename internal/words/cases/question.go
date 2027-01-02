package cases

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// HumanCardWaits are the statuses a human card waits in before it ends:
// for its case's face, and on a human.
var HumanCardWaits = []string{"waiting-agent", "waiting-human"}

// HumanCardStatus is the status a human card of source is filed in:
// waiting-human for a source that asks at once, else waiting-agent, out of
// sight until its case's face files its issue and asks.
func HumanCardStatus(source string) string {
	if slices.Contains(askAtOnce, source) {
		return "waiting-human"
	}
	return "waiting-agent"
}

// AskQuestion is an ask as its row's question holds it: one line of at
// most 300 runes.
func AskQuestion(ask string) string {
	return textutil.Truncate(strings.Join(strings.Fields(ask), " "), 300)
}

// HumanAsk is the ask a human card is born with: the question_asked row the
// case, the board and the inbox's poke read. By is who asks, Asker the source
// the wake reads, Decider the poke's decider line ("" for none), Labels the
// issue's, which the face of a card filed with none puts on the issue it
// files.
type HumanAsk struct {
	Q                       HumanQuestion
	By, Asker, Via, Decider string
	Labels                  []string
	Facts                   map[string]any
}

// Event is the ask's question_asked row of card t: held while t waits for
// its case's face, so the case climbs and no one is poked or woken.
func (a HumanAsk) Event(t kernel.Task) kernel.Event {
	asked := map[string]any{}
	maps.Copy(asked, a.Facts)
	maps.Copy(asked, map[string]any{
		"question": AskQuestion(a.Q.Ask),
		"ask":      a.Q.Ask,
		"why":      a.Q.Why,
		"info":     a.Q.Info,
		"source":   a.Asker,
		"by":       a.By,
	})
	for key, line := range map[string]string{"happened": a.Q.Happened, "waits": a.Q.Waits, "check": a.Q.Check, "act": a.Q.Act} {
		if line != "" {
			asked[key] = line
		}
	}
	if len(a.Q.Moments) > 0 {
		asked["moments"] = a.Q.Moments
	}
	if a.Q.Recommendation != "" {
		asked["recommendation"], asked["recommended_by"] = a.Q.Recommendation, cmp.Or(a.Q.Source, "the factory")
	}
	if slices.ContainsFunc(a.Q.Choices, func(c QuestionChoice) bool { return c.Value == a.Q.Recommended && c.Value != "" }) {
		asked["preselected"] = map[string]any{"action": ChoicePrefix + a.Q.Recommended}
	}
	q := a.Q
	if len(q.Choices) == 1 && q.Choices[0].Value != AnswerPark {
		// no card has one button: the card's park joins a lone choice
		park, _ := choiceOf(KeyPark)
		q.Choices = append(slices.Clone(q.Choices), park)
	}
	if len(q.Choices) > 0 {
		asked["choices"], asked["offers"] = q.Labels(), q.Choices
	}
	if a.Decider != "" {
		asked["decider_line"] = a.Decider
	}
	if len(a.Labels) > 0 {
		asked["labels"] = a.Labels
	}
	if t.Status == "waiting-agent" {
		asked["held"] = true
	}
	return kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventQuestionAsked, Actor: kernel.FactoryDecider, Via: a.Via, Detail: asked}
}

const (
	AnswerPark = "park"
	AnswerDone = "done"
	AnswerGo   = "go"
	// AnswerSame, with a card's task id behind it (SameAs), and AnswerWait
	// answer an alert's case alone.
	AnswerSame = "same"
	AnswerWait = "wait"
)

// GoTo is the choice of a change in project, and SameAs the one of card
// task's cause.
func GoTo(project string) string { return AnswerGo + ":" + project }

func SameAs(task string) string { return AnswerSame + ":" + task }

// ChoiceTarget splits a choice that names a project or a card (GoTo, SameAs)
// into its answer and that name; a choice of no such answer is itself.
func ChoiceTarget(choice string) (answer, target string) {
	if answer, target, ok := strings.Cut(choice, ":"); ok && (answer == AnswerGo || answer == AnswerSame) {
		return answer, target
	}
	return choice, ""
}

// HumanQuestion is the question a human card asks. Source names what
// backs the recommendation: the check-in's judgment, the agent's, or a
// factoryd rule; empty without one.
type HumanQuestion struct {
	Ask            string `json:"ask"`
	Why            string `json:"why"`
	Info           string `json:"info"`
	Recommendation string `json:"recommendation,omitempty"`
	// Recommended is the value of the choice Recommendation picks, ""
	// for none: the card preselects it.
	Recommended string           `json:"recommended,omitempty"`
	Source      string           `json:"source,omitempty"`
	Choices     []QuestionChoice `json:"choices,omitempty"`
	// Happened is what the factory saw, one line with its numbers; Waits
	// what waits on the card, one sentence; Check what the factory checks
	// once a human says the work is done, "" where it checks nothing.
	Happened string `json:"happened,omitempty"`
	Waits    string `json:"waits,omitempty"`
	Check    string `json:"check,omitempty"`
	// Act is the exact command or press a human does outside the factory,
	// "" for none: the card shows it as its own block.
	Act string `json:"act,omitempty"`
	// Moments are the instants its texts name, which a screen shows in
	// the reader's zone.
	Moments kernel.Moments `json:"moments,omitempty"`
}

// ChoiceValue returns the value of the choice whose label or value words
// equal up to case, surrounding space and end punctuation, "" when the
// question has no such choice.
func (q *HumanQuestion) ChoiceValue(words string) string {
	words = ChoiceKey(words)
	for _, c := range q.Choices {
		if ChoiceKey(c.Label) == words || ChoiceKey(c.Value) == words {
			return c.Value
		}
	}
	return ""
}

// ChoiceLabel returns the label of the choice valued value, "" when the
// question has no such choice.
func (q *HumanQuestion) ChoiceLabel(value string) string {
	for _, c := range q.Choices {
		if c.Value == value {
			return c.Label
		}
	}
	return ""
}

// Offers reports whether the question has a choice valued value.
func (q *HumanQuestion) Offers(value string) bool {
	return q.ChoiceLabel(value) != ""
}

// Labels returns the choice labels, the words a click posts as the
// answer.
func (q *HumanQuestion) Labels() []string {
	out := make([]string, 0, len(q.Choices))
	for _, c := range q.Choices {
		out = append(out, c.Label)
	}
	return out
}

// QuestionChoice is one premade answer: the value the record carries and
// the label the person reads.
type QuestionChoice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ChoiceKey is the words of a choice label as ChoiceValue compares them:
// lower case, without surrounding space and end punctuation.
func ChoiceKey(s string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(s), ".!?,;: \t"))
}

// The stall card's answers: check again closes it and lets the watch run
// on, dismiss resolves the stall alert and closes it until the head
// changes.
const (
	AnswerCheckAgain = "check_again"
	AnswerDismiss    = "dismiss"
)

// AnswerRetryRoll is the failed-roll card's retry, whose work is RetryRoll.
const AnswerRetryRoll = "retry"

// askAtOnce are the sources whose human card asks a human at its filing:
// the chat's escalate, whose agent worked the problem and chose to ask, the
// month cap's and the judgment budget's cards, whose cap refuses the rungs'
// own calls, the provider freeze's card, whose limit may hold them, the
// platform deaths' card, whose fix needs the nodes' admin key, and the
// provider outage's card, whose waits no rung can judge.
var askAtOnce = []string{kernel.SourceChat, kernel.SourceMonthCap, kernel.SourceChatBudget, kernel.SourceFreezeCard, kernel.SourcePlatformDeaths, kernel.SourceProviderOutage}

// MonthWords is month, 2006-01, as its name; "this month" when it is no
// month.
func MonthWords(month string) string {
	if m, err := time.Parse("2006-01", month); err == nil {
		return m.Month().String()
	}
	return "this month"
}

// Choices are the stored Choices of the answers keys name.
func Choices(keys ...string) []QuestionChoice {
	out := make([]QuestionChoice, len(keys))
	for i, k := range keys {
		c, ok := choiceOf(k)
		if !ok {
			panic("factoryd: the vocabulary has no answer " + k)
		}
		out[i] = c
	}
	return out
}

// RungHandUp is the decision of a rung that cannot resolve: it takes no
// action and recommends one to the rung above.
const RungHandUp = "hand_up"
