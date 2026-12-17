package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// activities are the roll part's Temporal activities by name: RegisterActivities sums them.
func (p *roll) activities() map[string]any {
	return map[string]any{
		stepnames.ActivityRollCommit:   p.RollCommit,
		stepnames.ActivityAwaitRollout: p.AwaitRollout,
		cases.ActivityWatchRoll:        p.WatchRoll,
		cases.ActivityRevertRoll:       p.RevertRoll,
	}
}
