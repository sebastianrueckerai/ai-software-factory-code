package factoryd

// activities are the ladder part's Temporal activities by name: RegisterActivities sums them.
func (p *ladder) activities() map[string]any {
	return map[string]any{
		ActivityEndCase:     p.EndCase,
		ActivityCaseState:   p.CaseState,
		ActivityRecordGrant: p.RecordGrant,
		ActivityAuditDraw:   p.AuditDraw,
		ActivityAgentDraw:   p.AgentDraw,
		ActivityOpenTrip:    p.openTrip,
	}
}
