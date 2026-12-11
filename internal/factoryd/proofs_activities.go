package factoryd

// activities are the proofs part's Temporal activities by name: RegisterActivities sums them.
func (p *proofs) activities() map[string]any {
	return map[string]any{
		ActivityHoldoutSettlement: p.SettleHoldouts,
		ActivityProofsAtMain:      p.ProofsAtMain,
	}
}
