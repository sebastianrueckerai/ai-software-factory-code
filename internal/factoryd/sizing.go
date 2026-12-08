package factoryd

import (
	"context"
	"errors"
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// StepSizing is the timeline step of a card's sizing: the size it goes on
// with, the filer's and the sizing's, its line after the size (reason,
// SizedLine), who sized it (model) at the label's p, and whether it goes
// to the planner (plan).
const StepSizing = "sizing"

// sizedSources are the sources of the cards a person or the chat files.
var sizedSources = []string{SourceWebhook, SourceAPI}

// SizeResult is SizeCard's answer: ToPlan is the switch of a card that is
// not small, nil when the card stays direct.
type SizeResult struct {
	ToPlan *PlanSwitch
	Size   string // the card's size after the step, "" for a card no size binds
}

// issueInput is the state of a label step on a card's issue, the sizing's
// and the thin-issue check's: the card's repository, its issue, its
// author's answers to the requests for information, screened before any
// step reads them, and its images as the vision model described them.
type issueInput struct {
	Repository string               `json:"repository"`
	Issue      string               `json:"issue"`
	Answers    []string             `json:"answers,omitempty"`
	Images     []harness.IssueImage `json:"images,omitempty"`
}

// sizeChoices are the sizes in their fixed order, each by lines' bounds.
func sizeChoices(lines map[string]int) []gateway.Choice {
	return []gateway.Choice{
		{Name: "small", Means: fmt.Sprintf("at most %d changed lines, added plus deleted", lines["small"])},
		{Name: "medium", Means: fmt.Sprintf("more than %d and at most %d changed lines", lines["small"], lines["medium"])},
		{Name: "large", Means: fmt.Sprintf("more than %d changed lines", lines["medium"])},
	}
}

// sizingQuestion closes the sizing's question after its bounds.
const sizingQuestion = "Which size fits the whole change the card in `state` needs?"

// sizingText is the sizing's facts: the bounds of lines and its question.
func sizingText(lines map[string]int) (string, error) {
	return sizingFacts(lines) + " " + sizingQuestion, nil
}

// SizeCard sizes card taskID before its first session. A card that
// carries a pull request is not sized: its work exists. A writer's filed
// medium or large goes to the planner unsized; an outsider's filed size
// is no floor. Otherwise the label step sizes it on its issue, and a
// sizing with no size keeps the card as filed; one no rung of the answer
// ladder answered files the step's repair card (fileAnswerRepair). The
// sizing sets the size,
// and the budget of its size when the card still holds its filing's: a
// raise keeps its value. The sizing step is recorded once and first; the
// write follows from it, and a call that finds the step completes that
// write and answers from it. info are the author's answers the
// workflow's screening passed, which the label reads beside the issue.
func (r *Runner) SizeCard(ctx context.Context, taskID string, info []string) (SizeResult, error) {
	defer beatUntilDone(ctx, "sizing")()
	step, err := r.sizingStep(ctx, taskID)
	if err != nil {
		return SizeResult{}, err
	}
	if step == nil {
		if step, err = r.recordSizing(ctx, taskID, info); err != nil {
			return SizeResult{}, err
		}
	}
	return r.sized(ctx, taskID, step)
}

// recordSizing sizes card taskID with the answers info and records its
// sizing step, unless a parallel attempt recorded one first; it answers
// the step recorded.
func (r *Runner) recordSizing(ctx context.Context, taskID string, info []string) (map[string]any, error) {
	t, _, err := r.task(ctx, taskID)
	if err != nil {
		return nil, err
	}
	detail, err := r.sizing(ctx, t, info)
	if err != nil {
		return nil, err
	}
	if _, err := r.timeline.AppendOnce(ctx, taskID, StepSizing, detail); err != nil {
		return nil, fmt.Errorf("record %s: %w", StepSizing, err)
	}
	step, err := r.sizingStep(ctx, taskID)
	if err == nil && step == nil {
		err = fmt.Errorf("the timeline of %s holds no %s step after its record", taskID, StepSizing)
	}
	return step, err
}

// sizingStep is card taskID's sizing step, nil before it is recorded.
func (r *Runner) sizingStep(ctx context.Context, taskID string) (map[string]any, error) {
	tl, err := r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return nil, fmt.Errorf("the timeline of %s: %w", taskID, err)
	}
	return lastStep(tl, StepSizing), nil
}

// sizing is card t's sizing step on the answers info, its gate's end
// included. Only a step that answered a size carries it as sized, with
// who answered as its reason (SizedLine), the alias and the label's
// probability. A sized step that changes the card's size carries
// held_cents, the budget the card holds, and budget_eur, the budget the
// write sets: the sized size's when the card asked no budget and holds
// its filing's, else the one it holds.
func (r *Runner) sizing(ctx context.Context, t Task, info []string) (map[string]any, error) {
	if t.CarryPR > 0 {
		return gateEnd(t, GateSizing, map[string]any{"skipped": fmt.Sprintf("the card carries pull request #%d, whose work exists", t.CarryPR)}), nil
	}
	if t.AuthorWriter && (t.Size == "medium" || t.Size == "large") {
		return gateEnd(t, GateSizing, map[string]any{"size": t.Size, "filed": t.Size, "reason": "its filer sized it " + t.Size, "plan": true}), nil
	}
	doc := r.cfg.Policy().Document
	lines := sizeLines(doc.Risk.LargeLines)
	p, err := prompts.Build("sizing", lines)
	if err != nil {
		return nil, err
	}
	v, by, err := labelAnswer[answers.SizeAnswer](ctx, r, t, doc.Limits.SupervisorTimeout, p, sizeChoices(lines), issueInput{Repository: t.Repository, Issue: t.Objective, Answers: info})
	var refusal *policy.Refusal
	var bad *badAnswerError
	var none *noChatModelError
	switch {
	case errors.As(err, &refusal):
		return gateEnd(t, GateSizing, map[string]any{"size": t.Size, "filed": t.Size, "plan": false,
			"reason": "the gateway refused the sizing (" + refusal.Decision + "): " + refusal.Reason}), nil
	case errors.As(err, &none):
		return gateEnd(t, GateSizing, map[string]any{"size": t.Size, "filed": t.Size, "plan": false, "reason": none.Error()}), nil
	case errors.As(err, &bad):
		repair := fileAnswerRepair(ctx, r.store, t, err, "each card runs at the size it was filed with")
		return gateEnd(t, GateSizing, map[string]any{"size": t.Size, "filed": t.Size, "plan": false, "reason": "the sizing's answer is no size: " + bad.Error() + "; " + repair}), nil
	case err != nil:
		return nil, err
	}
	detail := map[string]any{"size": v.Size, "filed": t.Size, "sized": v.Size, "reason": by.line(), "model": by.Model, "plan": v.Size != "small"}
	if by.P > 0 {
		detail["p"] = by.P
	}
	if v.Size != t.Size {
		p, _, err := r.store.ProjectByRepository(ctx, t.Repository)
		if err != nil {
			return nil, err
		}
		b, strong := doc.Budget, t.Rung == RungFrontier
		budget := t.BudgetEUR
		if asked := CardOf(t.Objective).BudgetEUR; asked == 0 && Cents(budget) == Cents(policy.CardBudget(b, p.Budget, t.Size, strong, 0)) {
			budget = policy.CardBudget(b, p.Budget, v.Size, strong, 0)
		}
		detail["held_cents"], detail["budget_eur"] = Cents(t.BudgetEUR), budget
	}
	return gateEnd(t, GateSizing, detail), nil
}

// sized completes the write of card taskID's sizing step, when the step
// carries one, and answers from the step. A budget that moved since the
// step read it stays.
func (r *Runner) sized(ctx context.Context, taskID string, step map[string]any) (SizeResult, error) {
	size, _ := step["size"].(string)
	if held, ok := step["held_cents"].(float64); ok {
		sized, _ := step["sized"].(string)
		budget, _ := step["budget_eur"].(float64)
		if err := r.store.SetTaskSizeBudget(ctx, taskID, sized, int64(held), budget); err != nil {
			return SizeResult{}, err
		}
	}
	if plan, _ := step["plan"].(bool); !plan {
		return SizeResult{Size: size}, nil
	}
	reason, _ := step["reason"].(string)
	if sized, _ := step["sized"].(string); sized != "" {
		reason = SizedLine(sized, reason)
	}
	return SizeResult{ToPlan: &PlanSwitch{Reason: reason}, Size: size}, nil
}

// SizedLine is the card's line of a sizing step that sized it size, whose
// reason is the part after the size: "sized medium, p 0.91".
func SizedLine(size, reason string) string { return "sized " + size + ", " + reason }
