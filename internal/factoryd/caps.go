package factoryd

import (
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
)

// capStop is the stop of a card the cap of decision stopped with reason and
// only a human ends.
func capStop(decision, reason string) cases.Stop {
	return cases.Stop{Reason: reason, Kind: money.CapKind(decision)}
}

// capWaitStop is the stop of a card a cap of decision stopped, whose wait
// ends on its own when the cap's period turns (CapWaitReason).
func capWaitStop(decision, reason string) cases.Stop {
	return cases.Stop{Reason: reason, Kind: money.CapKind(decision), Facts: map[string]any{money.FactCapResumes: decision}}
}

// capWaitOf is the wait on a cap the task's last ask holds (askAnchorsOf,
// newest last): the words of the ask's case, a stop that waits on a cap
// which resumes on its own (capWaitStop), the turn of the cap's period and
// the cap's decision; none when it asks otherwise.
func capWaitOf(asks []cases.AskAnchor, ofCard []cases.Case) (reason string, until time.Time, decision string) {
	if len(asks) == 0 {
		return "", time.Time{}, ""
	}
	last := asks[len(asks)-1]
	i := slices.IndexFunc(ofCard, func(c cases.Case) bool { return c.ID == last.CaseID })
	if i < 0 {
		return "", time.Time{}, ""
	}
	c := ofCard[i]
	if d := cases.FactString(c, money.FactCapResumes); d != "" {
		return cases.AskBody(c), money.CapTurn(d, last.Asked), d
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
