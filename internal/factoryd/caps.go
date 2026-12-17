package factoryd

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// monthCapReached and projectCapReached open the escalation of a card
// stopped at the month cap or at its project's, DayCapReached the day
// cap's.
const (
	monthCapReached   = "the month cap is reached"
	projectCapReached = "the project's month cap is reached"
	DayCapReached     = "the day cap is reached"
)

// monthCapResumes, projectCapResumes and dayCapResumes open the reason of a
// card the cap stopped, whose wait ends on its own (capWaitReason).
const (
	monthCapResumes   = monthCapReached + ": the card resumes on its own"
	projectCapResumes = projectCapReached + ": the card resumes on its own"
	dayCapResumes     = DayCapReached + ": the card resumes on its own"
)

// capOpenings is, by the refusal's decision, the opening of the reasons of
// a card stopped at the cap (waiting for a human, and resuming on its own),
// the kind of its case, its period, its name and the cap a human resets
// (policy.ResetCap).
var capOpenings = map[string]struct {
	waits, resumes string
	kind           casekinds.CaseKind
	period, name   string
	cap            string
}{
	policy.RefusedDayCap:     {DayCapReached, dayCapResumes, casekinds.CaseDayCap, "day", "day cap", policy.CapDay},
	policy.RefusedMonthCap:   {monthCapReached, monthCapResumes, casekinds.CaseMonthCap, "month", "month cap", policy.CapMonth},
	policy.RefusedProjectCap: {projectCapReached, projectCapResumes, casekinds.CaseProjectCap, "month", "project's month cap", policy.CapProject},
}

// capGateway says the gateway refused a session's call at the cap
// decision; it opens the second line of the reason.
func capGateway(decision string) string {
	return "the gateway refused this task's spend (" + decision + ")"
}

// capFloor says the attempt's floor refused the attempt at the cap
// decision before it started; it opens the second line of the reason.
func capFloor(decision string) string {
	return "the attempt's floor refused the attempt before it started (" + decision + ")"
}

// capStop is the stop of a card the cap of decision stopped with reason and
// only a human ends.
func capStop(decision, reason string) Stop {
	return Stop{Reason: reason, Kind: capKind(decision)}
}

// FactCapResumes is the fact of a case whose stop waits on a cap that
// resumes on its own: the cap's decision.
const FactCapResumes = "cap_resumes"

// capWaitStop is the stop of a card a cap of decision stopped, whose wait
// ends on its own when the cap's period turns (CapWaitReason).
func capWaitStop(decision, reason string) Stop {
	return Stop{Reason: reason, Kind: capKind(decision), Facts: map[string]any{FactCapResumes: decision}}
}

// capKind is the kind of the case of a card the cap of decision stopped,
// other for a decision no cap names.
func capKind(decision string) casekinds.CaseKind {
	return cmp.Or(capOpenings[decision].kind, casekinds.CaseOther)
}

// capRefused is the escalation reason of a session the gateway refused at
// a month cap, which waits for a human: the reason of a run from before
// the cap resumes on its own.
func capRefused(r policy.Refusal) string {
	return capOpenings[r.Decision].waits + ": " + capGateway(r.Decision) + ": " + r.Reason
}

// CapRefusal is the gateway's refusal of a model call of a task's session
// at the day's, the month's or the project's cap, when its audit row was
// written, and whether the gateway allowed a model call of the session's
// agent before.
type CapRefusal struct {
	policy.Refusal
	At      time.Time
	Allowed bool `json:",omitempty"`
}

// dayTurn is when the UTC day of at ends: the day cap counts the ledger's
// UTC day (budget.day_eur), so it resets then.
func dayTurn(at time.Time) time.Time {
	y, m, d := at.UTC().Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
}

// monthTurn is when the UTC month of at ends: the month and the project
// caps count the ledger's UTC month (policy.MonthSpentSQL).
func monthTurn(at time.Time) time.Time {
	y, m, _ := at.UTC().Date()
	return time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
}

// CapTurn is when the cap decision refused resets on its own after at.
func CapTurn(decision string, at time.Time) time.Time {
	if decision == policy.RefusedDayCap {
		return dayTurn(at)
	}
	return monthTurn(at)
}

// projectFile matches the path of a project's file in the factory's
// configuration, as a state names it: a project's name holds lower-case
// letters, digits and hyphens.
var projectFile = regexp.MustCompile(`projects/[a-z0-9-]+\.yaml`)

// capWaitReason is the reason of a card by (capGateway, capFloor) refused
// at the cap decision, which resets at until: its first line is the card's
// question row (escalationQuestion), with the actions; the second names by
// and its state.
func CapWaitReason(decision, by, state string, until time.Time) string {
	var count, cap, file string
	switch decision {
	case policy.RefusedDayCap:
		count, cap, file = "the day's count", "the day cap", "policy.yaml"
	case policy.RefusedMonthCap:
		count, cap, file = "the month's count", "the month cap", "policy.yaml"
	default:
		// the project's words are short: the question row with the file
		// stays within 300 characters
		count, cap, file = "its count", "it", cmp.Or(projectFile.FindString(state), "the project's file")
	}
	o := capOpenings[decision]
	return fmt.Sprintf("%s once a session fits under the cap, at the latest when the UTC %s turns at %s. "+
		"Reset %s in the console's status panel, or raise %s in %s, to resume it sooner, or close the card.\n%s: %s", o.resumes, o.period, kernel.Moment{At: until, Layout: kernel.LayoutRFC3339}.Words(), count, cap, file, by, state)
}

// capWaitOf is the wait on a cap the task's last ask holds (askAnchorsOf,
// newest last): the words of the ask's case, a stop that waits on a cap
// which resumes on its own (capWaitStop), the turn of the cap's period and
// the cap's decision; none when it asks otherwise.
func capWaitOf(asks []AskAnchor, cases []Case) (reason string, until time.Time, decision string) {
	if len(asks) == 0 {
		return "", time.Time{}, ""
	}
	last := asks[len(asks)-1]
	i := slices.IndexFunc(cases, func(c Case) bool { return c.ID == last.CaseID })
	if i < 0 {
		return "", time.Time{}, ""
	}
	c := cases[i]
	if d := factString(c, FactCapResumes); d != "" {
		return askBody(c), CapTurn(d, last.Asked), d
	}
	return "", time.Time{}, ""
}

// MonthSpend is the UTC calendar month's variable spend: Month as
// YYYY-MM, EUR booked in the ledger since the month's newest reset (Reset,
// nil without one) and AllEUR in the whole month, and Refusal the reason
// of the newest refused_month_cap of a model call since, made at RefusedAt
// ("" for none): the gateway's headroom, or LiteLLM's proxy-wide budget.
type MonthSpend struct {
	Month     string
	EUR       float64
	AllEUR    float64
	Refusal   string
	RefusedAt time.Time
	Reset     *policy.CapReset
}

// whole is the month's whole spend: EUR, the count, unless a reset
// started it.
func (m MonthSpend) whole() float64 {
	if m.Reset == nil {
		return m.EUR
	}
	return m.AllEUR
}

// OuterGuardRefused reports whether refusal is LiteLLM's outer guard firing
// while the ledger eur is below the cap limit.
func OuterGuardRefused(refusal string, eur, limit float64) bool {
	return strings.HasPrefix(refusal, gateway.ProxyBudgetRefusal) && eur < limit
}
