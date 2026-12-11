package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// testCardBudget is the policy block the rig sizes a card with.
var testCardBudget = policy.Budget{TaskDefaultEUR: 2, PlanEUR: 2, TaskMaxEUR: 5, DayEUR: 20, MonthEUR: 50}
