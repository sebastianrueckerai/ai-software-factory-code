package cardfaces

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Quoted is a writer's text as a quote in markup, so a reader tells it
// from the factory's words.
func Quoted(s string) string {
	return "> " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n> ")
}

// quotedLead are the leads of a story line that quotes a writer's words.
var quotedLead = regexp.MustCompile(`^(The agent asks(, unchecked)?: |(?:The |)[A-Z][\w -]*'s (?:view|reason)(, unchecked)?: )`)

// QuotedLine splits a story line that quotes a writer into its lead and
// the words.
func QuotedLine(line string) (lead, words string, ok bool) {
	m := quotedLead.FindString(line)
	if m == "" {
		return "", "", false
	}
	return m, line[len(m):], true
}

// RefusedSentence is a session tool's words for its call the gateway
// refused: RefusalWords, and for a provider limit what the session does
// and the card's answer that ends the freeze sooner.
func RefusedSentence(what string, refused *policy.Refusal) string {
	s := RefusalWords(what, refused)
	if !refused.Until.IsZero() {
		s += ": go on without it, as the card resumes by itself at the reset. " +
			fmt.Sprintf("An approver ends the freeze sooner with the answer %q on the class's freeze card, or with a retry of a frozen card in the chat.",
				cases.Choices(cases.ActRetry + "/" + cases.VariantThaw)[0].Label)
	}
	return s
}

// RefusalWords say a call the gateway refused: what was refused, the
// decision and its reason, and for a provider limit the reset its class
// is frozen until, as the freeze card's face prints it.
func RefusalWords(what string, refused *policy.Refusal) string {
	s := fmt.Sprintf("%s was refused (%s): %s", what, refused.Decision, refused.Reason)
	if !refused.Until.IsZero() {
		s = strings.TrimSuffix(s, ".") + ". The class is frozen until " + alerts.Stamp(refused.Until)
	}
	return s
}

// FileDigestAsk is a session's digest's ask when the session gives none.
const FileDigestAsk = "Summarise this file."

// DigestAnswer is a small model's answer to an ask over text, read
// under label, as a tool hands it on: named as the model's answer, not
// the text, and with a count of its code blocks' lines that text does not
// hold, which the model wrote itself.
func DigestAnswer(label, text, answer string) string {
	s := "A small model's answer to the ask about " + label + ", not its text: " + answer
	code, absent, fenced := 0, 0, false
	for line := range strings.Lines(answer) {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "```") {
			fenced = !fenced
			continue
		}
		if !fenced || !strings.ContainsFunc(l, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			continue
		}
		code++
		if !strings.Contains(text, l) {
			absent++
		}
	}
	if absent > 0 {
		s += fmt.Sprintf("\n(%d of the %d lines in its code blocks are not in %s: the model wrote them. Read the lines themselves for the text.)", absent, code, label)
	}
	return s
}

// DigestMargin is the share of the Small window a digest call leaves free
// for the message's framing.
const DigestMargin = 50

// ReadSlack is the room a worker's one-sentence refusal needs beyond a
// file's own size.
const ReadSlack = 4 << 10

// MinDigestPart is the smallest part a digest halves to after the model
// refuses one as past its window.
const MinDigestPart = 1 << 10

// StepDigest is the timeline step of a session's digest: detail {"path",
// "calls"}, the small calls it took.
const StepDigest = "digest"

// PartsOf is the number of parts CutPart cuts text into at max bytes each.
func PartsOf(text string, max int) int {
	n := 0
	for ; text != ""; n++ {
		_, text = CutPart(text, max)
	}
	return n
}

// CutPart is the head of text of at most max bytes and the rest: cut after
// a newline when one lies in the head's second half, else at the byte
// bound, on a rune's start when the head holds one.
func CutPart(text string, max int) (string, string) {
	if len(text) <= max {
		return text, ""
	}
	cut := max
	if i := strings.LastIndexByte(text[:cut], '\n'); i >= max/2 {
		cut = i + 1
	} else {
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		if cut == 0 {
			cut = max
		}
	}
	return text[:cut], text[cut:]
}

// DigestText is d rendered, or, when err stopped its read, one line that
// says why, scrubbed by scrub: a card read keeps the rest of what it read.
func DigestText(scrub *redact.Scrubber, d carddigest.CardDigest, err error) string {
	if err != nil {
		return "digest unreadable: " + scrub.String(err.Error()) + "\n"
	}
	return d.Render()
}

// ScrubbedLine is the first line of s, scrubbed by scrub and then cut to fit
// a digest line, so a cut never leaves part of a credential.
func ScrubbedLine(scrub *redact.Scrubber, s string) string {
	return cases.FirstLineCut(scrub.String(s))
}

// SaidAsStep is s with "the card" said as step: a helper's ask stands on
// its parent's card, where "the card" reads as the parent. Quoted words
// stay as written.
func SaidAsStep(s, step string) string {
	parts := strings.Split(s, "\u201c")
	for i, p := range parts {
		quoted, rest := "", p
		if i > 0 {
			q, after, ok := strings.Cut(p, "\u201d")
			if !ok {
				continue
			}
			quoted, rest = q+"\u201d", after
		}
		parts[i] = quoted + theCard.ReplaceAllStringFunc(rest, func(m string) string {
			if m[0] == 'T' {
				return textutil.Capitalize(step)
			}
			return step
		})
	}
	return strings.Join(parts, "\u201c")
}

// CapReset is when the cap a card waits on resets, in words, "" for a card
// at no cap.
func CapReset(f cases.Facts) string {
	var decision string
	switch f.Kind {
	case casekinds.CaseDayCap:
		decision = policy.RefusedDayCap
	case casekinds.CaseMonthCap:
		decision = policy.RefusedMonthCap
	case casekinds.CaseProjectCap:
		decision = policy.RefusedProjectCap
	default:
		return ""
	}
	return f.Say(money.CapTurn(decision, capFrom(f)), kernel.LayoutWords)
}

// capFrom is when the cap a card waits on bound: when its case opened, or
// now at a question, which opened before its cap bound.
func capFrom(f cases.Facts) time.Time {
	if cases.KindRow(f.Case.Kind).Question {
		return time.Now()
	}
	return cmp.Or(f.Case.OpenedAt, time.Now())
}

// Line is s as one story line: "" when it runs past the bound.
func Line(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > StoryMax {
		return ""
	}
	return s
}

// PlannedLine names the work card f carries by its title.
func PlannedLine(f cases.Facts) string {
	t := strings.TrimRight(brief.CardTitle(f.Card), ".?! ")
	if t == "" {
		return ""
	}
	if f.Report {
		// a helper's title says what its step does to the card
		return Line(t + ".")
	}
	verb := "builds"
	if f.Planner {
		verb = "plans"
	}
	return Line(fmt.Sprintf("This card %s \u201c%s\u201d.", verb, t))
}

// TitleLine says story line l only names card t's work by its title
// (PlannedLine), which a face whose head shows the title leaves out.
func TitleLine(l string, t kernel.Task) bool {
	for _, f := range []cases.Facts{{Card: t}, {Card: t, CaseFacts: cases.CaseFacts{Planner: true}}, {Card: t, CaseFacts: cases.CaseFacts{Report: true}}} {
		if l != "" && l == PlannedLine(f) {
			return true
		}
	}
	return false
}

// Both is first and second as one story line, or the one of them that
// fits, second first.
func Both(first, second string) string {
	if l := Line(strings.TrimSpace(first + " " + second)); l != "" {
		return l
	}
	return cmp.Or(Line(second), Line(first))
}

// TimeCapLine names the agent time the card's sessions used of what it was
// given.
func TimeCapLine(f cases.Facts) string {
	switch limit, used := cases.Seconds(f.AgentTimeCapS), cases.Seconds(f.AgentTimeS); {
	case limit <= 0:
		return ""
	case f.LastSession != nil && f.LastSession.NotRun != "":
		return fmt.Sprintf("The card reached its agent time of %s, and its last session never ran: %s.", cases.MinutesWord(limit), notRanWords(f.LastSession.NotRun))
	case used >= limit:
		return "Its sessions used all " + cases.MinutesWord(limit) + " of agent time it was given."
	default:
		return fmt.Sprintf("Its sessions used %s of the %s of agent time it was given, too little left to start one more.", cases.MinutesWord(used), cases.MinutesWord(limit))
	}
}

// CapLine names the spending limit that stopped the card, with its amount
// where the policy sets one.
func CapLine(words string) func(cases.Facts) string {
	return func(f cases.Facts) string {
		amount := map[casekinds.CaseKind]float64{casekinds.CaseDayCap: f.DayCapEUR, casekinds.CaseMonthCap: f.MonthCapEUR, casekinds.CaseProjectCap: f.ProjectCapEUR}[f.Kind]
		if amount <= 0 {
			return fmt.Sprintf(words, "")
		}
		return fmt.Sprintf(words, " of "+textutil.EUR(amount)+" EUR")
	}
}

// ShareLine names what the last session spent past its share of what the
// card had left: its amount only where the money line counts more sessions.
func ShareLine(f cases.Facts) string {
	if f.SpendShare <= 0 {
		return ""
	}
	share := fmt.Sprintf("%.0f percent", 100*f.SpendShare)
	if s := f.LastSession; s != nil && s.CostEUR >= 0.005 && f.Attempts > 1 {
		return fmt.Sprintf("The last session spent %s EUR, more than %s of what the card had left, and pushed nothing.", textutil.EUR(s.CostEUR), share)
	}
	return "The last session spent more than " + share + " of what the card had left, and pushed nothing."
}

// ProgressLine says what the card's last session left behind: no change
// pushed, or how many findings were open on the head it started from,
// counting a gate's findings only once that gate judged the new head; ""
// where the facts do not say. A finding has no identity a rewording
// keeps, so the line credits the session with no fix: the left line gives
// the count open now.
func ProgressLine(f cases.Facts) string {
	s := f.LastSession
	switch {
	case s == nil || f.Planner:
		return ""
	case s.NotRun != "":
		return "The last session never ran: " + notRanWords(s.NotRun) + "."
	case !s.Pushed:
		return "The last session pushed no change."
	}
	before, word := findingsBefore(f)
	if len(before) == 0 {
		return ""
	}
	return fmt.Sprintf("Before the last session, %s %s open.", textutil.Plural(len(before), word, word+"s"), wasWere(len(before)))
}

// notRanWords says why a session's agent never ran, by NotRunOf's word.
func notRanWords(why string) string {
	switch why {
	case string(activityio.OutcomeNotStarted):
		return "its sandbox never started"
	case notRunCut:
		return "the factory ended it before the model answered its agent"
	case policy.RefusedDayCap:
		return "the factory's spending had reached its limit for the day"
	case policy.RefusedMonthCap:
		return "the factory's spending had reached its limit for the month"
	case policy.RefusedProjectCap:
		return "this project's spending had reached its limit for the month"
	case policy.RefusedBudget:
		return "the card's budget had no room for its first call"
	case gateway.RefusedProviderLimit, "error_upstream":
		return "the model provider refused its first call"
	}
	return "the factory refused its first call to the model"
}

// findingsBefore are the findings on the head the card's last session
// started from that a gate which judged the new head raised, and their
// word: the review's, the audit's, or findings.
func findingsBefore(f cases.Facts) ([]string, string) {
	s := f.LastSession
	if s == nil || !s.Pushed {
		return nil, ""
	}
	judged := func(gate string, ids []string) []string {
		if slices.Contains(s.Judged, gate) {
			return ids
		}
		return nil
	}
	review, audit := judged("review", s.Review), judged("audit", s.Audit)
	before := slices.Compact(slices.Sorted(slices.Values(slices.Concat(review, audit))))
	return before, findingWord(before, review, audit)
}

func wasWere(n int) string {
	if n == 1 {
		return "was"
	}
	return "were"
}

// uncheckedGates names the gates that have not judged the card's newest
// change, as a clause: the review, and the audit where it raised findings
// before; "" where both judged it.
func uncheckedGates(f cases.Facts) string {
	s := f.LastSession
	if s == nil || f.Head == "" {
		return ""
	}
	review, audit := !slices.Contains(s.Judged, "review"), len(s.Audit) > 0 && !slices.Contains(s.Judged, "audit")
	switch {
	case review && audit:
		return "the review and the audit have not checked the newest change yet"
	case review:
		return "the review has not checked the newest change yet"
	case audit:
		return "the audit has not checked the newest change yet"
	}
	return ""
}

// CheckFailedLine names how the check of the last session failed.
func CheckFailedLine(f cases.Facts) string {
	switch cases.FactString(f.Case, "reason_kind") {
	case sessionfacts.CheckTimeCap:
		if d, err := time.ParseDuration(cases.FactString(f.Case, cases.FactCap)); err == nil {
			return "The check of the last session stopped at its time limit of " + cases.MinutesWord(d) + "."
		}
		return "The check of the last session stopped at its time limit."
	case sessionfacts.CheckCallCap:
		return "The check of the last session stopped at its limit of model calls."
	case sessionfacts.CheckUnreadable:
		return "The check of the last session answered in a form the factory could not read."
	}
	return ""
}

// GateLine names the step a gate stop stopped, its bound and its try; on
// the review's concerns, what the last session did to them.
func GateLine(f cases.Facts) string {
	if ReviewRefused(f) {
		return cmp.Or(ProgressLine(f), "The review still raises findings on the newest change.")
	}
	d, err := time.ParseDuration(cases.FactString(f.Case, cases.FactBound))
	if err != nil {
		return ""
	}
	if f.Gate == stepnames.ActivityWaitChecks && f.NoRunner {
		return "No runner took the checks' jobs in their " + SpanWords(d) + "."
	}
	if f.Gate == stepnames.ActivityWaitChecks {
		return "The checks ran longer than their " + SpanWords(d) + "."
	}
	n, ok := sessionfacts.ToInt(f.Case.Facts[cases.FactAttempt])
	if !ok {
		return ""
	}
	try := fmt.Sprintf("on try %d", n)
	if n >= 1 && n <= len(ordinals) {
		try = "on its " + ordinals[n-1] + " try"
	}
	return fmt.Sprintf("%s ran longer than its %s %s.", cmp.Or(gateWords[f.Gate], "A step of the work"), SpanWords(d), try)
}

var ordinals = []string{"first", "second", "third", "fourth", "fifth"}

// EndedWords says how a card ended: failed, or was closed.
func EndedWords(status string) string {
	if status == "closed" {
		return "was closed"
	}
	return status
}

// InARow is the stop sentence of a stop whose case counts the sessions in
// a row that never reached a model answer (FactInARow): they are starts,
// not the sessions the money line counts.
func InARow(f cases.Facts) string {
	n, ok := sessionfacts.ToInt(f.Case.Facts[cases.FactInARow])
	if !ok {
		return ""
	}
	return textutil.Plural(n, "start", "starts") + " in a row failed."
}

// ImageWaitLine names the card and the tool an image wait waits for, the
// tool card its case names (FactToolCard, FactTool).
func ImageWaitLine(f cases.Facts) string {
	if card, ok := sessionfacts.ToInt(f.Case.Facts[cases.FactToolCard]); ok && card > 0 {
		return fmt.Sprintf("It waited 24 hours for #%d to add %s to its image, then stopped.", card, cases.FactString(f.Case, cases.FactTool))
	}
	return "It waited 24 hours for its image, then stopped."
}

func SpentLine(f cases.Facts) string {
	switch {
	case f.Attempts == 0 && f.BudgetEUR == 0:
		return "No session has run on this card."
	case f.Attempts == 0:
		return fmt.Sprintf("No session has run on its %s EUR budget yet.", textutil.EUR(f.BudgetEUR))
	case f.Kind == casekinds.CaseSessionCap:
		return fmt.Sprintf("It spent %s of %s EUR in all %s it was given.", textutil.EUR(f.SpentEUR), textutil.EUR(f.BudgetEUR), textutil.Plural(f.Attempts, "session", "sessions"))
	}
	return fmt.Sprintf("It spent %s of %s EUR in %s.", textutil.EUR(f.SpentEUR), textutil.EUR(f.BudgetEUR), textutil.Plural(f.Attempts, "session", "sessions"))
}

// LeftLine is what is left of the card's work: the open findings and the
// failed checks, and what one more session costs, as the last one did; of
// a plan's, its cards still to merge.
func LeftLine(f cases.Facts) string {
	if f.Planner {
		merged := 0
		for _, s := range f.Siblings {
			if s.Status == "merged" || s.Status == "done" {
				merged++
			}
		}
		if len(f.Siblings) == 0 {
			return ""
		}
		return fmt.Sprintf("%d of its %s %s merged.", merged, textutil.Plural(len(f.Siblings), "card", "cards"), IsAre(merged))
	}
	var parts []string
	before, _ := findingsBefore(f)
	switch n := openFindings(f.CaseFacts); {
	case n > 0:
		parts = append(parts, fmt.Sprintf("%s %s open", textutil.Plural(n, "finding", "findings"), IsAre(n)))
	case len(before) > 0:
		// the story counted the findings before: it says none is left
		parts = append(parts, "no finding is open")
		if f.Checks == "green" {
			parts = append(parts, "the checks are green")
		}
	}
	if f.Checks == "red" {
		parts = append(parts, "the checks failed")
	}
	unchecked := uncheckedGates(f)
	var out string
	switch {
	case len(parts) > 0 && unchecked != "":
		out = textutil.Capitalize(strings.Join(parts, ", and ")) + ". " + textutil.Capitalize(unchecked) + "."
	case len(parts) > 0:
		out = textutil.Capitalize(strings.Join(parts, ", and ")) + "."
	case f.Report:
		out = "Its report is not written yet."
	case f.Head == "" && f.Attempts == 0:
		return "All of its work is still to do."
	case f.Head == "":
		out = "No change is pushed yet."
	case unchecked != "" && f.Checks == "green":
		out = "The checks are green, and " + unchecked + "."
	case unchecked != "":
		out = textutil.Capitalize(unchecked) + "."
	case f.Checks == "green":
		out = "No finding is open, and the checks are green."
	}
	if f.Kind == casekinds.CaseBudgetFloor && f.BranchRead && f.BranchHead == "" && f.Attempts > 0 {
		out = lostWorkLine
	}
	if f.MergeConflict != "" {
		out = strings.TrimSpace(out + " " + conflictLine)
	}
	// at the budget floor the why's amount is worked out from a session's
	// worth, so the story names where that comes from: the card's own
	// sessions, when they cost more than an opening
	switch est, s := cases.SessionEstimate(f.CaseFacts), f.LastSession; {
	case s == nil || s.CostEUR < 0.005:
	case f.Kind != casekinds.CaseBudgetFloor:
		out = strings.TrimSpace(out + fmt.Sprintf(" One more session costs about %s EUR.", textutil.EUR(s.CostEUR)))
	case est.FromSessions > 0 && est.EUR > f.FloorEUR:
		out = strings.TrimSpace(out + fmt.Sprintf(" A session's worth costs about %s EUR, from its %s so far.", textutil.EUR(est.EUR), textutil.Plural(est.FromSessions, "session", "sessions")))
	}
	return out
}

// conflictLine is what is left on a head that no longer merges into main:
// no run of the gates clears it, only a session that merges main.
const conflictLine = "The pull request no longer merges into main. Only a session that merges main into its branch fixes that."

// lostWorkLine is what is left at a budget floor after a session whose
// branch, once read, holds no work main lacks.
const lostWorkLine = "The last session's work was not pushed and is lost. The next session starts again from main."

func IsAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// openFindings is how many review and audit findings stand on the head.
func openFindings(f cases.CaseFacts) int { return len(openIDs(f)) }

// openIDs are the review and audit findings that stand on the head.
func openIDs(f cases.CaseFacts) []string {
	return slices.DeleteFunc(slices.Clone(f.Findings), func(id string) bool {
		return !slices.Contains(f.ReviewFindings, id) && !slices.Contains(f.AuditFindings, id)
	})
}

// findingWord names findings ids as the review's or the audit's when that
// gate raised them all, else as findings.
func findingWord(ids, review, audit []string) string {
	all := func(of []string) bool {
		return !slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(of, id) })
	}
	switch {
	case all(review):
		return "review finding"
	case all(audit):
		return "audit finding"
	}
	return "finding"
}

// openWord names the findings open on f's head.
func openWord(f cases.CaseFacts) string {
	return findingWord(openIDs(f), f.ReviewFindings, f.AuditFindings)
}

func LimitAsk(f cases.Facts) string {
	what := fmt.Sprintf("all %s", textutil.Plural(f.SessionCap, "session", "sessions"))
	if f.Kind == casekinds.CaseAgentTimeCap {
		what = "its agent time of " + cases.MinutesWord(time.Duration(f.AgentTimeCapS)*time.Second)
	}
	if n := openFindings(f.CaseFacts); n > 0 {
		return fmt.Sprintf("The card used %s with %s open. How should it go on?", what, textutil.Plural(n, openWord(f.CaseFacts), openWord(f.CaseFacts)+"s"))
	}
	return fmt.Sprintf("The card used %s. How should it go on?", what)
}

func LimitWhy(f cases.Facts) string {
	if f.Kind == casekinds.CaseAgentTimeCap {
		return "A card runs only for the agent time it was given, and this one has used it."
	}
	return fmt.Sprintf("A card runs only the sessions it was given, and this one has used all %d.", f.SessionCap)
}

// BudgetFaceAsk names the stop and no answer to it: the money left does
// not pay the next session, at the spend limit where a room of 1 would
// pass it, with the findings open on the head.
func BudgetFaceAsk(f cases.Facts) string {
	ask := "The card's money left does not pay its next session"
	n, limit := openFindings(f.CaseFacts), cases.RoomFor(f.CaseFacts, 1, true).Limit > 0
	open := fmt.Sprintf("%s %s open", textutil.Plural(n, openWord(f.CaseFacts), openWord(f.CaseFacts)+"s"), IsAre(n))
	switch {
	case limit && n > 0:
		ask += ", the card is at its spend limit, and " + open
	case limit:
		ask += ", and the card is at its spend limit"
	case n > 0:
		ask += ", and " + open
	}
	return ask + ". How should it go on?"
}

// BudgetWhy says what the card has left, what the review and the audit
// need of it, and what the card needs more for its next session: the
// money a room of 1 adds.
func BudgetWhy(f cases.Facts) string {
	left, need := textutil.EUR(f.LeftEUR), textutil.EUR(cases.RoomFor(f.CaseFacts, 1, true).EUR)
	if f.ReserveEUR > 0 {
		return fmt.Sprintf("The card has %s EUR left, the review and the audit need %s EUR for themselves, and the card needs %s EUR more to pay its next session.",
			left, textutil.EUR(f.ReserveEUR), need)
	}
	return fmt.Sprintf("The card has %s EUR left and needs %s EUR more to pay its next session.", left, need)
}

// CapWhy names the count a human resets in the status panel to resume the
// card sooner, then the turn of the cap's UTC period; the ask and the
// wait's reason name the commit that raises the cap. At an agent's
// question, the question comes back.
func CapWhy(f cases.Facts) string {
	count, turn := "today's count", ""
	switch f.Kind {
	case casekinds.CaseMonthCap:
		count, turn = "the month's count", "when the month turns"
	case casekinds.CaseProjectCap:
		count, turn = "the project's month count", "when the month turns"
	default:
		turn = "at " + f.Say(money.CapTurn(policy.RefusedDayCap, capFrom(f)), kernel.LayoutClock)
	}
	if cases.KindRow(f.Case.Kind).Question {
		return fmt.Sprintf("Reset %s in the status panel to have the agent's question back sooner, or it comes back %s.", count, turn)
	}
	return fmt.Sprintf("Reset %s in the status panel to resume it sooner, or it resumes %s.", count, turn)
}

// ReasonText is the stop's own words past its machine prefixes.
func ReasonText(f cases.Facts) string {
	r, _, _ := strings.Cut(cmp.Or(cases.FactString(f.Case, "reason"), f.Case.Problem), "\n")
	if d := cases.FactString(f.Case, cases.FactDiagnosis); d != "" {
		r = d
	}
	for _, p := range []string{"check-in: ", activityio.ScreeningAsks} {
		r = strings.TrimPrefix(r, p)
	}
	if kind, rest, ok := strings.Cut(r, ": "); ok && !strings.Contains(kind, " ") {
		r = rest
	}
	return strings.TrimSpace(r)
}

// WhyOf is s as a why line: one statement of at most 160 runes, the first
// letter up; "" when s is no such sentence or asks a question.
func WhyOf(s string) string {
	s = cases.EndSentence(strings.Join(strings.Fields(s), " "))
	if s == "" || strings.HasSuffix(s, "?") {
		return ""
	}
	s = textutil.Capitalize(s)
	if utf8.RuneCountInString(s) > brief.WhyMax || len(textutil.SentenceBreaks(s)) > 0 || strings.ContainsAny(s, ";—") {
		return ""
	}
	return s
}

// StopWhy is the why line of a stop the factory worded itself: the stop's
// own sentence when it is one whole why line, else fallback. The sentence
// is the factory's, never a model's.
func StopWhy(fallback string) func(cases.Facts) string {
	return func(f cases.Facts) string { return cmp.Or(WhyOf(ReasonText(f)), fallback) }
}

// ReasonLine is a model's reason as a story quotes it: the writer's lead
// and the words whole. A field the door passed unchecked is named so in
// the lead.
func ReasonLine(writer, words string, unchecked bool) string {
	if WriterWords(words) == "" {
		return ""
	}
	lead := writer + "'s reason"
	if unchecked {
		lead += ", unchecked"
	}
	return lead + ": " + cases.EndSentence(textutil.Capitalize(WriterWords(words)))
}

// WriterWords are a model's words as the face quotes them: each line
// trimmed, blank lines dropped, and the line breaks kept.
func WriterWords(s string) string {
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

func GateAsk(f cases.Facts) string {
	switch {
	case f.Gate == stepnames.ActivityWaitChecks && f.NoRunner:
		return "No runner started the checks. How should the card go on?"
	case f.Gate == stepnames.ActivityWaitChecks:
		return "The checks ran past their time limit. How should the card go on?"
	case ReviewRefused(f):
		return "The review keeps raising findings on this card. How should it go on?"
	case f.Case.Facts[cases.FactLeftQueue] == true:
		return "The pull request left the merge queue with red checks. How should the card go on?"
	}
	return cmp.Or(gateWords[f.Gate], "A step of the work") + " ran past its time limit. How should the card go on?"
}

// gateWords name each long gate's step in plain words.
var gateWords = map[string]string{stepnames.ActivityRunSession: "The session", stepnames.ActivityModelReview: "The review", stepnames.ActivityGateAudit: "The audit",
	stepnames.ActivityGateReproduction: "The reproduction check", stepnames.ActivityGateCriteria: "The test of the plan's promises", stepnames.ActivityMerge: "The merge"}

func GateWhy(f cases.Facts) string {
	switch {
	case f.Gate == stepnames.ActivityWaitChecks && f.NoRunner:
		return "No CI runner took the checks' jobs in the time they were given, so no check ran and the card stopped. Look at the runners. The card goes on by itself once a runner takes a job."
	case f.Gate == stepnames.ActivityWaitChecks:
		return "The checks did not finish in the time they were given, so the card stopped."
	}
	return "A step of the work did not finish in the time it was given."
}

// ReviewRefused says the gate stop's case is the refused review's: the
// newest review of the head raised findings (FactReviewRefused).
func ReviewRefused(f cases.Facts) bool { return f.Case.Facts[cases.FactReviewRefused] == true }

// FirstAsk is the first of asks that reads as an ask.
func FirstAsk(asks ...string) string {
	for _, q := range asks {
		if readsAsAsk(q) {
			return q
		}
	}
	return asks[len(asks)-1]
}

// PlanWords names the plan of issue in a card that is not its own: plan
// “<name>” (#N), plan #N for a plan without a name. The name is text an
// agent wrote, and these words reach Forgejo in a commit status, an issue
// and a comment: it goes out cleaned, with no link kept.
func PlanWords(name string, issue int64) string {
	name = sanitize.Outbound(name, nil)
	if name == "" {
		return fmt.Sprintf("plan #%d", issue)
	}
	return fmt.Sprintf("plan \u201c%s\u201d (#%d)", name, issue)
}

// titled is card f's title in quotes, "" for a card without one.
func titled(f cases.Facts) string {
	if t := strings.TrimRight(brief.CardTitle(f.Card), ".?! "); t != "" {
		return "\u201c" + t + "\u201d"
	}
	return ""
}

// mergeSuggested: the model review approved the merge's head, and its
// checks are green, so the review suggests the merge.
func mergeSuggested(f cases.Facts) bool {
	_, page := PromiseOnFacts(f)
	return !page && f.Checks != "red" && f.ReviewApproved
}

// reviewLine is the model review's verdict on a merge in one line, from
// its facts: its verdict and how many findings it and the security audit
// raised; "" when no review judged the head, which the why says.
func reviewLine(f cases.Facts) string {
	switch cases.FactString(f.Case, "review_verdict") {
	case "approve":
		return "The model review approved the change" + findingsClause(f) + "."
	case "concerns":
		return fmt.Sprintf("The model review raised concerns in %s%s.", textutil.Plural(caseInt(f.Case, "review_findings"), "finding", "findings"), auditClause(f))
	}
	return ""
}

// findingsClause names the review's and the audit's findings beside an
// approval.
func findingsClause(f cases.Facts) string {
	n := caseInt(f.Case, "review_findings")
	clause := " with no finding"
	if n > 0 {
		clause = " with " + textutil.Plural(n, "finding", "findings")
	}
	return clause + auditClause(f)
}

func auditClause(f cases.Facts) string {
	if n := caseInt(f.Case, "audit_findings"); n > 0 {
		return ", and the security audit raised " + textutil.Plural(n, "finding", "findings")
	}
	return ""
}

// checksLine says how a merge's checks stand.
func checksLine(f cases.Facts) string {
	switch f.Checks {
	case "green":
		return "The checks are green."
	case "red":
		if failed := FactStrings(f.Case, "failed_checks"); len(failed) > 0 {
			return cmp.Or(Line("The checks are red: "+textutil.AndList(failed)+" failed."), "The checks are red.")
		}
		return "The checks are red."
	}
	return ""
}

// classWords say what a change of each risk class is, in plain words.
var classWords = map[string]string{policy.ClassNormal: "The change is of normal risk", policy.ClassHigh: "The change is high risk",
	"cluster": "The change touches the repository that describes the factory's cluster", "migration": "The change alters the database", "removal": "The change takes data out of the database", policy.ClassRunner: "The change touches files the factory's own runner reads"}

// PromisedLine is the story's line of what the plan promised; a promise in
// a plan's own words too long for it stands whole in a fold of its own on
// the page (PromiseFits).
func PromisedLine(p PromiseFact) string {
	if !PromiseFits(p.Promise) {
		return "The plan's promise is below, in its own words."
	}
	return Line("The plan promised: " + cases.EndSentence(p.Promise))
}

// PromiseFits says promise fits the story's line; one that does not stands
// whole in the page's fold "The promise in the plan's words".
func PromiseFits(promise string) bool {
	return Line("The plan promised: "+cases.EndSentence(promise)) != ""
}

// UntilSettled is a criteria request's why: what stays blocked until its
// n open promises are settled.
func UntilSettled(n int) string {
	switch n {
	case 0, 1:
		return "Until this promise is settled, the plan stays open and holds production deploys."
	case 2:
		return "Until both are settled, the plan stays open and holds production deploys."
	}
	return fmt.Sprintf("Until all %d are settled, the plan stays open and holds production deploys.", n)
}

// AskedBy names who asked for a run: a human by their name, the project
// agent as itself.
func AskedBy(by string) string {
	if by == kernel.ChatUser {
		return "the project agent"
	}
	return by
}

// The thin-issue request's case on the board: its face's ask and why, the
// effect of a human's answer in their own words, and the kind's words.
const (
	ThinFaceAsk      = "What reproduces the fault this issue reports: the steps, what was expected and what happened, and where?"
	ThinFaceWhy      = "The issue gives nothing to reproduce its fault by, so no session starts until someone says how."
	ThinAnswerEffect = "Posts your answer on the issue as you, and the card starts."
)

// HeldPlanWords names the plan ref, "#N", of a held production's case c,
// by the name the case's facts hold for it.
func HeldPlanWords(c cases.Case, ref string) string {
	var held []plans.HoldPlan
	if raw, err := json.Marshal(c.Facts["plans"]); err == nil {
		_ = json.Unmarshal(raw, &held)
	}
	for _, p := range held {
		if fmt.Sprintf("#%d", p.Issue) == ref {
			return PlanWords(p.Name, p.Issue)
		}
	}
	return "plan " + ref
}

// EndedStory is the story of a flag on an ended card: what its sessions
// spent, and no session left to run.
func EndedStory(f cases.Facts) Story {
	return Story{Happened: Line(SpentLine(f))}
}

// waitWords say what a card waits for in each kind of wait.
var waitWords = map[string]string{"queued": "a free place to run", "dependency": "the cards it depends on", "gate": "a check of its work",
	"merge_retry": "its merge to be tried again", "provider_backoff": "the model provider", "provider_recheck": "the model provider",
	"provider_limit": "the model provider", "rung_answer": "the factory to decide how it goes on", "checks": "its checks"}

// boundWords is "more than <the wait's bound>" in words, "" when the case
// names none.
func boundWords(f cases.Facts) string {
	d, err := time.ParseDuration(cases.FactString(f.Case, "bound"))
	if err != nil || d <= 0 {
		return ""
	}
	return "more than " + SpanWords(d)
}

// SpanWords is d in hours and minutes, as words.
func SpanWords(d time.Duration) string {
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case h == 0:
		return cases.MinutesWord(d)
	case m == 0:
		return textutil.Plural(h, "hour", "hours")
	}
	return textutil.Plural(h, "hour", "hours") + " and " + textutil.Plural(m, "minute", "minutes")
}

// readsAsAsk says words written for another reader pass as a face's ask.
func readsAsAsk(q string) bool {
	return len(brief.CheckEdit(brief.Text{Title: q}, brief.Text{Title: q}, brief.Ask, noRefs{})) == 0
}

// agentQuestion is the agent's question as its call typed it. A case
// stored before the typed facts shows its stored stop as it stands.
func agentQuestion(f cases.Facts) string {
	if a, ok := cases.AskedOf(f.Case); ok {
		return strings.TrimSpace(a.Question)
	}
	return strings.TrimSpace(cmp.Or(cases.FactString(f.Case, "face"), cases.FactString(f.Case, "reason"), f.Case.Problem))
}

// AgentAsk is the agent's question when it reads as an ask, else its last
// sentence when that asks, else fallback.
func AgentAsk(fallback string) func(cases.Facts) string {
	return func(f cases.Facts) string {
		_, q := AgentParts(f)
		return cmp.Or(q, fallback)
	}
}

// AgentParts are the agent's question as the face shows it: the question
// as its ask when it reads as one, else the question whole for the story.
func AgentParts(f cases.Facts) (before, ask string) {
	q := textutil.Capitalize(agentQuestion(f))
	a, typed := cases.AskedOf(f.Case)
	if typed && q != "" && !a.PassedUnchecked("question") && readsAsAsk(q) {
		return "", q
	}
	return q, ""
}

// UncheckedAsk is the agent's question as the face asks it, its lead
// naming a question the door passed unchecked.
func UncheckedAsk(ask func(cases.Facts) string) func(cases.Facts) string {
	return func(f cases.Facts) string {
		q := ask(f)
		if a, _ := cases.AskedOf(f.Case); q != "" && a.PassedUnchecked("question") {
			if _, own := AgentParts(f); own != "" {
				return "The agent's question, unchecked: " + q
			}
		}
		return q
	}
}

// AsksLead is lead for the agent's question, marked when the door passed
// the question unchecked.
func AsksLead(f cases.Facts, lead string) string {
	if a, _ := cases.AskedOf(f.Case); a.PassedUnchecked("question") {
		return strings.TrimSuffix(lead, ": ") + ", unchecked: "
	}
	return lead
}

// Asks opens the story line that quotes the agent's question of kind.
func Asks(kind casekinds.CaseKind) string {
	if kind == casekinds.CaseAgentRequestInfo {
		return sessionfacts.AgentAsksAuthor
	}
	return sessionfacts.AgentAsks
}

// AgentWhole is the agent's question whole, on one line, after lead: the
// words are the agent's, and the face wraps them. A case stored before the
// typed facts shows its stored stop whole, which opens with its own lead.
func AgentWhole(f cases.Facts, lead string) string {
	words := cases.EndSentence(textutil.Capitalize(strings.Join(strings.Fields(agentQuestion(f)), " ")))
	if _, ok := cases.AskedOf(f.Case); !ok {
		return words
	}
	return lead + words
}

// Onward is what follows a draw on f: goes, or on the agent's question,
// which the draw leaves open, the question's return to the human.
func Onward(f cases.Facts, goes string) string {
	if cases.KindRow(f.Case.Kind).Question {
		return "the agent's question comes back to you"
	}
	return goes
}

// continuesLine is the line a card that continues another opens its text
// with.
var continuesLine = regexp.MustCompile(`^Continues #\d+\.(?:\n\n|$)`)

// ContinuesBody is the full text of a card that continues card old, a
// successor, a retry, a hand-over or a restarted plan: "Continues #N."
// first, then old's own text without the line it opened with when it
// continued another card. A card with no issue, factoryd's own human card
// before its face, gives its text alone.
func ContinuesBody(old kernel.Task) string {
	_, body, _ := strings.Cut(old.Objective, "\n\n")
	body = continuesLine.ReplaceAllString(body, "")
	if old.IssueNumber == 0 {
		return body
	}
	return alerts.IssueObjective(fmt.Sprintf("Continues #%d.", old.IssueNumber), body)
}

// DelegationBody is the body of the card parent's agent delegates with
// brief.
func DelegationBody(parent kernel.Task, brief string) string {
	return alerts.CardText(fmt.Sprintf("Delegated by card #%d (%s): it starts when that card is done and builds on its merge.\n\n%s",
		parent.IssueNumber, parent.ID, brief), alerts.CardFields{Rung: alerts.RungCheap, RungReason: "delegated routine work"})
}

// WithoutAcceptance is brief without an "Acceptance:" section of its own,
// which the list the call carries replaces: the list alone counts.
func WithoutAcceptance(brief string) string {
	var kept []string
	in := false
	for l := range strings.Lines(brief) {
		l = strings.TrimRight(l, "\n")
		switch {
		case strings.TrimSpace(l) == "Acceptance:":
			in = true
		case in && strings.HasPrefix(l, "- "):
		default:
			in = false
			kept = append(kept, l)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// CardAcceptance is a card body's acceptance section: the "- item" lines
// under an "Acceptance:" heading, as cardAcceptance renders them; nil without
// one. A ready card carries acceptance criteria (roadmap 239).
func CardAcceptance(body string) []string {
	var out []string
	in := false
	for l := range strings.Lines(body) {
		l = strings.TrimRight(l, "\n")
		switch {
		case strings.TrimSpace(l) == "Acceptance:":
			in = true
		case in && strings.HasPrefix(l, "- "):
			out = append(out, strings.TrimPrefix(l, "- "))
		case in:
			in = false
		}
	}
	return out
}
