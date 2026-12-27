package sessionfacts

// NodeWaitReason starts the line of a card that waits for a node to have
// room for its next session pod: "waits for a node: no node has 4Gi of
// memory free". The card is queued, resumed first (SetResumeWait), and the
// line rides its queue_reason, which the card's face reads. A gate's runner
// pod that waits for a node shows the same line on its in-review card
// (SetGateWait).
const NodeWaitReason = "waits for a node: "

// ErrRoomLost is the activity error type of a session activity that found
// no room: the workflow waits for room again and schedules it anew.
const ErrRoomLost = "room_lost"

// PartWaitReason starts the line of a card that waits for the move of a
// part whose stored data the move can change: no session starts and no pull
// request merges until that move ends.
const PartWaitReason = "waits for the move of part "
