package factoryd

// activities are the session part's Temporal activities by name: RegisterActivities sums them.
func (p *session) activities() map[string]any {
	return map[string]any{
		ActivityAwaitRoom:      p.AwaitRoom,
		ActivityScreen:         p.Screen,
		ActivityJudgeScreening: p.JudgeScreening,
		ActivityScreenAnswer:   p.ScreenAnswer,
		ActivityRunReport:      p.RunReport,
	}
}
