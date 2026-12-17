package factoryd

import (
	"fmt"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// firedLine is the story line of alert a that fires, its start kept in
// said; "" without its start.
func firedLine(a SigNozAlert, said *kernel.Moments) string {
	if a.StartsAt.IsZero() {
		return ""
	}
	line := "It has fired since " + said.Say(a.StartsAt, kernel.LayoutWords)
	if v := textutil.OneLine(a.Annotations["value"]); v != "" {
		line += ", at " + v
	}
	return line + "."
}

// ConfigRejectedQuestion is the card of a configuration tree dir factoryd
// refused at commit short: stays says which version holds, link is the
// tree, reasons the loader's refusal.
func ConfigRejectedQuestion(dir, short, link, stays, reasons string) cases.HumanQuestion {
	b := cases.SourceBriefs[kernel.SourceConfig](cases.BriefFacts{Name: dir + "/"})
	return cases.HumanQuestion{
		Ask: b.Title,
		Why: b.Why,
		Info: fmt.Sprintf("The commit %s of %s/ was rejected. ", short, dir) + stays + "\n\nReasons (`factoryd config check " + dir + "` shows the same):\n\n" + gateresults.Fenced(reasons) + "\n\n" +
			"Fix the files and push. The next valid commit on main becomes current within 30 s and closes this issue. The tree: " + link,
		Choices:  humanDoneChoices,
		Happened: fmt.Sprintf("The factory refused commit %s of %s/. %s", short, dir, stays),
		Waits:    "The configuration before it stays in force.",
		Check:    fmt.Sprintf("Closes the card. The factory checks each new commit of %s/, and a valid one takes effect within 30 seconds.", dir),
	}
}

// MonthCapCardQuestion is the board card of the month cap limit reached in
// month m at now: its whole spend, and the count since a reset when one
// started it; m.Refusal is the gateway's newest refusal, if any. When that
// refusal is LiteLLM's outer guard and the count is below limit, the guard
// fired under the cap and link is the file that sets it.
func MonthCapCardQuestion(limit float64, m MonthSpend, link string, now time.Time) cases.HumanQuestion {
	whole, count, capEUR := textutil.EUR(m.whole()), textutil.EUR(m.EUR), textutil.EUR(limit)
	var said kernel.Moments
	since := ""
	if m.Reset != nil {
		since = fmt.Sprintf("counted since %s, when %s reset the month's count", said.Say(m.Reset.At, carddigest.ResetLayout(m.Reset.At, now)), m.Reset.Login)
	}
	if OuterGuardRefused(m.Refusal, m.EUR, limit) {
		of := whole + " EUR"
		spend := fmt.Sprintf("The factory's variable spend this month (%s, UTC) is %s EUR, below the cap of %s EUR (`budget.month_eur`), "+
			"yet LiteLLM's proxy-wide `max_budget`, the outer guard behind the cap, refused a call. Either `max_budget` sits under 1.25 times the cap, "+
			"or LiteLLM's USD counter ran ahead of the ledger in EUR. scripts/budget-backstop-check tells them apart: it fails when `max_budget` is under 1.25 times `budget.month_eur`. "+
			"If it passes, the counter ran ahead and `max_budget` needs the raise all the same.", m.Month, whole, capEUR)
		happened := fmt.Sprintf("LiteLLM refused a model call at %s EUR of spend this month, below the cap of %s EUR.", whole, capEUR)
		if m.Reset != nil {
			of = count + " EUR since a reset"
			spend = fmt.Sprintf("The factory's variable spend this month (%s, UTC) is %s EUR; %s: %s EUR, below the cap of %s EUR (`budget.month_eur`). "+
				"Yet LiteLLM's proxy-wide `max_budget`, the outer guard behind the cap, refused a call: it counts the whole month, and a reset of the count does not move it.",
				m.Month, whole, since, count, capEUR)
			happened = fmt.Sprintf("LiteLLM refused a model call at %s EUR of spend this month, %s EUR of it since %s reset the month's count.", whole, count, m.Reset.Login)
		}
		b := cases.SourceBriefs[kernel.SourceMonthCap](cases.BriefFacts{Name: capEUR + " EUR", Of: of})
		return cases.HumanQuestion{
			Ask: b.Title,
			Why: b.Why,
			Info: spend + "\n\nRaise `max_budget` in k8s/platform/litellm/helmrelease.yaml, the LiteLLM helmrelease, which stays at 1.25 times the cap or more: " + link +
				"\n\nThe policy cap needs no change. Close this issue once decided.\n\nThe newest refusal:\n\n" + gateresults.Fenced(m.Refusal),
			Choices:  cases.Choices(cases.ActClose+"/"+cases.VariantNoted, cases.KeyPark),
			Happened: happened,
			Waits:    "Model calls fail until the guard's limit is raised.",
			Moments:  said,
		}
	}
	spend := fmt.Sprintf("The factory's variable spend in %s (UTC, over the cost ledger: model calls, paid tools, commissioned servers) is %s EUR of the cap of %s EUR (`budget.month_eur`). ", m.Month, whole, capEUR)
	happened := fmt.Sprintf("The factory spent %s EUR of its %s EUR limit in %s.", whole, capEUR, cases.MonthWords(m.Month))
	if m.Reset != nil {
		spend = fmt.Sprintf("The factory's variable spend in %s (UTC, over the cost ledger: model calls, paid tools, commissioned servers) is %s EUR; %s: %s EUR of the cap of %s EUR (`budget.month_eur`). ",
			m.Month, whole, since, count, capEUR)
		happened = fmt.Sprintf("The factory spent %s EUR of its %s EUR limit since %s reset the month's count, %s EUR in %s.", count, capEUR, m.Reset.Login, whole, cases.MonthWords(m.Month))
	}
	info := "The gateway refuses every further call until the month ends, a human resets the month's count in the console's status panel, or the cap is raised by a commit. " +
		"A task it refused waits on its card and resumes on its own once the count is reset, the cap is raised or the month turns. Raising the cap is a commit to the `month_eur` line, " +
		"like any setting: " + link + "\n\nClose this issue once decided."
	if m.Refusal != "" {
		info += "\n\nThe newest refusal:\n\n" + gateresults.Fenced(m.Refusal)
	}
	b := cases.SourceBriefs[kernel.SourceMonthCap](cases.BriefFacts{Name: capEUR + " EUR"})
	return cases.HumanQuestion{
		Ask:      b.Title,
		Why:      b.Why,
		Info:     spend + info,
		Choices:  cases.Choices(cases.ActClose+"/"+cases.VariantNoted, cases.KeyPark),
		Happened: happened,
		Waits:    "Every model call waits until a human resets the month's count in the console's status panel, the limit is raised by a commit, or the month ends.",
		Moments:  said,
	}
}

// RoutineQuestion is the card a routine that files to a person puts: its
// title the ask, its brief and provenance the info.
func RoutineQuestion(rt policy.Routine, brief, provenance string, agents bool) cases.HumanQuestion {
	b := RoutineBrief(rt)
	return cases.HumanQuestion{
		Ask:     b.Title,
		Why:     b.Why,
		Info:    brief + "\n\n" + provenance,
		Choices: HumanWorkChoices(agents),
	}
}

// IssueQuestion is the card of an issue a person filed into the human
// lane: the issue's title is the ask.
func IssueQuestion(title, body, poster string, agents bool) cases.HumanQuestion {
	return cases.HumanQuestion{
		Ask:     textutil.OneLine(title),
		Why:     "filed by " + poster + " for a human, so no agent works on it",
		Info:    body,
		Choices: HumanWorkChoices(agents),
	}
}

// carry is "carries" for one, else "carry".
func carry(n int) string {
	if n == 1 {
		return "carries"
	}
	return "carry"
}

// waitOnChain is what waits on a chain that is not green: the merged cards
// it holds, "" for none.
func waitOnChain(cards []int64) string {
	switch len(cards) {
	case 0:
		return ""
	case 1:
		return IssueRefs(cards) + " waits for a green chain."
	}
	return IssueRefs(cards) + " wait for a green chain."
}

// The lines of a red main's human card: the merge queue waits on it, and a
// green push run ends the wait.
const (
	queuePaused    = "The merge queue stays paused until a push run of main is green."
	mainRunChecked = "Closes the card. The factory reads main's next push run, and a green one ends the queue's pause."
)

// humanDoneChoices are the answers of a card whose work a human does where
// no agent may: "I did it" and "Not now".
var humanDoneChoices = cases.Choices(cases.ActClose+"/"+cases.VariantDone, cases.KeyPark)

// HumanWorkChoices are the answers of a card a human does: "I did it", the
// factory's hand-over only where the project runs agents, and "Not now".
func HumanWorkChoices(agents bool) []cases.QuestionChoice {
	keys := []string{cases.ActClose + "/" + cases.VariantDone}
	if agents {
		keys = append(keys, cases.AnswerGo)
	}
	return cases.Choices(append(keys, cases.KeyPark)...)
}

// RoutineBrief is the brief of the cards routine rt files: its title, and
// the why line its file holds, else the line that says the routine files
// the card.
func RoutineBrief(rt policy.Routine) brief.Text {
	return cases.SourceBriefs[kernel.SourceRoutine](cases.BriefFacts{Name: textutil.OneLine(rt.Title), Of: rt.Name, Why: rt.Why})
}

// OuterGuardRefused reports whether refusal is LiteLLM's outer guard firing
// while the ledger eur is below the cap limit.
func OuterGuardRefused(refusal string, eur, limit float64) bool {
	return strings.HasPrefix(refusal, gateway.ProxyBudgetRefusal) && eur < limit
}
