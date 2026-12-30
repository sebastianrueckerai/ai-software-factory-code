package factoryd

import (
	"context"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// resumesIntoSlot reports whether card t is parked, holding no slot, so
// that a session start must pass the work bound: waiting on a person, a
// cap, an image or a dependency, in the approval gate, back from a wait on
// a case a rung held, or already waiting queued to resume (resumed_at).
func resumesIntoSlot(t kernel.Task) bool {
	if t.Kind != "agent" || plans.IsUnbound(t) || firstForRoom(t) {
		return false
	}
	if t.ResumedAt != nil {
		return true
	}
	switch t.Status {
	case "waiting-human", "waiting-poster", "waiting-image", "waiting-deps":
		return true
	case "in-review":
		return t.Gate == gateresults.GateApproval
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
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.ResumeSlot{}, err
	}
	line, err := cardHoldWait(ctx, r.store, t)
	if err != nil {
		return activityio.ResumeSlot{}, err
	}
	held := line != ""
	if !held {
		if line, err = mainRunWait(ctx, r.store, t); err != nil {
			return activityio.ResumeSlot{}, err
		}
	}
	if line != "" {
		parked, err := r.parkHeld(ctx, t, line, !held, since)
		if err != nil || parked {
			return activityio.ResumeSlot{}, err
		}
		// a human released the card between the hold's read and the park:
		// it goes on as a card that holds none
		if t, _, err = r.Task(ctx, taskID); err != nil {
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

// parkHeld parks card t queued under line, its hold's or, factory set, the
// factory's own wait for main's run (mainRunWait); false when the card was in no
// state to park. A card that held a slot gives it up: the
// queue is pulled. A card that moved to queued has its issue mirrored. A
// re-check of a parked card wakes no one, or each wake would send it back
// here.
func (r *flow) parkHeld(ctx context.Context, t kernel.Task, line string, factory bool, since time.Time) (bool, error) {
	parked, err := r.store.SetResumeWait(ctx, t.ID, line, factory, since)
	if err != nil || !parked {
		return parked, err
	}
	if HoldsSlot(t) || t.Status == "running" {
		PullQueued(ctx, r.store, r.cfg.Workflows)
	}
	if t.Status != "queued" {
		forge.MirrorTaskState(ctx, r.forgejo, t, "queued")
	}
	return true, nil
}

func (r *flow) admitResume(ctx context.Context, t kernel.Task, since time.Time) (activityio.ResumeSlot, error) {
	room := readPlaces(ctx, r.Placer)
	admitMu.Lock()
	defer admitMu.Unlock()
	why, err := startWait(ctx, r.store, r.Placer, t)
	ahead, factory := 0, true
	if err == nil && why == "" {
		why, factory, ahead, err = slotWait(ctx, r.store, r.cfg.Policy().Tree, room, t, true)
	}
	if err != nil {
		return activityio.ResumeSlot{}, err
	}
	if why == "" {
		if err := r.store.MarkStarted(ctx, t.ID); err != nil {
			return activityio.ResumeSlot{}, err
		}
		if room != nil {
			r.Placer.promiseAdmitted(ctx, t)
		}
		return activityio.ResumeSlot{Granted: true}, nil
	}
	if _, err := r.store.SetResumeWait(ctx, t.ID, why, factory, since); err != nil {
		return activityio.ResumeSlot{}, err
	}
	return activityio.ResumeSlot{Ahead: ahead}, nil
}
