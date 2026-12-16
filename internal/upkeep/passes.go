package upkeep

import (
	"context"
)

func (r *Jobs) followRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	outcome, note, err := r.followPass(ctx, rr.p, rr.rt, rr.run.Run)
	if err != nil {
		return RoutineRunResult{}, err
	}
	return rr.end(outcome, note, "")
}

func (r *Jobs) updateRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	// the run's one inbox row is its report (BumpReport)
	b, note, err := r.updatePass(ctx, rr.p, rr.rt, rr.run.Run, rr.run.Started, rr.loc, rr.in)
	if err != nil {
		return RoutineRunResult{}, err
	}
	if b == nil {
		return rr.end("no change", note, "")
	}
	res, err := rr.filed(b.Card.TaskID, b.Card.Issue, note, "")
	if err != nil {
		return RoutineRunResult{}, err
	}
	res.Bump = b
	return res, nil
}

func (r *Jobs) scanRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	report, note, err := r.scanPass(ctx, rr.rt, rr.run.Run, rr.in.Due)
	if err != nil {
		return RoutineRunResult{}, err
	}
	if report == "" {
		return rr.end("no change", note, "")
	}
	return rr.end("reported", note, rr.told(report))
}
