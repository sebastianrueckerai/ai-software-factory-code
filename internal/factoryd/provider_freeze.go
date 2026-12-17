package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// FreezeResumedSentence is the resumed face's tell: the sentence a done
// freeze card carries only when its episode ended on a self-resume.
const FreezeResumedSentence = "The model class resumed on its own"

// FreezeStarted opens the line of a face that names when the card's
// freeze started: the clock of the card's ask, which each pass reads back.
const FreezeStarted = "The freeze started at "

// FreezeRefusedReset opens the part of a given-up face that keeps the
// reset and the start of a freeze that still stands.
const FreezeRefusedReset = "\n\nThe class resets at "

// FreezeRefusedSentence is the given-up face's tell.
const FreezeRefusedSentence = "Forgejo refused this card's issue"

// freezePressedSentence is the press-closed face's tell: the sentence a
// done freeze card carries when the retry press closed it.
const freezePressedSentence = "The retry press closed this card"

// FreezePressedBody is the face of class's card the retry press by closed
// at at, its instants kept in said: the reset the hold named bounds the
// press's episode, so a dated refusal before it opens the card again and a
// limit after it files a new card; a face with no reset bounds nothing,
// and a new limit files anew.
func FreezePressedBody(class, by string, at time.Time, reset string, said *kernel.Moments) string {
	body := fmt.Sprintf("Class: %s\n\n%s at %s: %s ended the freeze of the %s model class, and the waiting cards call the provider again.", class, freezePressedSentence, said.Say(at, kernel.LayoutRFC3339), by, class)
	if r, err := time.Parse(time.RFC3339, reset); err == nil {
		body += fmt.Sprintf("\n\nThe class resets at %s (the reset the provider named): if the provider refuses a call before then, this card opens again, and a limit after then files a new card.", said.Say(r, kernel.LayoutRFC3339))
	}
	return kernel.FreezeCardTitle(class) + "\n\n" + body
}

// FreezePressedFace and FreezeRefusedFace are the faces of class's done
// freeze card at the two ends no answer of its ask makes, with the
// instants they name: the retry press by closed it at at, and Forgejo
// refused its issue for good while the freeze that started at since held
// until reset. A refused card of a class that resumed passes no reset, and
// its face names neither the reset nor the start; the cause stands in the
// card's row and the log.
func FreezePressedFace(class, by string, at time.Time, reset string) (string, kernel.Moments) {
	var said kernel.Moments
	return FreezePressedBody(class, by, at, reset, &said), said
}

func FreezeRefusedFace(class string, issue int64, reset string, since time.Time) (string, kernel.Moments) {
	var said kernel.Moments
	body := fmt.Sprintf("Class: %s\n\n%s #%d for good, so the card ended: a new card speaks for the %s model class while it is frozen. "+
		"Forgejo no longer has the issue or refuses to change it, so check that issue #%d still exists.", class, FreezeRefusedSentence, issue, class, issue)
	if at, err := time.Parse(time.RFC3339, reset); err == nil {
		body += fmt.Sprintf(FreezeRefusedReset+"%s (the reset the provider named).\n%s%s.", said.Say(at, kernel.LayoutRFC3339), FreezeStarted, said.Say(since, kernel.LayoutRFC3339))
	}
	return kernel.FreezeCardTitle(class) + "\n\n" + body, said
}

// FreezeCardHolds reports whether t is a freeze card whose class's hold
// stands: open, and its face not the self-resume's, whose close is pending.
// Only such a card takes the retry press.
func FreezeCardHolds(t kernel.Task) bool {
	return t.Source == kernel.SourceFreezeCard && t.Status == "waiting-human" && !strings.Contains(t.Objective, FreezeResumedSentence)
}

// freezeClassMarker opens the line of a freeze card's objective that names
// its class, the line that matches a later event of the class to the
// class's open card.
func freezeClassMarker(class string) string { return "Class: " + class + "\n" }

// FreezeEvent is one class_frozen or class_resumed row the gateway wrote
// on the shared events table (gateway.EventRow, actor gateway).
type FreezeEvent struct {
	ID         int64
	Repository string
	TaskID     string
	At         time.Time
	Kind       string // "class_frozen" on an arm, "class_resumed" on an end
	Class      string
	Reset      string // the answered reset, RFC 3339
	Words      string // the provider's own words
}

// FreezeCardClass reads the class line of a freeze card's face: the whole
// "Class: <class>" line, never a prefix of a longer class's.
func FreezeCardClass(objective string) string {
	for _, line := range strings.Split(objective, "\n") {
		if class, ok := strings.CutPrefix(line, "Class: "); ok {
			return class
		}
	}
	return ""
}

// FreezeResumeStamp reads the closes-itself stamp of a resumed card's
// face; ok is false while the freeze card still holds.
func FreezeResumeStamp(objective string) (time.Time, bool) {
	_, after, ok := strings.Cut(objective, "The card closes itself at ")
	if !ok {
		return time.Time{}, false
	}
	stamp, _, _ := strings.Cut(after, ".")
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// OpenFreezeCards lists the open freeze cards of class, every
// repository's.
func OpenFreezeCards(ctx context.Context, s interface {
	FreezeCards(ctx context.Context, status string) ([]kernel.Task, error)
}, class string) ([]kernel.Task, error) {
	open, err := s.FreezeCards(ctx, "waiting-human")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(open, func(t kernel.Task) bool { return !ObjectiveHasClassLine(t.Objective, class) }), nil
}

// ObjectiveHasClassLine answers whether objective carries the class's
// marker as a whole line, so a close matches the class's own card only —
// the big class's press does not close bigv2's card.
func ObjectiveHasClassLine(objective, class string) bool {
	want := strings.TrimSuffix(freezeClassMarker(class), "\n")
	for _, line := range strings.Split(objective, "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// FreezeCardBody is a freeze card's face: the provider's words, the
// class, the reset with its countdown, the waiting count, and what the
// card does and does not do; its instants kept in said.
func FreezeCardBody(ev FreezeEvent, count int, now, since time.Time, said *kernel.Moments) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Class: %s\n\n", ev.Class)
	b.WriteString("The provider's limit freezes the model class: the provider refuses every model call of the class until the limit resets.\n\n")
	b.WriteString("The provider said:\n\n" + gateresults.Fenced(ev.Words) + "\n\n")
	if reset, err := time.Parse(time.RFC3339, ev.Reset); err == nil {
		fmt.Fprintf(&b, "The class resets at %s (%s). ", said.Say(reset, kernel.LayoutRFC3339), freezeCountdown(reset, now))
	} else {
		fmt.Fprintf(&b, "The class resets at %s. ", ev.Reset)
	}
	fmt.Fprintf(&b, "%s.\n%s%s.\n\n", CardsWait(count), FreezeStarted, said.Say(since, kernel.LayoutRFC3339))
	b.WriteString("This card is a notice: it does no work and takes no place among the running cards. It updates when the provider names a new reset, and closes itself five minutes after the class resumes.")
	return b.String()
}

// FreezeQuestion is the freeze card of ev's class as it asks, count cards
// waiting at now: the ask and the why line its brief writes, its text
// (FreezeCardBody), the retry that ends the freeze now and a notice's
// answers, since the factory ends the freeze by itself at the reset.
func FreezeQuestion(ev FreezeEvent, count int, now, since time.Time) cases.HumanQuestion {
	var said kernel.Moments
	body := FreezeCardBody(ev, count, now, since, &said)
	return FreezeFaceQuestion(ev.Class, body, said)
}

// FreezeFaceQuestion is the freeze card of class as it asks, body its face,
// which names the instants said.
func FreezeFaceQuestion(class, body string, said kernel.Moments) cases.HumanQuestion {
	b := cases.SourceBriefs[kernel.SourceFreezeCard](cases.BriefFacts{Name: class})
	return cases.HumanQuestion{Ask: b.Title, Why: b.Why, Info: body, Choices: cases.Choices(cases.ActRetry+"/"+cases.VariantThaw, cases.ActClose+"/"+cases.VariantNoted, cases.KeyPark),
		Happened: "The model provider refused a call of the " + class + " model class and named when its limit resets.",
		Waits:    "The cards of the class wait until the limit resets.", Moments: said}
}

// CardsWait words how many cards a class's hold freezes: "1 card of the
// class waits", "9 cards of the class wait".
func CardsWait(count int) string {
	return textutil.Plural(count, "card of the class waits", "cards of the class wait")
}

// freezeCountdown is reset's distance from now, "in 4h 59m".
func freezeCountdown(reset, now time.Time) string {
	d := reset.Sub(now)
	if d < 0 {
		d = 0
	}
	return fmt.Sprintf("in %dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

// FreezeWakeMargin is how long past a freeze's reset a consumer waits
// before it retries: the gateway's hold lapses at the reset it named (its
// parse plus one minute), and the margin keeps the retry, and a brief
// case's wake, clear of it.
const FreezeWakeMargin = 2 * time.Minute

// ProviderLimitUntil is the reset the named refusal in err's chain holds
// the class to (gateway.RefusedProviderLimit), ok false for any other
// error or a refusal whose body named no reset.
func ProviderLimitUntil(err error) (time.Time, bool) {
	var refusal *policy.Refusal
	if errors.As(err, &refusal) && refusal.Decision == gateway.RefusedProviderLimit && !refusal.Until.IsZero() {
		return refusal.Until, true
	}
	return time.Time{}, false
}

// waitUntil sleeps until at, or answers ctx's end.
func waitUntil(ctx context.Context, at time.Time) error {
	d := time.Until(at)
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// WaitingStep is a rung-2 step in progress of a repository whose model
// provider is waited on: Since is when its wait began, zero while the step
// still runs to its due, and Found what the step says.
type WaitingStep struct {
	StepID, CaseID int64
	TaskID         string
	Repository     string
	Issue          int64
	Kind           casekinds.CaseKind
	Problem        string
	Since          time.Time
	Found          string
}

// ProviderOutageQuestion is the outage card's ask over the steps waiting
// since since: the provider's newest words and the cards whose asks wait,
// ten named at most.
func ProviderOutageQuestion(waiting []WaitingStep, since, now time.Time) cases.HumanQuestion {
	b := cases.SourceBriefs[kernel.SourceProviderOutage](cases.BriefFacts{})
	q := cases.HumanQuestion{Ask: b.Title, Why: b.Why, Choices: cases.Choices(cases.ActClose+"/"+cases.VariantNoted, cases.KeyPark)}
	words := ""
	var cards []string
	for _, w := range waiting {
		if rest, ok := strings.CutPrefix(w.Found, providerWaitMark); ok && strings.TrimSpace(rest) != "" {
			words = rest
		}
		if w.Issue != 0 && !slices.Contains(cards, "#"+strconv.FormatInt(w.Issue, 10)) {
			cards = append(cards, "#"+strconv.FormatInt(w.Issue, 10))
		}
	}
	shown := cards[:min(len(cards), outageCardsShown)]
	list := textutil.AndList(shown)
	if len(cards) > len(shown) {
		list = fmt.Sprintf("%s and %d more", list, len(cards)-len(shown))
	}
	if len(cards) == 0 {
		list = "cards without an issue"
	}
	minutes := int(now.Sub(since).Round(time.Minute).Minutes())
	asks := textutil.Plural(len(waiting), "ask", "asks")
	q.Happened = fmt.Sprintf("The model provider refused the project agent's calls for %d minutes; %s wait on it.", minutes, asks)
	q.Waits = "The asks that wait on the provider come to you through this card alone, and are judged when it answers again."
	q.Info = fmt.Sprintf("The model provider has refused or not answered the project agent's calls since %s, %d minutes now. Its last words: %s\n\n"+
		"%s of %s wait on the provider and are judged when it answers again. "+
		"When a call on the big model class answers again, this card closes itself and those asks go to the factory agent at once. No agent works this card.",
		q.Moments.Say(since, kernel.LayoutWords), minutes, cmp.Or(words, "none heard"), asks, list)
	return q
}

// outageCardsShown is how many waiting cards the outage card's face names.
const outageCardsShown = 10

// ErrNoFreeze refuses a retry press on a card that holds no open provider
// freeze, naming the card's state and the action that fits.
type ErrNoFreeze string

func (e ErrNoFreeze) Error() string { return string(e) }

// FreezeEnded is why freeze card t holds no freeze a retry ends, and what
// follows: its freeze ended and the card is done, or its class resumed on
// its own and the card closes itself; "" while it holds.
func FreezeEnded(t kernel.Task) string {
	switch {
	case t.Status != "waiting-human":
		return fmt.Sprintf("the freeze of %s ended, the card is %s: nothing waits for a retry, and a new limit on the class opens a freeze card again", cases.ShownName(t), t.Status)
	case strings.Contains(t.Objective, FreezeResumedSentence):
		closes := "itself"
		if at, ok := FreezeResumeStamp(t.Objective); ok {
			closes += " at " + alerts.Stamp(at)
		}
		return fmt.Sprintf("the %s class resumed on its own and %s closes %s: nothing waits for a retry, its frozen cards wake once the class has run for five minutes, and a new limit opens a freeze card again",
			FreezeCardClass(t.Objective), cases.ShownName(t), closes)
	}
	return ""
}

// PartialPressError is a press that cleared the hold and then failed part
// of what follows: Err joins the closes and the wakes that Failed.
type PartialPressError struct{ Err error }

func (e *PartialPressError) Error() string { return "the freeze ended, but " + e.Err.Error() }

func (e *PartialPressError) Unwrap() error { return e.Err }
