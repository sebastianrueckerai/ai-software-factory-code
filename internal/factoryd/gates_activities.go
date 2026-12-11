package factoryd

// activities are the gates part's Temporal activities by name: RegisterActivities sums them.
func (p *gates) activities() map[string]any {
	return map[string]any{
		ActivityChangeSet:                   p.ChangeSet,
		ActivityGatePolicy:                  p.GatePolicy,
		ActivityGateMigration:               p.GateMigration,
		ActivityGateReproduction:            p.GateReproduction,
		ActivityGateCriteria:                p.GateCriteria,
		ActivityModelReview:                 p.ModelReview,
		ActivityRequestApproval:             p.RequestApproval,
		ActivityMerge:                       p.Merge,
		ActivityReportMergeFailure:          p.ReportMergeFailure,
		ActivityReportMergeRetriesExhausted: p.ReportMergeRetriesExhausted,
		ActivityUnjudged:                    p.Unjudged,
		ActivityHoldMerge:                   p.HoldMerge,
		ActivitySuperviseGate:               p.SuperviseGate,
		ActivityDropTrip:                    p.DropTrip,
		ActivityWithdrawQuestion:            p.WithdrawQuestion,
		ActivityAutoMergeNote:               p.AutoMergeNote,
		ActivitySizeCard:                    p.sizeCardReplay,
		ActivityDecideTrack:                 p.DecideTrack,
		ActivityThinIssue:                   p.ThinIssue,
		ActivityGateAudit:                   p.GateAudit,
		ActivityGateCompanion:               p.GateCompanion,
	}
}
