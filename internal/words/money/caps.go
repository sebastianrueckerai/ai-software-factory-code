// Package money holds the words of the spending limits: which case a cap's
// refusal opens, when the cap turns, and the line a card waiting on it
// shows. It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package money

import (
	"cmp"
	"fmt"
	"regexp"
	"time"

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

// CapOpenings is, by the refusal's decision, the opening of the reasons of
// a card stopped at the cap (waiting for a human, and resuming on its own),
// the kind of its case, its period, its name and the cap a human resets
// (policy.ResetCap).
var CapOpenings = map[string]struct {
	waits, resumes string
	kind           casekinds.CaseKind
	Period, Name   string `json:"-"`
	Cap            string `json:"-"`
}{
	policy.RefusedDayCap:     {DayCapReached, dayCapResumes, casekinds.CaseDayCap, "day", "day cap", policy.CapDay},
	policy.RefusedMonthCap:   {monthCapReached, monthCapResumes, casekinds.CaseMonthCap, "month", "month cap", policy.CapMonth},
	policy.RefusedProjectCap: {projectCapReached, projectCapResumes, casekinds.CaseProjectCap, "month", "project's month cap", policy.CapProject},
}

// CapGateway says the gateway refused a session's call at the cap
// decision; it opens the second line of the reason.
func CapGateway(decision string) string {
	return "the gateway refused this task's spend (" + decision + ")"
}

// CapFloor says the attempt's floor refused the attempt at the cap
// decision before it started; it opens the second line of the reason.
func CapFloor(decision string) string {
	return "the attempt's floor refused the attempt before it started (" + decision + ")"
}

// FactCapResumes is the fact of a case whose stop waits on a cap that
// resumes on its own: the cap's decision.
const FactCapResumes = "cap_resumes"

// CapKind is the kind of the case of a card the cap of decision stopped,
// other for a decision no cap names.
func CapKind(decision string) casekinds.CaseKind {
	return cmp.Or(CapOpenings[decision].kind, casekinds.CaseOther)
}

// CapRefused is the escalation reason of a session the gateway refused at
// a month cap, which waits for a human: the reason of a run from before
// the cap resumes on its own.
func CapRefused(r policy.Refusal) string {
	return CapOpenings[r.Decision].waits + ": " + CapGateway(r.Decision) + ": " + r.Reason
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

// CapWaitReason is the reason of a card by (CapGateway, CapFloor) refused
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
	o := CapOpenings[decision]
	return fmt.Sprintf("%s once a session fits under the cap, at the latest when the UTC %s turns at %s. "+
		"Reset %s in the console's status panel, or raise %s in %s, to resume it sooner, or close the card.\n%s: %s", o.resumes, o.Period, kernel.Moment{At: until, Layout: kernel.LayoutRFC3339}.Words(), count, cap, file, by, state)
}

// CallWindow is what a task's audit rows in a window hold: the calls'
// costs and their count, whatever their kind, the agent's model calls
// the gateway allowed, and its decision on the first agent model call it
// refused, "" for none. A call its caller left is no refusal.
type CallWindow struct {
	EUR      float64
	Calls    int
	Answered int
	Refused  string
}
