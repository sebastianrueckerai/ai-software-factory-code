package factoryd

import (
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
)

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

// OuterGuardRefused reports whether refusal is LiteLLM's outer guard firing
// while the ledger eur is below the cap limit.
func OuterGuardRefused(refusal string, eur, limit float64) bool {
	return strings.HasPrefix(refusal, gateway.ProxyBudgetRefusal) && eur < limit
}
