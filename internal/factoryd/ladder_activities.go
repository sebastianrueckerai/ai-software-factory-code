package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// activities are the ladder part's Temporal activities by name: RegisterActivities sums them.
func (p *ladder) activities() map[string]any {
	return map[string]any{
		stepnames.ActivityEndCase:     p.EndCase,
		stepnames.ActivityCaseState:   p.CaseState,
		stepnames.ActivityRecordGrant: p.RecordGrant,
		stepnames.ActivityAuditDraw:   p.AuditDraw,
		stepnames.ActivityAgentDraw:   p.AgentDraw,
		stepnames.ActivityOpenTrip:    p.openTrip,
	}
}
