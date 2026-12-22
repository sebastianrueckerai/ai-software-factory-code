package kernel

// WorkBoundReason starts the reason of a card the count refused, "work
// bound N of M" with N the slots held and M the project's bound, "work
// bound N of N on the nodes" with N the slots held across every project
// when the nodes have no room left for the card's session pod, or "work
// bound nodes unreadable": one kind of reason whatever its numbers, so its
// first refusal's time holds.
const WorkBoundReason = "work bound "

// NodesFull marks, inside a card's queue reason, that the count had room
// and the nodes had none for the card's session pod.
const NodesFull = " on the nodes"

const QueueNoIssue = "no issue"
