package kernel

// WorkBoundReason starts the reason of a card the count refused, "work
// bound N of M" with N the slots held and M the project's bound, or "work
// bound nodes unreadable": one kind of reason with a wait for a node's room
// (sessionfacts.NodeWaitReason), whatever its numbers, so its first
// refusal's time holds.
const WorkBoundReason = "work bound "

// CIJobsFirst ends, after their count, the part of a card's queue reason
// that says how many CI jobs that began to wait for room before the card
// keep it from starting.
const CIJobsFirst = " CI jobs first"

const QueueNoIssue = "no issue"

// The refusals admit records on a queued card beside the work bound's
// (admissionWait): it has no issue yet, it waits on an open dependency
// (QueueWaitsOn and the dependency's number, then QueuePlanFailed when it
// is the card's own plan and failed), its plan has a replan pending
// (QueuePlanReplan) or a record that could not be read (QueuePlanUnread),
// its project spent its month cap, or it is an update card and the update
// cards of the last updateDay spent the update routine's budget_eur. A repair
// card of a red main waits with QueueMainRuns while main's red run runs again. An
// update card behind another one of its project waits on it with
// QueueWaitsOn too. The plan of a card closed, so the card never starts and
// the next criteria pass stops it (QueuePlanClosed).
const (
	QueueWaitsOn    = "waits on #"
	QueueWaitsMain  = "waits on main"
	QueueMainRuns   = QueueWaitsMain + ": its red run runs again, because a companion repository moved"
	QueuePlanFailed = ", the plan, which failed: the plan's card asks"
	QueuePlanReplan = ", the plan: its new revision is not filed yet"
	QueuePlanClosed = ", the plan, which closed: the card stops"
	QueuePlanUnread = ", the plan: the factory could not read its record and tries again each minute"
	QueueMonthCap   = "project month cap"
	QueueUpdateCap  = "update budget"
)

// The waits that no refusal of admit writes: a hold's line starts with
// QueueHoldUntil, a stage's card that merged shows QueueWaitsStage, a red
// main's human card says QueuePaused until a green push run, and
// ProviderWaitMark opens what a step says that waits on the model provider.
const (
	QueueHoldUntil   = "on hold until "
	QueueWaitsStage  = "waits for its stage's merge into main"
	QueuePaused      = "The merge queue stays paused until a push run of main is green."
	ProviderWaitMark = "waits on the model provider: "
)

// A card that merge.groups holds back says QueuePlanWait, the open plan's
// issue number and QueuePlanWaitEnd.
const (
	QueuePlanWait    = "waits for plan #"
	QueuePlanWaitEnd = " to close on main: merge.groups is one_at_a_time"
)

// StageBranchFormat names a stage's branch by its plan and revision.
const StageBranchFormat = "stage-%s-r%d"

// SalvageBranch is the fork's branch that keeps main as it stood before
// plan's first group revert, the plan's work then on it. A later revert
// keeps it: the work it takes off stays in main's history. It also keeps a
// stage's branch that goes with no merge into main (salvageStage), and what it
// kept before then stands beside it as salvage/<plan>.<commit>.
func SalvageBranch(plan string) string { return "salvage/" + plan }
