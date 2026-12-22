package factoryd

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// stepToPlan is the timeline step of a card's switch to the plan track;
// its work_so_far is the planner's input block (planRecord).
const stepToPlan = "to_plan"

// workSoFarHead opens the block of the planner's record that carries a
// switched card's work_so_far (planRecord).
const workSoFarHead = "work so far on this card, which ran as a direct card before it came to you:\n"

// switchableStatuses are the statuses a direct card may turn plan-track in.
var switchableStatuses = []string{"queued", "waiting-deps", "running"}

// BecomePlan turns direct card taskID plan-track. The row moves first, to
// the plan track with the plan class and without its pull request, and
// nothing is written before it: a refusal leaves the card as it was. Then
// each attempt that finds the card plan-track completes what is missing:
// the to_plan step with the planner's block, the session counters at zero
// (the plan loop has caps of its own), the open pull request closed with
// its branch kept, its merge approvals denied, the card out of the merge
// queue and its image park, money for the planner's session, the issue
// labelled plan in place of agent. Its only caller is the direct
// lifecycle, so a card found plan-track is one an earlier attempt moved.
func (r *planning) BecomePlan(ctx context.Context, taskID string, sw plans.PlanSwitch) (plans.PlanSwitchResult, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return plans.PlanSwitchResult{}, err
	}
	var work string
	var pr int64 // the pull request the switch took off the row
	if t.Track != policy.TrackPlan {
		p, _, err := r.store.ProjectByRepository(ctx, t.Repository)
		if err != nil {
			return plans.PlanSwitchResult{}, err
		}
		class, planTrack := plans.TrackClass(p, policy.TrackPlan)
		var plan kernel.Task
		if kernel.IsPlanCard(t) {
			if plan, _, err = r.Task(ctx, t.Parent); err != nil {
				return plans.PlanSwitchResult{}, err
			}
		}
		if why := planRefusal(t, plan.IssueNumber, planTrack); why != "" {
			return plans.PlanSwitchResult{Refused: why}, nil
		}
		if _, audit, err := auditOf(ctx, r.store, t); err != nil {
			return plans.PlanSwitchResult{}, err
		} else if audit {
			root, _, err := r.Task(ctx, t.Parent)
			if err != nil {
				return plans.PlanSwitchResult{}, err
			}
			return plans.PlanSwitchResult{Refused: fmt.Sprintf("Card #%d switches the structure rules of the plan %q on again as the architect's audit says, so its work stays on the direct track: finish it, or close it.",
				t.IssueNumber, planName(root))}, nil
		}
		if work, err = r.workSoFar(ctx, taskID, sw); err != nil {
			return plans.PlanSwitchResult{}, err
		}
		switched, err := r.store.SwitchToPlan(ctx, taskID, []string{class})
		if err != nil {
			return plans.PlanSwitchResult{}, err
		}
		if !switched {
			if t, _, err = r.Task(ctx, taskID); err != nil {
				return plans.PlanSwitchResult{}, err
			}
			if t.Track != policy.TrackPlan {
				return plans.PlanSwitchResult{Refused: cmp.Or(planRefusal(t, plan.IssueNumber, planTrack), statusRefusal(t))}, nil
			}
		} else {
			pr = t.PRNumber
		}
	}
	tl, err := r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return plans.PlanSwitchResult{}, fmt.Errorf("the timeline of %s: %w", taskID, err)
	}
	if alerts.LastStep(tl, stepToPlan) == nil {
		if work == "" {
			if work, err = r.workSoFar(ctx, taskID, sw); err != nil {
				return plans.PlanSwitchResult{}, err
			}
		}
		// the session counters go to zero below: the step keeps where a
		// cut cut the card
		detail := map[string]any{"reason": sw.Reason, "work_so_far": work, "session": t.Usage.Attempts, "spent": t.SpentEUR}
		if pr != 0 {
			detail["pr"] = pr
		}
		if _, err := r.timeline.AppendOnce(ctx, taskID, stepToPlan, detail); err != nil {
			return plans.PlanSwitchResult{}, fmt.Errorf("record %s: %w", stepToPlan, err)
		}
	}
	if err := r.store.ResetTaskUsage(ctx, taskID); err != nil {
		return plans.PlanSwitchResult{}, err
	}
	note := fmt.Sprintf("Card #%d went back to the planner. Its branch stays.", t.IssueNumber)
	if err := cleanup(taskID, "close its pull request", r.closeTaskPullRequest(ctx, repo, t, note)); err != nil {
		return plans.PlanSwitchResult{}, err
	}
	if err := r.store.ResolveApprovals(ctx, taskID, kernel.ApprovalMerge, "denied", kernel.FactoryDecider, note); err != nil {
		return plans.PlanSwitchResult{}, err
	}
	if _, err := r.leaveQueue(ctx, taskID, activityio.ToPlanner); err != nil {
		return plans.PlanSwitchResult{}, err
	}
	if p, ok, err := r.store.ImagePark(ctx, taskID); err != nil {
		return plans.PlanSwitchResult{}, err
	} else if ok && p.ToolTask != "" {
		if err := cleanup(taskID, "leave its image park", r.LeaveImagePark(ctx, taskID, p.ToolTask)); err != nil {
			return plans.PlanSwitchResult{}, err
		}
	}
	if err := r.fundPlanner(ctx, t.ID); err != nil {
		return plans.PlanSwitchResult{}, err
	}
	if t.IssueNumber != 0 {
		if err := r.relabelPlan(ctx, repo, t); err != nil {
			return plans.PlanSwitchResult{}, err
		}
	}
	return plans.PlanSwitchResult{Switched: true}, nil
}

// SupersedeApproval supersedes card taskID's pending merge approval with
// reason: a replan of the card in review supersedes it, refused or not.
func (r *planning) SupersedeApproval(ctx context.Context, taskID, reason string) error {
	return r.store.ResolveApprovals(ctx, taskID, kernel.ApprovalMerge, kernel.RequestSuperseded, kernel.FactoryDecider, reason)
}

// relabelPlan labels card t's issue plan in place of agent. The label only
// mirrors the row, so Forgejo's refusal is logged and other errors retry.
func (r *planning) relabelPlan(ctx context.Context, repo kernel.Repo, t kernel.Task) error {
	labels, err := r.forgejo.IssueLabels(ctx, repo.Owner, repo.Name, t.IssueNumber)
	if err != nil {
		return cleanup(t.ID, "read the issue's labels", err)
	}
	if slices.Contains(labels, LabelAgent) || !slices.Contains(labels, LabelPlan) {
		next := []string{LabelPlan}
		for _, l := range labels {
			if l != LabelAgent && l != LabelPlan {
				next = append(next, l)
			}
		}
		if err := r.forgejo.ReplaceIssueLabels(ctx, repo.Owner, repo.Name, t.IssueNumber, next); err != nil {
			return cleanup(t.ID, "relabel the issue plan", err)
		}
	}
	return nil
}

// workSoFar is the planner's input block of card taskID: the head of its
// branch past the base, the caller's text and the reason for the switch.
func (r *planning) workSoFar(ctx context.Context, taskID string, sw plans.PlanSwitch) (string, error) {
	head, err := r.WorkHead(ctx, taskID)
	if err != nil {
		return "", err
	}
	work := "No commit past the base.\n"
	if head != "" {
		work = "Branch head: " + head + "\n"
	}
	return work + sw.Work + "\nReason for the switch: " + sw.Reason, nil
}

// planRefusal is why card t may not turn plan-track, "" when it may; plan
// is the issue of the plan whose card a successor carries on, planTrack
// whether its project's process has a plan track.
func planRefusal(t kernel.Task, plan int64, planTrack bool) string {
	card := fmt.Sprintf("Card #%d", t.IssueNumber)
	switch {
	case t.Kind != "agent":
		return personCardRefusal(t)
	case t.Source == kernel.SourcePlan:
		return card + " belongs to a plan" + cannotPlan + "revise the plan instead."
	case kernel.IsPlanCard(t):
		return fmt.Sprintf("%s carries plan #%d's card %s: its work goes back to plan #%d's planner: replan plan #%d.", card, plan, t.PlanKey, plan, plan)
	case plans.IsUnbound(t):
		return unboundRefusal(t)
	case t.MergeCommit != "":
		return mergedRefusal(t)
	case !slices.Contains(switchableStatuses, t.Status):
		return statusRefusal(t)
	case !planTrack:
		return noPlanTrackRefusal(t)
	}
	return ""
}

const cannotPlan = ", so its work cannot go back to the planner: "

// The refusals planRefusal and Replan share.
func personCardRefusal(t kernel.Task) string {
	return fmt.Sprintf("Card #%d is a person's card%sfile the work as an issue labelled plan.", t.IssueNumber, cannotPlan)
}

func unboundRefusal(t kernel.Task) string {
	return fmt.Sprintf("Card #%d is a %s card%slet it finish or close it.", t.IssueNumber, t.Source, cannotPlan)
}

func mergedRefusal(t kernel.Task) string {
	return fmt.Sprintf("Card #%d merged, so its work is on main: file a new card for what is still missing.", t.IssueNumber)
}

func noPlanTrackRefusal(t kernel.Task) string {
	return fmt.Sprintf("Card #%d's project follows no process with a plan track%ssplit the work into smaller cards.", t.IssueNumber, cannotPlan)
}

// statusRefusal refuses card t, whose status allows no switch.
func statusRefusal(t kernel.Task) string {
	return fmt.Sprintf("Card #%d is %s%sswitch it while it is queued, waiting on its dependencies or running.", t.IssueNumber, t.Status, cannotPlan)
}
