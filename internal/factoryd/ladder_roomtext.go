package factoryd

import (
	"fmt"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// Readout is room r on f as a human reads it under its count: a row each
// for the agent time and the money, the spend limit's raise and the
// starts, each "" unless it rises, and the project's money left this
// month.
type Readout struct {
	Time, Money   RoomRow
	Grant         string
	Limit, Starts string
	Month         string
}

// RoomRow is a row of a readout: what is left, what the press adds and
// what there is then. Adds is "" where the press adds nothing, and Not
// then says why: "enough", or "left out" for money the press leaves out.
type RoomRow struct{ Left, Adds, Not, Then string }

// EachLine says one session's worth on f and where it comes from, as it
// stands beside the count.
func EachLine(f cases.CaseFacts) string {
	est := cases.SessionEstimate(f)
	from := "the policy's estimate before its first session"
	if est.FromSessions > 0 {
		from = "from its " + textutil.Plural(est.FromSessions, "session", "sessions") + " so far"
	}
	return fmt.Sprintf("Each is about %s and %s EUR, %s.", cases.MinText(est.Time), textutil.EUR(est.EUR), from)
}

// ReadoutOf is the readout of room r on f.
func ReadoutOf(f cases.CaseFacts, r cases.Room) Readout {
	out := Readout{Time: RoomRow{Left: minShown(r.TimeLeft)}, Grant: r.GrantText(), Limit: r.LimitLine(f), Starts: r.StartsLine(), Month: MonthLine(f)}
	if r.AgentTime > 0 {
		out.Time.Adds, out.Time.Then = cases.MinText(r.AgentTime), minShown(r.TimeLeft+r.AgentTime)
	} else {
		out.Time.Not, out.Time.Then = "enough", out.Time.Left
	}
	out.Money = MoneyRow(r.MoneyLeft, r.EUR)
	if !r.Money {
		out.Money = RoomRow{Left: out.Money.Left, Not: "left out", Then: out.Money.Left}
	}
	return out
}

// MoneyRow is the row of a raise of eur on left EUR left; with nothing
// to add the money is enough.
func MoneyRow(left, eur float64) RoomRow {
	row := RoomRow{Left: eurShown(left)}
	if kernel.Cents(eur) <= 0 {
		row.Not, row.Then = "enough", row.Left
		return row
	}
	row.Adds, row.Then = textutil.EUR(eur)+" EUR", eurShown(left+eur)
	return row
}

// MonthLine says the project's money left this month on f.
func MonthLine(f cases.CaseFacts) string {
	if slices.Contains(f.Partial, "month") {
		return "The project's money left this month could not be read."
	}
	return "The project has " + eurShown(f.MonthLeftEUR) + " left this month."
}

// minShown says d in whole minutes, "none" when that is not above 0.
func minShown(d time.Duration) string {
	if d.Round(time.Minute) <= 0 {
		return "none"
	}
	return cases.MinText(d)
}

// eurShown says eur in EUR, "none" when its cents are not above 0.
func eurShown(eur float64) string {
	if kernel.Cents(eur) <= 0 {
		return "none"
	}
	return textutil.EUR(eur) + " EUR"
}
