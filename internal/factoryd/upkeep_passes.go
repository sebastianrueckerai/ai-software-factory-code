package factoryd

import (
	"context"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// routinePasses are the upkeep part's routine passes: the follow, the
// update and the scan. Each calls the pass it names and answers the run's
// result; an update that filed its bump answers it with the bump, and the
// run hands the bump to its loop.
func (r *upkeep) routinePasses() map[passKey]routinePass {
	return map[passKey]routinePass{
		{policy.FilesPullRequest, policy.PassFollow}: r.followRoutine,
		{policy.FilesPullRequest, policy.PassUpdate}: r.updateRoutine,
		{policy.FilesReport, policy.PassScan}:        r.scanRoutine,
	}
}

func (r *upkeep) followRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	outcome, note, err := r.followPass(ctx, rr.p, rr.rt, rr.run.Run)
	if err != nil {
		return RoutineRunResult{}, err
	}
	return rr.end(outcome, note, "")
}

func (r *upkeep) updateRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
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

func (r *upkeep) scanRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	report, note, err := r.scanPass(ctx, rr.rt, rr.run.Run, rr.in.Due)
	if err != nil {
		return RoutineRunResult{}, err
	}
	if report == "" {
		return rr.end("no change", note, "")
	}
	return rr.end("reported", note, rr.told(report))
}
