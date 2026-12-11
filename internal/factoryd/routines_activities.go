package factoryd

// activities are the routines part's Temporal activities by name: RegisterActivities sums them.
func (p *routines) activities() map[string]any {
	return map[string]any{
		ActivityRoutineRun:       p.RoutineRun,
		ActivityRoutineRunFailed: p.RoutineRunFailed,
	}
}
