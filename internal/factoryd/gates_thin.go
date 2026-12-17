package factoryd

import (
	"context"
	"errors"
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// thinIssueAsk is factoryd's request to the author of a thin issue
// through the information request, before any session: its reason, which
// thinAsked tells from an agent's request.
const thinIssueAsk = "Please reply on this issue with the steps that show the problem, what you expected and what happened instead, and where it happens."

// thinAsked tells factoryd's own thin-issue request from an agent's
// request for information.
func thinAsked(reason string) bool { return reason == thinIssueAsk }

// The thin-issue request's case on the board: its face's ask and why, the
// effect of a human's answer in their own words, and the kind's words.
const (
	thinFaceAsk      = "What reproduces the fault this issue reports: the steps, what was expected and what happened, and where?"
	thinFaceWhy      = "The issue gives nothing to reproduce its fault by, so no session starts until someone says how."
	thinAnswerEffect = "Posts your answer on the issue as you, and the card starts."
	thinKindWords    = "request for reproduction steps"
)

// thinCase tells a case of factoryd's thin-issue request.
func thinCase(c cases.Case) bool {
	return c.Kind == casekinds.CaseAgentRequestInfo && thinAsked(cases.FactString(c, "reason"))
}

// thinChoices are the thin-issue check's two sides, yes first.
var thinChoices = []gateway.Choice{
	{Name: "true", Means: "thin: it reports a fault and gives nothing to reproduce or find it by"},
	{Name: "false", Means: "not thin: anything else"},
}

// ThinIssue checks card taskID's issue before its first session: the
// question its author is asked when the issue is thin, "" when it is not.
// The check is recorded once and first, and a call that finds it answers
// from it.
func (r *gates) ThinIssue(ctx context.Context, taskID string) (string, error) {
	defer beatUntilDone(ctx, "thin-issue check")()
	tl, err := r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return "", fmt.Errorf("the timeline of %s: %w", taskID, err)
	}
	step := alerts.LastStep(tl, gateresults.StepThinIssue)
	if step == nil {
		t, _, err := r.task(ctx, taskID)
		if err != nil {
			return "", err
		}
		if step, err = r.ThinIssueStep(ctx, t); err != nil {
			return "", err
		}
		if _, err := r.timeline.AppendOnce(ctx, taskID, gateresults.StepThinIssue, step); err != nil {
			return "", fmt.Errorf("record %s: %w", gateresults.StepThinIssue, err)
		}
		if tl, err = r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl"); err != nil {
			return "", fmt.Errorf("the timeline of %s: %w", taskID, err)
		}
		step = alerts.LastStep(tl, gateresults.StepThinIssue)
	}
	if thin, _ := step["thin"].(bool); thin {
		return thinIssueAsk, nil
	}
	return "", nil
}

// ThinIssueStep is card t's thin-issue step: the label step on its issue and
// its images. A
// card that carries a pull request is not checked, and a check the
// gateway refused, no model could answer or no rung answered lets the
// card run as filed; the last files the step's repair card
// (FileAnswerRepair).
func (r *gates) ThinIssueStep(ctx context.Context, t kernel.Task) (map[string]any, error) {
	if t.CarryPR > 0 {
		return map[string]any{"thin": false, "reason": fmt.Sprintf("the card carries pull request #%d, whose work exists", t.CarryPR)}, nil
	}
	p, err := prompts.Build("thin-issue", "")
	if err != nil {
		return nil, err
	}
	v, by, err := labelAnswer[ThinAnswer](ctx, r.runnerBase, t, r.cfg.Policy().Document.Limits.SupervisorTimeout, p, thinChoices, IssueInput{Repository: t.Repository, Issue: t.Objective, Images: r.issueImages(ctx, t, r.cfg.Policy().Document, nil)})
	var refusal *policy.Refusal
	var bad *BadAnswerError
	var none *noChatModelError
	switch {
	case errors.As(err, &refusal):
		return map[string]any{"thin": false, "reason": "the gateway refused the check (" + refusal.Decision + "): " + refusal.Reason}, nil
	case errors.As(err, &none):
		return map[string]any{"thin": false, "reason": none.Error()}, nil
	case errors.As(err, &bad):
		repair := FileAnswerRepair(ctx, r.store, t, err, "each issue runs as filed, its author not asked how to reproduce its fault")
		return map[string]any{"thin": false, "reason": "the check's answer is no yes or no: " + bad.Error() + "; " + repair}, nil
	case err != nil:
		return nil, err
	}
	step := map[string]any{"thin": v.Thin, "model": by.Model, "reason": by.line()}
	if by.P > 0 {
		step["p"] = by.P
	}
	return step, nil
}
