package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"

// activities are the planning part's Temporal activities by name: RegisterActivities sums them.
func (p *planning) activities() map[string]any {
	return map[string]any{
		ActivityDependencies:                p.Dependencies,
		ActivityRunPlan:                     p.RunPlan,
		ActivityExplore:                     p.Explore,
		ActivityRequestPlan:                 p.RequestPlan,
		ActivityOpenPlanQuestions:           p.OpenPlanQuestions,
		stepnames.ActivityBecomePlan:        p.BecomePlan,
		stepnames.ActivityReplanChild:       p.ReplanChild,
		stepnames.ActivitySupersedeApproval: p.SupersedeApproval,
		stepnames.ActivityReplanStopped:     p.ReplanStopped,
	}
}
