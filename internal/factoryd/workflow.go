package factoryd

// budgetRefused opens the card of a task whose remaining budget cannot
// fund a call: an answer would start an attempt whose first
// call the gateway must refuse, so none is granted.
const BudgetRefused = "the remaining budget cannot fund a call"
