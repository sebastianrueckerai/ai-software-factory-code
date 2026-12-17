package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// IsHoldable reports whether t may take a hold, as SetCardHold judges it
// but for its dependencies: a bound agent card queued, in waiting-deps or
// running. A queued card that was admitted and never ran is not, and a
// plan's own planning run takes none.
func IsHoldable(t kernel.Task) bool {
	if t.Kind != "agent" || plans.IsUnbound(t) {
		return false
	}
	switch t.Status {
	case "waiting-deps":
		return true
	case "queued":
		return t.AdmittedAt == nil && t.ResumedAt == nil || t.ResumedAt != nil && t.Track != policy.TrackPlan
	case "running":
		return t.Track != policy.TrackPlan
	}
	return false
}

// errHeld is SetAdmitted's refusal of a card a hold took after admit read
// it.
var errHeld = errors.New("the card is on hold")

// HoldView is where a card's hold stands, read with its release card:
// Line words it with the human's reason, and says so when the release card
// releases nothing: one that ended failed or closed, or one that became a
// plan (a direct card cut into one), whose done comes before its work
// lands. Released marks one that ended done or merged, whose hold the
// card's next admission or dependency check ends.
type HoldView struct {
	Line     string
	Released bool
	release  kernel.Task
}

// holdView reads where card t's hold stands; t holds one.
func holdView(ctx context.Context, store interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}, t kernel.Task) (HoldView, error) {
	h := t.Hold
	if h.Release == "" {
		return HoldView{Line: "on hold: " + h.Reason}, nil
	}
	rel, _, err := store.Task(ctx, h.Release)
	if err != nil {
		return HoldView{}, err
	}
	name, err := releaseName(ctx, store, rel)
	if err != nil {
		return HoldView{}, err
	}
	v := HoldView{Line: fmt.Sprintf("on hold until %s is merged or done: %s", name, h.Reason), release: rel}
	switch {
	case rel.Track == policy.TrackPlan:
		v.Line = fmt.Sprintf("on hold: its release card %s became a plan, which is done once it files its cards, before their work lands, so a human releases the hold or holds the card on the plan's last card: %s",
			name, h.Reason)
	case rel.Status == "done" || rel.Status == "merged":
		v.Released = true
	case rel.Status == "failed" || rel.Status == "closed":
		fit := "releases the hold or holds the card on another card"
		if rel.Status == "failed" {
			fit = fmt.Sprintf("retries #%d, whose retry takes the hold over, releases the hold or holds the card on another card", rel.IssueNumber)
		}
		v.Line = fmt.Sprintf("on hold: its release card %s ended %s and releases nothing, so a human %s: %s", name, rel.Status, fit, h.Reason)
	}
	return v, nil
}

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
			IdentityKey: metrics.IdentityKey(kernel.EventCardHoldStranded, h.ID, h.Hold.At.UTC().Format(time.RFC3339Nano), rel.ID, final)})
	}
}

// releaseName is how a hold names its release card rel: its issue, and its
// plan's when it is a plan's card.
func releaseName(ctx context.Context, store interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}, rel kernel.Task) (string, error) {
	name := fmt.Sprintf("#%d", rel.IssueNumber)
	if rel.Parent == "" {
		return name, nil
	}
	p, ok, err := store.Task(ctx, rel.Parent)
	if err != nil {
		return "", err
	}
	if ok && p.Track == policy.TrackPlan {
		name += fmt.Sprintf(" (plan #%d)", p.IssueNumber)
	}
	return name, nil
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
	return fmt.Sprintf("card %s is %s", ShownName(t), v.Line), nil
}

// The readers of the hold facts and of the card's timeline, as
// CaseFacts.Partial names them.
const (
	partialHold     = "hold"
	partialPlanHold = "plan hold"
	partialTimeline = "timeline"
	partialFreeze   = "freeze"
)

// holdStops are the answers that would start or close the card itself.
var holdStops = []string{ActResume, ActContinue, ActHandover, ActSuccessor, ActClose}

// holdRefusal is why rung, below the human, may not answer f with action
// and its args: only a human releases a held card, starts it or closes it, so
// no rung takes a resume, continue, handover, successor or close of it, a
// replan of it, which sends its work back to the planner to be filed
// again, nor a restart of its plan while a card of it is held, which
// closes the plan and files its work anew. A replan of a failed
// dependency's work leaves the card held. A hold that could not be read
// refuses as one. "" when rung may.
func holdRefusal(f CaseFacts, rung int, action string, args map[string]any) string {
	if rung >= 3 {
		return ""
	}
	var held, partial, on string
	switch {
	case action == ActRestartPlan:
		held, partial, on = f.PlanHold, partialPlanHold, "its plan"
	case slices.Contains(holdStops, action), action == ActReplan && argString(args, "task_id") == "":
		held, partial, on = f.Hold, partialHold, "it"
	default:
		return ""
	}
	if slices.Contains(f.Partial, partial) {
		what := "the card's hold"
		if partial == partialPlanHold {
			what = "the holds of its plan's cards"
		}
		return fmt.Sprintf("%s could not be read, so %s takes no `%s` on %s: try again in a minute, or hand it up to the human", what, casekinds.Who(rung), action, on)
	}
	if held == "" {
		return ""
	}
	return fmt.Sprintf("%s. Only a human releases a held card, starts it or closes it, so %s takes no `%s` on %s: %s", held, casekinds.Who(rung), action, on, holdFit(f, rung))
}

// holdFit is what fits rung on f instead of an answer a hold refuses: the
// note and the settle where the table offers them, and the hand-up; on no
// case, an ask of the human.
func holdFit(f CaseFacts, rung int) string {
	if f.Kind == "" {
		return "ask the human instead"
	}
	var fits []string
	for _, fit := range []struct{ action, words string }{{ActNote, "note the ask"}, {ActSettle, "settle it"}} {
		if a, _ := ActionByName(fit.action); a.offerRefusal(f, rung) == "" {
			fits = append(fits, fit.words)
		}
	}
	fits = append(fits, "hand it up to the human")
	if len(fits) == 1 {
		return fits[0]
	}
	return strings.Join(fits[:len(fits)-1], ", ") + " or " + fits[len(fits)-1]
}

// cardHoldWait is the line of card t's hold, which keeps it from
// starting; "" when it holds none, or when its release card ended done or
// merged: that hold ends here, recorded as the release card's. A hold
// that changed since t was read keeps the card this time.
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
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"release": v.release.IssueNumber, "status": v.release.Status}}); err != nil {
		log.Printf("task %s: the end of its hold: %s", t.ID, MaskedErr(err))
	}
	return "", nil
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
	ctx = context.WithoutCancel(ctx)
	ask, cancel := context.WithTimeout(ctx, HoldAskWait)
	defer cancel()
	switch err := r.EscalateSession(ask, id, holdAsk(h)); {
	case err == nil:
		return HoldResult{Held: true, Stopped: true}, nil
	case !errors.Is(err, sessionfacts.ErrNoLiveSession) && !errors.Is(err, context.DeadlineExceeded):
		return HoldResult{Held: true}, err
	}
	if r.cfg.Workflows != nil {
		if err := r.cfg.Workflows.Signal(ctx, id, stepnames.SignalHeld, TaskSignal{Author: by}); err != nil {
			log.Printf("task %s: signal %s after its hold: %s", id, stepnames.SignalHeld, MaskedErr(err))
		}
	}
	return HoldResult{Held: true}, nil
}

// holdAsk is the ask that stops the live session of a card held by h.
func holdAsk(h kernel.CardHold) AgentAsk {
	return AgentAsk{Kind: AskHold, Reason: "held by " + h.By + ": " + h.Reason}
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
		if err := r.cfg.Workflows.Signal(ctx, id, plans.SignalDepEnded, TaskSignal{}); err != nil {
			log.Printf("task %s: signal %s after its hold: %s", id, plans.SignalDepEnded, MaskedErr(err))
		}
		return true, nil
	}
	pullQueued(ctx, r.store, r.cfg.Workflows, t.Repository)
	return true, nil
}

// heldFindings refuses revision next of the plan st judges when it drops
// the key of a card a human holds, whoever asked for the replan: the
// revision's restart would close the card, and only a human closes a held
// card, on the opened card. A kept key keeps the card, started or not, held,
// and gives it the revision's entry for that key. Once the human closed it,
// replanFindings asks for its key to be left out.
func (r *ladder) heldFindings(ctx context.Context, st replanState, next plans.Plan) ([]string, error) {
	var found []string
	for _, k := range st.old {
		if !k.Held() || k.PlanKey == "" || slices.ContainsFunc(next.Cards, func(c plans.PlanCard) bool { return c.Key == k.PlanKey }) {
			continue
		}
		v, err := holdView(ctx, r.store, k)
		if err != nil {
			return nil, err
		}
		found = append(found, fmt.Sprintf("card %s (#%d) is %s. Only a human closes a held card, so keep its key: the card takes the entry this revision gives that key. "+
			"If the plan no longer needs the card, keep its key and ask in a question of this revision that the human close it or press “Release the hold” on the opened card",
			k.PlanKey, k.IssueNumber, v.Line))
	}
	return found, nil
}
