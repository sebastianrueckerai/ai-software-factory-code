package cases

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// MaxRoomSessions is the most sessions' worth one press of "Give more room" gives.
const MaxRoomSessions = 5

// Estimate is one session's worth on a card. FromSessions is the count of
// sessions it is read from; 0 means the policy's estimate.
type Estimate struct {
	Time         time.Duration
	EUR          float64
	FromSessions int
}

// EstimateTime is the agent time of one session's worth: the card's agent
// time per session, else a slice of its sized agent-time cap, capTime,
// which no time given since moves; never under MinSession.
func EstimateTime(agentTime time.Duration, sessions int, capTime time.Duration) time.Duration {
	per := AnswerSlice(capTime)
	if sessions > 0 {
		per = agentTime / time.Duration(sessions)
	}
	return max(per, MinSession)
}

// SessionEstimate is f's session's worth, with the money never under the
// opening floor of the next session's model.
func SessionEstimate(f CaseFacts) Estimate {
	eur := f.FloorEUR
	if f.Attempts > 0 {
		eur = max(f.SpentEUR/float64(f.Attempts), f.FloorEUR)
	}
	return Estimate{
		Time:         EstimateTime(Seconds(f.AgentTimeS), f.Attempts, Seconds(f.OwnTimeS)),
		EUR:          eur,
		FromSessions: f.Attempts,
	}
}

// SessionRoom is the room now, in sessions' worth of per, and the starts and
// agent time, rounded up to whole minutes, that make it now+n. moneyRoom is
// math.MaxInt when money does not limit.
func SessionRoom(startsLeft int, timeLeft, per time.Duration, moneyRoom, n int) (now, starts int, agentTime time.Duration) {
	now = max(0, min(startsLeft, int(timeLeft/per), moneyRoom))
	target := now + n
	starts = max(0, target-startsLeft)
	agentTime = max(0, WholeMinutes(time.Duration(target)*per-timeLeft))
	return now, starts, agentTime
}

// WholeMinutes is d rounded up to a whole minute, the grain of every agent
// time a room or a grant adds.
func WholeMinutes(d time.Duration) time.Duration {
	return (d + time.Minute - 1) / time.Minute * time.Minute
}

// Room is the card's room now and the raises that make it n more sessions' worth.
type Room struct {
	N          int
	Money      bool
	Est        Estimate
	Now        int
	StartsLeft int
	TimeLeft   time.Duration
	MoneyLeft  float64
	Starts     int
	AgentTime  time.Duration
	EUR, Limit float64
}

// Draw is what room r takes from the pool and the card's draw bound: its
// starts, its agent time and its money with the raise of the spend limit.
func (r Room) Draw() policy.Draw {
	return policy.Draw{Sessions: r.Starts, AgentTime: r.AgentTime, EUR: r.EUR + r.Limit}
}

// worthText is what r's count of sessions' worth is: "28 minutes and 2.40
// EUR", the money left out when r has none or a session's worth costs none.
func (r Room) worthText() string {
	words := MinutesWord(time.Duration(r.N) * r.Est.Time)
	if eur := float64(r.N) * r.Est.EUR; r.Money && kernel.Cents(eur) > 0 {
		words += " and " + textutil.EUR(eur) + " EUR"
	}
	return words
}

// GrantText says room r's worth and what it adds to the card's limits,
// apart, so the raise does not read as a session's price: "3 sessions'
// worth is about 3 hours and 3.57 EUR. With 59 min and 1.03 EUR left, it
// adds 123 min and 2.54 EUR to the card's limits."
func (r Room) GrantText() string {
	left := []string{MinText(max(0, r.TimeLeft))}
	if r.Money {
		left = append(left, textutil.EUR(max(0, r.MoneyLeft))+" EUR")
	}
	var adds []string
	if r.AgentTime > 0 {
		adds = append(adds, MinText(r.AgentTime))
	}
	if kernel.Cents(r.EUR) > 0 {
		adds = append(adds, textutil.EUR(r.EUR)+" EUR")
	}
	return fmt.Sprintf("%s is about %s. With %s left, it adds %s to the card's limits.", textutil.Capitalize(worthWords(r.N)), r.worthText(),
		textutil.AndList(left), cmp.Or(textutil.AndList(adds), "nothing"))
}

// RoomShown is the room f leaves by RoomGuard's names, as a readout's
// press posts it: the starts, the agent time and the money left, and the
// spend limit. Every count's raises follow from them, so a press of any
// count on a readout of f holds.
func RoomShown(f CaseFacts) map[string]string {
	return map[string]string{"shown_starts_left": strconv.Itoa(f.SessionCap - f.Attempts), "shown_time_left_s": strconv.FormatInt(int64(math.Round(f.AgentTimeCapS-f.AgentTimeS)), 10),
		"shown_money_left": textutil.EUR(f.SessionLeft()), "shown_ceiling": textutil.EUR(f.CeilingEUR)}
}

// LimitLine says the spend limit's raise of room r on f, "" for none.
func (r Room) LimitLine(f CaseFacts) string {
	if r.Limit <= 0 {
		return ""
	}
	return fmt.Sprintf("The spend limit rises from %s to %s EUR first.", textutil.EUR(f.CeilingEUR), textutil.EUR(f.CeilingEUR+r.Limit))
}

// StartsLine says the starts room r adds, "" for none.
func (r Room) StartsLine() string {
	if r.Starts <= 0 {
		return ""
	}
	return "It may also start " + textutil.Plural(r.Starts, "more session", "more sessions") + "."
}

// MovedText is the refusal of a press whose readout showed a room other
// than r on f: the card ran on, or someone gave room, between the two, so
// it names r's raises as they are now.
func (r Room) MovedText(f CaseFacts) string {
	var adds []string
	if r.AgentTime > 0 {
		adds = append(adds, MinText(r.AgentTime))
	}
	if r.EUR > 0 {
		adds = append(adds, textutil.EUR(r.EUR)+" EUR")
	}
	if len(adds) == 0 {
		adds = []string{"no time and no money"}
	}
	return strings.Join(slices.DeleteFunc([]string{"The room changed since this opened: " + worthWords(r.N) + " now add " + textutil.AndList(adds) + ".",
		r.LimitLine(f), r.StartsLine(), "Press again to give them."}, func(s string) bool { return s == "" }), " ")
}

// Summary says room r on f in a line, as the chat's proposal names it:
// "2 sessions' worth (24 min, 1.50 EUR, the spend limit raised from 7.00
// to 7.50 EUR and 2 more sessions to start)".
func (r Room) Summary(f CaseFacts) string {
	var parts []string
	if r.AgentTime > 0 {
		parts = append(parts, MinText(r.AgentTime))
	}
	if r.EUR > 0 {
		parts = append(parts, textutil.EUR(r.EUR)+" EUR")
	}
	if r.Limit > 0 {
		parts = append(parts, fmt.Sprintf("the spend limit raised from %s to %s EUR", textutil.EUR(f.CeilingEUR), textutil.EUR(f.CeilingEUR+r.Limit)))
	}
	if r.Starts > 0 {
		parts = append(parts, textutil.Plural(r.Starts, "more session", "more sessions")+" to start")
	}
	head := worthWords(r.N)
	if !r.Money {
		head += " without money"
	}
	return head + " (" + cmp.Or(textutil.AndList(parts), "no time and no money") + ")"
}

// RoomFor is the raises that give f room for n more sessions' worth; the
// money is left out when money is false.
func RoomFor(f CaseFacts, n int, money bool) Room {
	est := SessionEstimate(f)
	r := Room{
		N: n, Money: money, Est: est,
		StartsLeft: f.SessionCap - f.Attempts,
		TimeLeft:   Seconds(f.AgentTimeCapS - f.AgentTimeS),
		MoneyLeft:  f.SessionLeft(),
	}
	priced := money && est.EUR > 0
	moneyRoom := math.MaxInt
	if priced {
		moneyRoom = int(math.Floor(r.MoneyLeft / est.EUR))
	}
	r.Now, r.Starts, r.AgentTime = SessionRoom(r.StartsLeft, r.TimeLeft, est.Time, moneyRoom, n)
	if priced {
		r.EUR = fundFor(float64(r.Now+n)*est.EUR, r.MoneyLeft)
	}
	if r.EUR > 0 {
		r.Limit = float64(max(0, kernel.Cents(f.BudgetEUR+r.EUR-f.CeilingEUR))) / 100
	}
	return r
}

// RoomGuard are the args a human's press of a room posts beside its count
// and its tick: the room the card left when its readout was read
// (RoomShown), which Act reads again at the press. Any give or session
// changes one of them, so a second press on one readout meets another
// room, while a count changed after the readout does not.
var RoomGuard = []string{"shown_starts_left", "shown_time_left_s", "shown_money_left", "shown_ceiling"}

// roomFit is the largest of rooms that fits, false for none.
func roomFit(rooms []Room, fits func(Room) bool) (Room, bool) {
	for _, o := range slices.Backward(rooms) {
		if fits(o) {
			return o, true
		}
	}
	return Room{}, false
}

// fitsIn is policy.Draw.Fits with money compared in cents, as the store
// keeps it.
func fitsIn(d, in policy.Draw) bool {
	return d.Sessions <= in.Sessions && d.AgentTime <= in.AgentTime && kernel.Cents(d.EUR) <= kernel.Cents(in.EUR)
}

// fitWords names the largest count below room's that fits, and what of:
// "1 session's worth fits under it", "no session's worth fits under it".
func fitWords(f CaseFacts, room Room, what string, fits func(Room) bool) string {
	if o, ok := roomFit(Below(f, room), fits); ok {
		return worthWords(o.N) + " " + what
	}
	return "no session's worth " + what
}

// rungsText names the deciders of: "the factory, the check-in and the
// factory agent", "the factory agent and the human".
func rungsText(of [4]bool) string {
	var items []string
	for n, ok := range of {
		if ok {
			items = append(items, casekinds.Who(n))
		}
	}
	return textutil.AndList(items)
}

// monthWithin is why room's money passes the project's money left this
// month, which every decider draws within, "" when it does not: the count
// that fits names what to give instead. An overspent month leaves nothing.
func monthWithin(f CaseFacts, room Room) string {
	switch {
	case room.EUR <= 0:
		return ""
	case slices.Contains(f.Partial, "month"):
		return "the project's money left this month could not be read, so a room's money cannot be weighed against it: try again in a minute, or give the room without its money"
	}
	left := max(0, f.MonthLeftEUR)
	if kernel.Cents(room.EUR) <= kernel.Cents(left) {
		return ""
	}
	fit, ok := roomFit(Below(f, room), func(o Room) bool { return kernel.Cents(o.EUR) <= kernel.Cents(left) })
	if !ok {
		return fmt.Sprintf("the project has %s EUR left this month, which pays for no session's worth: raise the month cap by a commit (`budget.month_eur`)", textutil.EUR(left))
	}
	return fmt.Sprintf("the project has %s EUR left this month, which pays for %s: give that, or raise the month cap by a commit (`budget.month_eur`)", textutil.EUR(left), worthWords(fit.N))
}

// sessionRuns refuses an answer that needs the card's session ended.
const sessionRuns = "a session is running: wait for it to end, then answer again"

// sessionRoom is why f leaves no room to open a session, "" when it has
// it: none running, an attempt under the cap, the agent time a session
// needs (SessionLeastS), and the money an opening needs, each stop with
// the answers it holds (stopAnswers).
func sessionRoom(f CaseFacts) string {
	limit, left, need := f.agentTime()
	switch {
	case f.Running:
		return sessionRuns
	case !f.Planner && f.CapDecision != "":
		// the cap's own line names the cap, its turn and its lift
		return strings.ToLower(f.CapWait[:1]) + f.CapWait[1:]
	case f.Attempts >= f.SessionCap:
		return fmt.Sprintf("the session cap of %d is reached", f.SessionCap) + stopAnswers(casekinds.CaseSessionCap, f)
	case slices.Contains(f.Partial, "config"):
		return "the agent time cap could not be read: try again in a minute, or close the card"
	case left <= 0:
		return fmt.Sprintf("the agent time cap of %s is reached", MinutesWord(limit)) + stopAnswers(casekinds.CaseAgentTimeCap, f)
	case left < need:
		return fmt.Sprintf("the agent time cap of %s leaves %s and a session needs %s", MinutesWord(limit), MinutesWord(left), MinutesWord(need)) + stopAnswers(casekinds.CaseAgentTimeCap, f)
	case slices.Contains(f.Partial, "floor"):
		return "what an opening needs could not be read: try again in a minute, or close the card"
	case f.Unfunded():
		return fmt.Sprintf("%s EUR is left for a session and an opening needs %s EUR", textutil.EUR(f.SessionLeft()), textutil.EUR(f.FloorEUR)) + stopAnswers(casekinds.CaseBudgetFloor, f)
	}
	return ""
}
