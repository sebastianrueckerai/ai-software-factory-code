package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// strandedHolds records on each card a hold keeps until release card rel,
// which ended final (failed or closed) and so releases nothing, the row the
// Poker tells the human (EventCardHoldStranded): once per hold and end, by
// its identity.
func strandedHolds(ctx context.Context, tl *Timeline, store Store, rel kernel.Task, final string) {
	held, err := store.HeldOn(ctx, rel.ID)
	if err != nil {
		log.Printf("task %s: the holds it releases: %s", rel.ID, MaskedErr(err))
		return
	}
	if len(held) == 0 {
		return
	}
	name, err := releaseName(ctx, store, rel)
	if err != nil {
		log.Printf("task %s: its plan: %s", rel.ID, MaskedErr(err))
		return
	}
	for _, h := range held {
		tl.RecordFact(ctx, kernel.Event{Repository: h.Repository, TaskID: h.ID, IssueNumber: h.IssueNumber, Kind: kernel.EventCardHoldStranded,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"release_task": rel.ID, "release": name, "release_issue": rel.IssueNumber, "status": final},
			IdentityKey: kernel.IdentityKey(kernel.EventCardHoldStranded, h.ID, h.Hold.At.UTC().Format(time.RFC3339Nano), rel.ID, final)})
	}
}

// holdFact is card t's hold as a case fact (CaseFacts.Hold), "" when no
// hold holds it.
func (r *ladder) holdFact(ctx context.Context, t kernel.Task) (string, error) {
	if !t.Held() {
		return "", nil
	}
	v, err := holdView(ctx, r.store, t)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("card %s is %s", cases.ShownName(t), v.Line), nil
}

// cardHoldWait is the line of card t's hold, which keeps it from
// starting; "" when it holds none, or when its release card ended done or
// merged: that hold ends here, recorded as the release card's, and the
// factory's own may take its place (EndCardHold). A hold that changed since t
// was read keeps the card this time.
func cardHoldWait(ctx context.Context, store Store, t kernel.Task) (string, error) {
	if !t.Held() {
		return "", nil
	}
	v, err := holdView(ctx, store, t)
	if err != nil || !v.Released {
		return v.Line, err
	}
	ended, err := store.EndCardHold(ctx, t.ID, t.Hold.Release)
	if err != nil || !ended {
		return v.Line, err
	}
	if _, err := store.Record(ctx, kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: kernel.EventCardHoldEnded,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"release": v.Release.IssueNumber, "status": v.Release.Status}}); err != nil {
		log.Printf("task %s: the end of its hold: %s", t.ID, MaskedErr(err))
	}
	return freshHoldWait(ctx, store, t.ID)
}

// freshHoldWait is cardHoldWait of card id as it stands now: a repair of main may
// have held it since its caller read it.
func freshHoldWait(ctx context.Context, store Store, id string) (string, error) {
	t, ok, err := store.Task(ctx, id)
	if err != nil || !ok {
		return "", err
	}
	return cardHoldWait(ctx, store, t)
}

// HoldResult is a press of "Put on hold": Held, the card took the hold;
// Stopped, its live session took the ask to stop.
type HoldResult struct{ Held, Stopped bool }

// HoldAskWait bounds how long a press waits for the live session to take
// its ask: a session reads none while it pushes.
const HoldAskWait = 10 * time.Minute

// HoldCard puts card id on hold for by, a human, for reason, until a
// human releases it or release ("" for none) ends done or merged. A
// running card's live session is asked to stop, for up to HoldAskWait
// however the press's own request ends; one between sessions, or one that
// took no ask by then, is signalled (SignalHeld), so a wait that holds its
// slot ends. Held false: the card is in no state to take a hold.
func (r *ladder) HoldCard(ctx context.Context, id, release, reason, by string) (HoldResult, error) {
	t, ok, err := r.store.Task(ctx, id)
	if err != nil || !ok {
		return HoldResult{}, err
	}
	h := kernel.CardHold{Reason: reason, Release: release, By: by, At: time.Now()}
	if held, err := r.store.SetCardHold(ctx, id, h); err != nil || !held {
		return HoldResult{}, err
	}
	if t.Status != "running" {
		return HoldResult{Held: true}, nil
	}
	ctx = metrics.Detached(ctx)
	ask, cancel := context.WithTimeout(ctx, HoldAskWait)
	defer cancel()
	switch err := r.EscalateSession(ask, id, holdAsk(h)); {
	case err == nil:
		return HoldResult{Held: true, Stopped: true}, nil
	case !errors.Is(err, sessionfacts.ErrNoLiveSession) && !errors.Is(err, context.DeadlineExceeded):
		return HoldResult{Held: true}, err
	}
	if r.cfg.Workflows != nil {
		if err := r.cfg.Workflows.Signal(ctx, id, stepnames.SignalHeld, activityio.TaskSignal{Author: by}); err != nil {
			log.Printf("task %s: signal %s after its hold: %s", id, stepnames.SignalHeld, MaskedErr(err))
		}
	}
	return HoldResult{Held: true}, nil
}

// holdAsk is the ask that stops the live session of a card held by h.
func holdAsk(h kernel.CardHold) cases.AgentAsk {
	return cases.AgentAsk{Kind: cases.AskHold, Reason: "held by " + h.By + ": " + h.Reason}
}

// ReleaseCardHold ends card id's hold for a human and wakes the card: a
// queued one through the work bound's pull, one in waiting-deps by
// dep_ended. False: it holds none.
func (r *ladder) ReleaseCardHold(ctx context.Context, id string) (bool, error) {
	t, ok, err := r.store.Task(ctx, id)
	if err != nil || !ok {
		return false, err
	}
	ended, err := r.store.EndCardHold(ctx, id, "")
	if err != nil || !ended || r.cfg.Workflows == nil {
		return ended, err
	}
	if t.Status == "waiting-deps" {
		if err := r.cfg.Workflows.Signal(ctx, id, plans.SignalDepEnded, activityio.TaskSignal{}); err != nil {
			log.Printf("task %s: signal %s after its hold: %s", id, plans.SignalDepEnded, MaskedErr(err))
		}
		return true, nil
	}
	PullQueued(ctx, r.store, r.cfg.Workflows)
	return true, nil
}
