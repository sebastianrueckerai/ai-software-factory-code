package cases

import "time"

// QueuePause is a project's paused merge queue: main is red since the run.
// A pause with no card waits on its run's re-run.
// A pause with a Plan is that plan's group revert instead: Reverts are the
// cards whose merges it undoes, RevertTask its card. Main's own runs leave
// it alone.
type QueuePause struct {
	Project             string
	RunID               int64
	SHA                 string
	Since               time.Time
	FixTask, RevertTask string
	Plan                string
	Reverts             []string
}

// Holds reports whether the pause holds card id: every card but its own.
func (p QueuePause) Holds(id string) bool { return id != p.FixTask && id != p.RevertTask }

// RollWatched is what a roll's watch time found. Why is empty when the
// roll held.
type RollWatched struct{ Why string }

// RollReverted is what the revert of a roll's merge came to: PR, the pull
// request that reverts it, and Why, what stands in the way when that pull
// request did not merge.
type RollReverted struct {
	PR  int64
	Why string
}

// RollAskMarker names the roll ladder's question in the card it files,
// so StandingQuestion recognises it while it waits.
const RollAskMarker = "rolls failed since the last one merged"

// RolloutResult is what a roll's wait for its rollout answers:
// Confirmed once every image its merge changed runs on its Deployment
// and is available, Live the Deployments that went Live.
type RolloutResult struct {
	Confirmed bool
	Live      []string
}
