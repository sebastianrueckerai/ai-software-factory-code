package factoryd

// activities are the roll part's Temporal activities by name: RegisterActivities sums them.
func (p *roll) activities() map[string]any {
	return map[string]any{
		ActivityRollCommit:   p.RollCommit,
		ActivityAwaitRollout: p.AwaitRollout,
		ActivityWatchRoll:    p.WatchRoll,
		ActivityRevertRoll:   p.RevertRoll,
	}
}
