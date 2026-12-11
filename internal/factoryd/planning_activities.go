package factoryd

// activities are the planning part's Temporal activities by name: RegisterActivities sums them.
func (p *planning) activities() map[string]any {
	return map[string]any{
		ActivityDependencies:      p.Dependencies,
		ActivityRunPlan:           p.RunPlan,
		ActivityExplore:           p.Explore,
		ActivityRequestPlan:       p.RequestPlan,
		ActivityOpenPlanQuestions: p.OpenPlanQuestions,
		ActivityBecomePlan:        p.BecomePlan,
		ActivityReplanChild:       p.ReplanChild,
		ActivitySupersedeApproval: p.SupersedeApproval,
		ActivityReplanStopped:     p.ReplanStopped,
	}
}
