package factoryd

// StepProviderRefused is the timeline step of a task waiting on the model
// provider after a refused session.
const StepProviderRefused = "provider_refused"

// budgetRefused opens the card of a task whose remaining budget cannot
// fund a call: an answer would start an attempt whose first
// call the gateway must refuse, so none is granted.
const BudgetRefused = "the remaining budget cannot fund a call"
