package sessionfacts

import "strings"

// NodeWaitReason starts the line of a card that waits for a node to have
// room for its next session pod: "waits for a node: a session needs 4Gi of
// memory, and no node has it free. 3 checks and 2 sessions hold the nodes."
// The card is queued, never started (SetQueueReason) or resumed first
// (SetResumeWait), and the line rides its queue_reason, which the card's
// face reads. A gate's runner pod that waits for a node shows the same line
// on its in-review card (SetGateWait).
const NodeWaitReason = "waits for a node: "

// RoomStaysFull ends a NodeWaitReason line when no node would have the room
// even with every session and check ended.
const RoomStaysFull = "Other pods hold the nodes, so this wait does not end when a session or a check ends."

// NodesUnread is the reason of a NodeWaitReason line while the nodes cannot
// be read: a fault of the cluster's access, not a want of room.
const NodesUnread = "the nodes cannot be read"

// RoomWaitEnds reports whether queue reason r is a wait for a node's room
// that ends by itself.
func RoomWaitEnds(r string) bool {
	return strings.HasPrefix(r, NodeWaitReason) && !strings.HasSuffix(r, RoomStaysFull) && !strings.HasSuffix(r, NodesUnread)
}

// ErrRoomLost is the activity error type of a session activity that found
// no room: the workflow waits for room again and schedules it anew.
const ErrRoomLost = "room_lost"

// PartWaitReason starts the line of a card that waits for the pause of a
// part's move: no session and no check starts and no pull request merges until
// that move ends.
const PartWaitReason = "waits for the update of "
