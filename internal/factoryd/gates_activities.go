package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// activities are the gates part's Temporal activities by name: RegisterActivities sums them.
func (p *gates) activities() map[string]any {
	return map[string]any{
		stepnames.ActivityChangeSet:                   p.ChangeSet,
		stepnames.ActivityGatePolicy:                  p.GatePolicy,
		stepnames.ActivityGateMigration:               p.GateMigration,
		stepnames.ActivityGateReproduction:            p.GateReproduction,
		stepnames.ActivityGateCriteria:                p.GateCriteria,
		stepnames.ActivityModelReview:                 p.ModelReview,
		stepnames.ActivityRequestApproval:             p.RequestApproval,
		stepnames.ActivityMerge:                       p.Merge,
		stepnames.ActivityReportMergeFailure:          p.ReportMergeFailure,
		stepnames.ActivityReportMergeRetriesExhausted: p.ReportMergeRetriesExhausted,
		stepnames.ActivityUnjudged:                    p.Unjudged,
		stepnames.ActivityCarriedDue:                  p.CarriedDue,
		stepnames.ActivityHoldMerge:                   p.HoldMerge,
		stepnames.ActivitySuperviseGate:               p.SuperviseGate,
		stepnames.ActivityDropTrip:                    p.DropTrip,
		gateresults.ActivityWithdrawQuestion:          p.WithdrawQuestion,
		stepnames.ActivityAutoMergeNote:               p.AutoMergeNote,
		stepnames.ActivitySizeCard:                    p.sizeCardReplay,
		stepnames.ActivityDecideTrack:                 p.DecideTrack,
		stepnames.ActivityThinIssue:                   p.ThinIssue,
		stepnames.ActivityGateAudit:                   p.GateAudit,
		stepnames.ActivityGateCompanion:               p.GateCompanion,
	}
}
