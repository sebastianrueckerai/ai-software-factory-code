package upkeep

import (
	"context"
	"time"
)

func (r *Jobs) followRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	outcome, note, err := r.followPass(ctx, rr.p, rr.rt, rr.run.Run)
	if err != nil {
		return RoutineRunResult{}, err
	}
	return rr.end(outcome, note, "")
}

// updateRoutine runs the finder and ends the run. Monday's scheduled run
// reports the units that stay at their version.
func (r *Jobs) updateRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	did, err := r.updatePass(ctx, rr.p, rr.rt, rr.run.Run, rr.in)
	if err != nil {
		return RoutineRunResult{}, err
	}
	if rr.in.Trigger == "cron" && rr.in.Due.In(rr.loc).Weekday() == time.Monday {
		if report := did.weekly(rr.rt.Title); report != "" {
			return rr.end("reported", did.note(), rr.told(report))
		}
	}
	outcome := "filed"
	if len(did.filed)+len(did.moved) == 0 {
		outcome = "no change"
	}
	return rr.end(outcome, did.note(), "")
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
