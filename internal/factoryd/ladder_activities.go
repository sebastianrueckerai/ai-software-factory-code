package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"

// activities are the ladder part's Temporal activities by name: RegisterActivities sums them.
func (p *ladder) activities() map[string]any {
	return map[string]any{
		cases.ActivityEndCase:     p.EndCase,
		cases.ActivityCaseState:   p.CaseState,
		cases.ActivityRecordGrant: p.RecordGrant,
		cases.ActivityAuditDraw:   p.AuditDraw,
		cases.ActivityAgentDraw:   p.AgentDraw,
		cases.ActivityOpenTrip:    p.openTrip,
	}
}
