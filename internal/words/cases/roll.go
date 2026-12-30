package cases

import (
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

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
	// Companions is, by companion repository, the head of its main that main's
	// red was last judged with. Rerun is set while main's red runs run again
	// because one of them moved: no session of a repair card starts then. Reran
	// says that they did once in this pause: a later move holds no card.
	Companions   map[string]string
	Rerun, Reran bool
}

// unheldSources are the sources whose cards no pause holds: the repair card of a
// red main, also before the pause names it, and the canary, which proves the
// cluster and whose move of a part waits for it. A report merges nothing and
// waits for no slot, so no pause is asked for it.
var unheldSources = []string{kernel.SourceMainFix, kernel.SourceCanary}

// Holds reports whether the pause holds card t: every card that merges into
// main but its own and those of unheldSources.
func (p QueuePause) Holds(t kernel.Task) bool {
	return t.MergesInto() == kernel.MainBranch && t.ID != p.FixTask && t.ID != p.RevertTask && !slices.Contains(unheldSources, t.Source)
}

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
