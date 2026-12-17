package plans

// The plan (stage11-design.md section 1.2, roadmap 225): a plan-track
// card's planner answers a plan; a revision with no open question files
// its cards on the direct track and the plan card ends done in the same
// step, and one with open questions waits for the writers' answers, which
// the planner revises it with.
const (
	// SignalPlanAnswered is the console's answer to a plan's question
	// (AnswerPlan): Author the member, Revision and Index the question.
	SignalPlanAnswered = "plan_answered"

	ActivityRunPlan     = "RunPlan"
	ActivityRequestPlan = "RequestPlan"
	// ActivityOpenPlanQuestions counts a revision's open questions.
	ActivityOpenPlanQuestions = "OpenPlanQuestions"
)

// The dependency wait (stage11-design.md section 1.5): a card of a process
// with the dependencies block starts once every card it depends on is done.
const (
	// SignalDepEnded wakes a waiting card: a card it depends on ended.
	SignalDepEnded = "dep_ended"
	// GateDependencies is the gate of a card in waiting-deps.
	// ActivityDependencies asks where a card's dependencies stand.
	ActivityDependencies = "Dependencies"
)

// ActivityExplore runs the exploration step of a direct card (Explore).
const ActivityExplore = "Explore"
