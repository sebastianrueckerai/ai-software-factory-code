package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"

// activities are the proofs part's Temporal activities by name: RegisterActivities sums them.
func (p *proofs) activities() map[string]any {
	return map[string]any{
		stepnames.ActivityHoldoutSettlement: p.SettleHoldouts,
		stepnames.ActivityProofsAtMain:      p.ProofsAtMain,
		stepnames.ActivityRunFiledProofs:    p.RunFiledProofs,
	}
}
