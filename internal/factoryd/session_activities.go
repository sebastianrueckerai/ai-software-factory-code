package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"

// activities are the session part's Temporal activities by name: RegisterActivities sums them.
func (p *session) activities() map[string]any {
	return map[string]any{
		stepnames.ActivityAwaitRoom:      p.AwaitRoom,
		stepnames.ActivityScreen:         p.Screen,
		stepnames.ActivityJudgeScreening: p.JudgeScreening,
		stepnames.ActivityScreenAnswer:   p.ScreenAnswer,
		stepnames.ActivityRunReport:      p.RunReport,
	}
}
