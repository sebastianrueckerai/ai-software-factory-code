package factoryd

import (
	"context"
	"errors"
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// StepThinIssue is the timeline step of a card's thin-issue check: thin,
// who answered (model) at the label's p, and its line (reason).
const StepThinIssue = "thin_issue"

// thinIssueAsk is the question factoryd asks the author of a thin issue
// through the information request, before any session.
const thinIssueAsk = "Before an agent starts on this issue, it needs to reproduce the problem: " +
	"the steps that show it, what you expected and what happened instead, and where it happens."

// thinChoices are the thin-issue check's two sides, yes first.
var thinChoices = []gateway.Choice{
	{Name: "true", Means: "thin: it reports a fault and gives nothing to reproduce or find it by"},
	{Name: "false", Means: "not thin: anything else"},
}

// ThinIssue checks card taskID's issue before its first session: the
// question its author is asked when the issue is thin, "" when it is not.
// The check is recorded once and first, and a call that finds it answers
// from it.
func (r *Runner) ThinIssue(ctx context.Context, taskID string) (string, error) {
	defer beatUntilDone(ctx, "thin-issue check")()
	tl, err := r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return "", fmt.Errorf("the timeline of %s: %w", taskID, err)
	}
	step := lastStep(tl, StepThinIssue)
	if step == nil {
		t, _, err := r.task(ctx, taskID)
		if err != nil {
			return "", err
		}
		if step, err = r.thinIssue(ctx, t); err != nil {
			return "", err
		}
		if _, err := r.timeline.AppendOnce(ctx, taskID, StepThinIssue, step); err != nil {
			return "", fmt.Errorf("record %s: %w", StepThinIssue, err)
		}
		if tl, err = r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl"); err != nil {
			return "", fmt.Errorf("the timeline of %s: %w", taskID, err)
		}
		step = lastStep(tl, StepThinIssue)
	}
	if thin, _ := step["thin"].(bool); thin {
		return thinIssueAsk, nil
	}
	return "", nil
}

// thinIssue is card t's thin-issue step: the label step on its issue. A
// card that carries a pull request is not checked, nor one whose classes
// name no review model to answer below the bound, and a check the gateway
// refused or no rung answered lets the card run as filed.
func (r *Runner) thinIssue(ctx context.Context, t Task) (map[string]any, error) {
	switch {
	case t.CarryPR > 0:
		return map[string]any{"thin": false, "reason": fmt.Sprintf("the card carries pull request #%d, whose work exists", t.CarryPR)}, nil
	case r.callModel(t, policy.PurposeThinIssue) == "":
		return map[string]any{"thin": false, "reason": "the card's classes name no review model, which answers the check below its bound"}, nil
	}
	p, err := prompts.Build("thin-issue", "")
	if err != nil {
		return nil, err
	}
	v, by, err := labelAnswer[ThinAnswer](ctx, r, t, r.cfg.Policy().Document.Limits.SupervisorTimeout, p, thinChoices, issueInput{t.Repository, t.Objective})
	var refusal *policy.Refusal
	var bad *badAnswerError
	switch {
	case errors.As(err, &refusal):
		return map[string]any{"thin": false, "reason": "the gateway refused the check (" + refusal.Decision + "): " + refusal.Reason}, nil
	case errors.As(err, &bad):
		return map[string]any{"thin": false, "reason": "the check's answer is no yes or no: " + bad.Error()}, nil
	case err != nil:
		return nil, err
	}
	step := map[string]any{"thin": v.Thin, "model": by.Model, "reason": by.line()}
	if by.P > 0 {
		step["p"] = by.P
	}
	return step, nil
}
