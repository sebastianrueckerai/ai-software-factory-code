package factoryd

// activities are the upkeep part's Temporal activities by name: RegisterActivities sums them.
func (p *upkeep) activities() map[string]any {
	return map[string]any{
		ActivityBumpRed:      p.BumpRed,
		ActivityBumpTrial:    p.BumpTrial,
		ActivityBumpAdapt:    p.BumpAdapt,
		ActivityBumpCard:     p.BumpCard,
		ActivityBumpClose:    p.BumpClose,
		ActivityBumpReport:   p.BumpReport,
		ActivityFollowChecks: p.FollowChecks,
		ActivityFollowLand:   p.FollowLand,
		ActivityFollowJudge:  p.FollowJudge,
		ActivityFollowEnd:    p.FollowEnd,
		ActivityFollowAsk:    p.FollowAsk,
		ActivityFollowPR:     p.FollowPR,
		ActivityFollowClose:  p.FollowClose,
		ActivityFollowReturn: p.FollowReturn,
		ActivityFollowFail:   p.FollowFail,
	}
}
