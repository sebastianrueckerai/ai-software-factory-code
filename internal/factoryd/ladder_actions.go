package factoryd

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// HumanRefusal is why a human's press of r on f is refused, its guard
// aside: what a room's readout and the chat's proposal show in place of
// its figures.
func HumanRefusal(f cases.CaseFacts, r cases.Resolution) string {
	a, ok := cases.ActionByName(r.Action)
	if !ok {
		return "there is no action `" + r.Action + "`"
	}
	return a.Refusal(f, 3, r)
}

// boardActions are the actions whose work the console's code does
// (ActInput.Work), outside the run.
var boardActions = []string{cases.ActApproveMerge, cases.ActDenyMerge, cases.ActSetDependency, cases.ActRemoveDependency, cases.ActFileCard, cases.ActRestartPlan, cases.ActAnswerCriteria,
	cases.ActGrantCriteria, cases.ActConfirmCriteria}

// IsBoardAction reports whether name is one of the actions the console's
// code does (ActInput.Work).
func IsBoardAction(name string) bool { return slices.Contains(boardActions, name) }

// keptCaseActions are the board actions that leave their case at the human:
// a verdict on one criterion and a filed card settle none of it.
var keptCaseActions = []string{cases.ActAnswerCriteria, cases.ActFileCard}

// Offered lists the actions rung may take on facts f, in table order: its
// rows whose Applies holds and whose draw fits rung's bounds, tried with
// the smallest answers (probes) where an action needs arguments or a note.
func Offered(f cases.CaseFacts, rung int) []cases.Action {
	var out []cases.Action
	for _, a := range cases.Actions {
		if a.OfferRefusal(f, rung) == "" {
			out = append(out, a)
		}
	}
	return out
}

// shownRefusal is why a press whose guard (RoomGuard) differs from the
// room r gives on f, worked out at the press, is refused, "" when they
// agree or r posts no guard, as the chat's and the rungs' answers do not.
// Its text names what fits, the press again.
func shownRefusal(f cases.CaseFacts, r cases.Resolution) string {
	room, ok := r.GivenRoom(f)
	if !ok {
		return ""
	}
	shown := cases.RoomShown(f)
	guarded, same := false, true
	for _, k := range cases.RoomGuard {
		v, ok := r.Args[k]
		guarded = guarded || ok
		same = same && ok && guardHolds(k, fmt.Sprint(v), shown[k])
	}
	if !guarded || same {
		return ""
	}
	return room.MovedText(f)
}

// How far a guard's money and agent time left may lie from the press's: a
// running card's money moves with each model call, its agent time with
// each beat.
const (
	guardDriftCents   = 10
	guardDriftSeconds = 60
)

// guardHolds says posted, guard k as the readout showed it, agrees with
// now, as the press reads it: the starts and the spend limit exactly, the
// money within guardDriftCents and the agent time within
// guardDriftSeconds.
func guardHolds(k, posted, now string) bool {
	a, errA := strconv.ParseFloat(posted, 64)
	b, errB := strconv.ParseFloat(now, 64)
	switch {
	case k == "shown_money_left":
		return errA == nil && errB == nil && max(kernel.Cents(a)-kernel.Cents(b), kernel.Cents(b)-kernel.Cents(a)) <= guardDriftCents
	case k == "shown_time_left_s":
		return errA == nil && errB == nil && max(a-b, b-a) <= guardDriftSeconds
	}
	return posted == now
}

// drawText says draw d's three parts.
func drawText(d policy.Draw) string {
	return fmt.Sprintf("%s, %s of agent time and %s EUR", textutil.Plural(d.Sessions, "session", "sessions"), cases.MinutesWord(d.AgentTime), textutil.EUR(d.EUR))
}
