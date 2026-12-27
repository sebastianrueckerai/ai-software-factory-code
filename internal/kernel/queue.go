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
