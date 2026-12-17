package sessionfacts

// NodeWaitReason starts the line of a card that waits for a node to have
// room for its next session pod: "waits for a node: no node has 4Gi of
// memory free". The card is queued, resumed first (SetResumeWait), and the
// line rides its queue_reason, which the card's face reads.
const NodeWaitReason = "waits for a node: "

// ErrRoomLost is the activity error type of a session activity that found
// no room: the workflow waits for room again and schedules it anew.
const ErrRoomLost = "room_lost"
