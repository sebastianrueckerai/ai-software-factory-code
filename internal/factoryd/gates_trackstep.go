package factoryd

import (
	"context"
	"errors"
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// StepTrack is the timeline step of the track step: the track a card
// whose filer named none goes on, direct or plan, and who decided it.
const StepTrack = "track"

// stepSizing is the step a run from before versionTrackOnce records.
const stepSizing = "sizing"

// issueSources are the sources of the cards filed from an issue or the
// API, whose issue the thin-issue check reads before the first session.
var issueSources = []string{kernel.SourceWebhook, kernel.SourceAPI}

// TrackResult is the track step's answer to the workflow: the switch of a
// card the step puts on the plan track, nil when the card stays direct.
type TrackResult struct {
	ToPlan *plans.PlanSwitch
}

// IssueInput is the state of a label step on a card's issue, the track
// step's and the thin-issue check's: the card's repository, its issue, its
// author's answers to the requests for information, screened before any
// step reads them, and its images as the vision model described them.
type IssueInput struct {
	Repository string               `json:"repository"`
	Issue      string               `json:"issue"`
	Answers    []string             `json:"answers,omitempty"`
	Images     []harness.IssueImage `json:"images,omitempty"`
}

// trackChoices are the two tracks, the direct one by its line bound.
func trackChoices(lines int) []gateway.Choice {
	return []gateway.Choice{
		{Name: policy.TrackDirect, Means: fmt.Sprintf("a coding agent makes the whole change at once, at most %d changed lines with its tests", lines)},
		{Name: policy.TrackPlan, Means: "the planner writes a spec and cuts the work into cards first"},
	}
}

// DecideTrack is the track step of card taskID, which its filer filed
// with no track: the label model answers direct or plan, and the class's
// review model answers when the label is under its bound. A card that
// carries a pull request is not decided: its work exists. A step with no
// answer keeps the card direct, and one no rung of the answer ladder
// answered files the step's repair card (FileAnswerRepair). The step is
// recorded once and first: a call that finds it answers from it. info are
// the author's answers the workflow's screening passed, which the label
// reads beside the issue.
func (r *gates) DecideTrack(ctx context.Context, taskID string, info []string) (TrackResult, error) {
	defer beatUntilDone(ctx, StepTrack)()
	step, err := r.trackStep(ctx, taskID)
	if err != nil {
		return TrackResult{}, err
	}
	if step == nil {
		t, _, err := r.task(ctx, taskID)
		if err != nil {
			return TrackResult{}, err
		}
		detail, err := r.TrackDecision(ctx, t, info)
		if err != nil {
			return TrackResult{}, err
		}
		if _, err := r.timeline.AppendOnce(ctx, taskID, StepTrack, detail); err != nil {
			return TrackResult{}, fmt.Errorf("record %s: %w", StepTrack, err)
		}
		if step, err = r.trackStep(ctx, taskID); err == nil && step == nil {
			err = fmt.Errorf("the timeline of %s holds no %s step after its record", taskID, StepTrack)
		}
		if err != nil {
			return TrackResult{}, err
		}
	}
	if track, _ := step["track"].(string); track != policy.TrackPlan {
		return TrackResult{}, nil
	}
	reason, _ := step["reason"].(string)
	return TrackResult{ToPlan: &plans.PlanSwitch{Reason: "the track step chose plan, " + reason}}, nil
}

// sizeCardReplay answers the sizing a run from before versionTrackOnce
// schedules: its card runs on the track its filer gave it.
func (r *gates) sizeCardReplay(context.Context, string, []string) (sizedRun, error) {
	return sizedRun{}, nil
}

// trackStep is card taskID's track step, nil before it is recorded.
func (r *gates) trackStep(ctx context.Context, taskID string) (map[string]any, error) {
	tl, err := r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return nil, fmt.Errorf("the timeline of %s: %w", taskID, err)
	}
	return alerts.LastStep(tl, StepTrack), nil
}

// TrackDecision is card t's track step on the answers info, its gate's
// end included: the track, who answered as its reason (labeled.line), the
// alias and the label's probability.
func (r *gates) TrackDecision(ctx context.Context, t kernel.Task, info []string) (map[string]any, error) {
	stays := func(reason string) map[string]any {
		return gateEnd(t, GateTrack, map[string]any{"track": policy.TrackDirect, "reason": reason})
	}
	if t.CarryPR > 0 {
		return stays(fmt.Sprintf("the card carries pull request #%d, whose work exists", t.CarryPR)), nil
	}
	doc := r.cfg.Policy().Document
	lines := doc.Tracks.Direct.LineBound
	p, err := prompts.Build("track", lines)
	if err != nil {
		return nil, err
	}
	v, by, err := labelAnswer[answers.TrackAnswer](ctx, r.runnerBase, t, doc.Limits.SupervisorTimeout, p, trackChoices(lines),
		IssueInput{Repository: t.Repository, Issue: t.Objective, Answers: info})
	var refusal *policy.Refusal
	var bad *BadAnswerError
	var none *noChatModelError
	switch {
	case errors.As(err, &refusal):
		return stays("the gateway refused the track step (" + refusal.Decision + "): " + refusal.Reason), nil
	case errors.As(err, &none):
		return stays(none.Error()), nil
	case errors.As(err, &bad):
		return stays("the track step's answer is no track: " + bad.Error() + "; " + FileAnswerRepair(ctx, r.store, t, err, "each card runs on the direct track")), nil
	case err != nil:
		return nil, err
	}
	detail := map[string]any{"track": v.Track, "reason": by.line(), "model": by.Model}
	if by.P > 0 {
		detail["p"] = by.P
	}
	return gateEnd(t, GateTrack, detail), nil
}
