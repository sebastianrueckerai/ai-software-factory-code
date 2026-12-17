package factoryd

import (
	"context"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"go.temporal.io/sdk/workflow"
)

const (
	// ResumedWaitReason starts the reason of a resumed card the work bound
	// holds back, "resumed: work bound N of M live, K ahead", so the
	// monitor's queued_over_bound names a resumed wait as such.
	ResumedWaitReason = "resumed: work bound "
)

// resumesIntoSlot reports whether card t is parked, holding no slot, so
// that a session start must pass the work bound: waiting on a person, a
// cap, an image or a dependency, in the approval gate, or already waiting
// queued to resume.
func resumesIntoSlot(t kernel.Task) bool {
	if t.Kind != "agent" || plans.IsUnbound(t) {
		return false
	}
	switch t.Status {
	case "waiting-human", "waiting-poster", "waiting-image", "waiting-deps":
		return true
	case "in-review":
		return t.Gate == gateresults.GateApproval
	case "queued":
		return t.ResumedAt != nil
	}
	return false
}

// AdmitResume starts card taskID's session slot: a card holding one, or
// out of the bound's reach, passes. A parked card runs while its project's
// project and the nodes have room and no resumed card is ahead of it; else it waits queued, holding no slot, and a freed slot
// wakes it (SignalSlotFree). since is when the wait it resumes from ended,
// the order the queue keeps. Granting moves the card to running inside the
// lock that counts, so two grants never take one slot; the approvals and the
// issue's label follow outside it, in the workflow's SetState.
func (r *flow) AdmitResume(ctx context.Context, taskID string, since time.Time) (activityio.ResumeSlot, error) {
	t, _, err := r.task(ctx, taskID)
	if err != nil {
		return activityio.ResumeSlot{}, err
	}
	line, err := cardHoldWait(ctx, r.store, t)
	if err != nil {
		return activityio.ResumeSlot{}, err
	}
	if line != "" {
		parked, err := r.parkHeld(ctx, t, line, since)
		if err != nil || parked {
			return activityio.ResumeSlot{}, err
		}
		// a human released the card between the hold's read and the park:
		// it goes on as a card that holds none
		if t, _, err = r.task(ctx, taskID); err != nil {
			return activityio.ResumeSlot{}, err
		}
	}
	if !resumesIntoSlot(t) {
		r.rooms.markResumed(taskID)
		return activityio.ResumeSlot{Granted: true}, nil
	}
	slot, err := r.admitResume(ctx, t, since)
	if err != nil {
		return activityio.ResumeSlot{}, err
	}
	if slot.Granted {
		r.rooms.markResumed(taskID)
		wakeResumed(ctx, r.store, r.cfg.Workflows, t.Repository)
	} else if t.ResumedAt == nil {
		forge.MirrorTaskState(ctx, r.forgejo, t, "queued")
	}
	return slot, nil
}

// parkHeld parks held card t queued under its hold's line; false when the
// card was in no state to park. A card that held a slot gives it up: the
// queue is pulled. A card that moved to queued has its issue mirrored. A
// re-check of a parked card wakes no one, or each wake would send it back
// here.
func (r *flow) parkHeld(ctx context.Context, t kernel.Task, line string, since time.Time) (bool, error) {
	parked, err := r.store.SetResumeWait(ctx, t.ID, line, since)
	if err != nil || !parked {
		return parked, err
	}
	if HoldsSlot(t) || t.Status == "running" {
		pullQueued(ctx, r.store, r.cfg.Workflows, t.Repository)
	}
	if t.Status != "queued" {
		forge.MirrorTaskState(ctx, r.forgejo, t, "queued")
	}
	return true, nil
}

func (r *flow) admitResume(ctx context.Context, t kernel.Task, since time.Time) (activityio.ResumeSlot, error) {
	room := readPlaces(ctx, r.Places)
	admitMu.Lock()
	defer admitMu.Unlock()
	why, ahead, err := slotWait(ctx, r.store, r.cfg.Policy().Tree, room, t, true)
	if err != nil {
		return activityio.ResumeSlot{}, err
	}
	if why == "" {
		return activityio.ResumeSlot{Granted: true}, r.store.MarkStarted(ctx, t.ID)
	}
	if _, err := r.store.SetResumeWait(ctx, t.ID, why, since); err != nil {
		return activityio.ResumeSlot{}, err
	}
	return activityio.ResumeSlot{Ahead: ahead}, nil
}

// awaitSlot is the work bound's wait before a resumed card's session:
// AdmitResume until it grants, between asks the wait for a freed slot or a
// terminal signal. final is set when that signal decided the card.
func (t *taskRun) awaitSlot() (final, why string) {
	since := t.waitEnded
	if since.IsZero() {
		since = workflow.Now(t.ctx)
	}
	t.waitEnded = time.Time{}
	for {
		var s activityio.ResumeSlot
		if err := workflow.ExecuteActivity(t.short, stepnames.ActivityAdmitResume, t.taskID, since).Get(t.ctx, &s); err != nil {
			return "failed", "admit the resumed session: " + activityio.ErrMessage(err)
		}
		// a press's hold is in the store, which AdmitResume or the next
		// session's registration reads: no later wait takes the press
		t.dropHolds()
		if s.Granted {
			return "", ""
		}
		sel := workflow.NewSelector(t.ctx)
		for _, n := range []string{stepnames.SignalSlotFree, stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed} {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		sel.Select(t.ctx)
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalSlotFree).ReceiveAsync(nil) {
		}
		if final, why, ok := t.decided(); ok {
			return final, why
		}
	}
}
