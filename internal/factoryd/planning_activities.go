package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// activities are the planning part's Temporal activities by name: RegisterActivities sums them.
func (p *planning) activities() map[string]any {
	return map[string]any{
		plans.ActivityDependencies:          p.Dependencies,
		plans.ActivityRunPlan:               p.RunPlan,
		plans.ActivityExplore:               p.Explore,
		plans.ActivityRequestPlan:           p.RequestPlan,
		plans.ActivityOpenPlanQuestions:     p.OpenPlanQuestions,
		stepnames.ActivityBecomePlan:        p.BecomePlan,
		stepnames.ActivityReplanChild:       p.ReplanChild,
		stepnames.ActivitySupersedeApproval: p.SupersedeApproval,
		stepnames.ActivityReplanStopped:     p.ReplanStopped,
	}
}
