package kernel

import (
	"math"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// ProjectSpend is a project's ledger spend in one UTC month: EUR is the
// project cap's count, from the project's newest reset in the month
// (Reset, nil without one), ChatEUR the part of it its chat tasks
// booked, JudgmentEUR the part of that the factory's judgment booked
// there (policy.JudgmentPurposes), and AllEUR the month's whole. Hit says
// the gateway refused a call at the project's month cap since its count
// started.
type ProjectSpend struct {
	EUR, ChatEUR, JudgmentEUR, AllEUR float64
	Hit                               bool
	Reset                             *policy.CapReset
}

// Cents is eur in whole cents — math.Round, half away from zero — the
// unit money compares in: the size gate's held budget, a replan's
// carry, the question cost checks and the console's fund answers.
func Cents(eur float64) int64 { return int64(math.Round(eur * 100)) }
