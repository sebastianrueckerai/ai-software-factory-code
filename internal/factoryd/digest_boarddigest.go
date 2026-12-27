package factoryd

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// BoardDigest builds repository's board digest at the runner's clock: one
// CardDigest per live card out of the queue, for its flags, and the reason
// admit stored for each queued card.
func (r *digest) BoardDigest(ctx context.Context, repository string) (cardfaces.BoardDigest, error) {
	now, v := time.Now(), r.cfg.Policy()
	live, err := r.store.BoardTasks(ctx, repository)
	if err != nil {
		return cardfaces.BoardDigest{}, err
	}
	slices.SortFunc(live, func(a, b cardfaces.BoardTask) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.IssueNumber, b.IssueNumber), strings.Compare(a.ID, b.ID))
	})
	held, err := r.store.CountAdmitted(ctx, repository)
	if err != nil {
		return cardfaces.BoardDigest{}, err
	}
	b := cardfaces.BoardDigest{At: now, Slots: cardfaces.BoardDigestSlots{Held: held, Bound: v.WorkInProgressOf(repository)}}
	for _, t := range live {
		if !waitsForSlot(t.Task) {
			card, err := r.boardCard(ctx, t.ID, now)
			if err != nil {
				card = cardfaces.BoardDigestCard{Issue: int(t.IssueNumber), Status: t.Status, Gate: t.Gate, Unreadable: err.Error()}
			}
			if (t.Status == "queued" || t.Status == "in-review") && strings.HasPrefix(t.QueueReason, sessionfacts.NodeWaitReason) {
				card.Wait = t.QueueReason
			}
			b.Cards = append(b.Cards, card)
			continue
		}
		q := cardfaces.BoardDigestQueued{Issue: int(t.IssueNumber), TaskID: t.ID, Reason: t.QueueReason}
		switch {
		case t.HoldView.Line != "":
			q.Reason, q.Age = t.HoldView.Line, max(now.Sub(t.Hold.At), 0)
		case t.QueueSince != nil:
			q.Age = max(now.Sub(*t.QueueSince), 0)
		case t.IssueNumber == 0:
			q.Reason = kernel.QueueNoIssue
		default:
			q.Reason = "next"
		}
		b.Queue = append(b.Queue, q)
	}
	b.Nodes, b.NodesUnread = r.Placer.boardNodes(ctx)
	if b.Plans, err = r.boardPlans(ctx, repository); err != nil {
		return cardfaces.BoardDigest{}, err
	}
	e, err := r.store.Enforced(ctx, now)
	if err != nil {
		return cardfaces.BoardDigest{}, err
	}
	month, day := v.Document.Budget.MonthEUR, v.Document.Budget.DayEUR
	b.Caps = []cardfaces.BoardDigestCap{{Name: "month", SpentEUR: e.Month, CapEUR: month, Hit: policy.CapHit(e.Month, month, e.MonthHit), Reset: e.MonthReset},
		{Name: "day", SpentEUR: e.Day, CapEUR: day, Hit: policy.CapHit(e.Day, day, e.DayHit), Reset: e.DayReset}}
	if _, cap := v.ProjectCap(repository); !math.IsInf(cap, 1) {
		spent, err := r.store.ProjectMonthSpend(ctx, repository, now)
		if err != nil {
			return cardfaces.BoardDigest{}, err
		}
		b.Caps = append(b.Caps, cardfaces.BoardDigestCap{Name: "project", SpentEUR: spent.EUR, CapEUR: cap, Hit: policy.CapHit(spent.EUR, cap, spent.Hit), Reset: spent.Reset})
	}
	return b, nil
}

// boardCard is live card taskID's line, its age the time from its
// status's since to now.
func (r *digest) boardCard(ctx context.Context, taskID string, now time.Time) (cardfaces.BoardDigestCard, error) {
	d, err := r.CardDigest(ctx, taskID)
	if err != nil {
		return cardfaces.BoardDigestCard{}, err
	}
	return cardfaces.BoardDigestCard{Issue: d.Head.Issue, Status: d.Head.Status, Gate: d.Head.Gate, Age: max(now.Sub(d.Head.StatusSince), 0),
		SlotHeld: d.Head.SlotHeld, Flags: d.Flags, Blind: d.Head.Blind, Criteria: d.Head.Criteria}, nil
}

// boardPlans are repository's open plans, each with its keys' cards
// (PlanWaits) counted by status and its proofs by its newest revision, or
// unreadable when that revision does not decode. A store read that fails
// is the error.
func (r *digest) boardPlans(ctx context.Context, repository string) ([]cardfaces.BoardDigestPlan, error) {
	plans, err := r.store.OpenPlans(ctx, repository)
	if err != nil {
		return nil, err
	}
	out := make([]cardfaces.BoardDigestPlan, len(plans))
	for i, p := range plans {
		cards, err := PlanWaits(ctx, r.store, p.ID)
		if err != nil {
			return nil, err
		}
		out[i] = cardfaces.BoardDigestPlan{Issue: int(p.IssueNumber), Name: p.PlanName, Children: map[string]int{}}
		s, err := r.planProofState(ctx, p.ID)
		if errors.Is(err, errUnreadableRevision) {
			out[i].Unreadable = true
			continue
		}
		if err != nil {
			return nil, err
		}
		out[i].ProofsStored, out[i].ProofsWanted = s.stored, s.wanted
		for _, c := range cards {
			out[i].Children[c.Status]++
		}
		helpers, err := r.store.TasksByParent(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, h := range helpers {
			if h.Source == kernel.SourceProver && !kernel.Final(h.Status) {
				out[i].Prover = carddigest.StatusText(h.Status, h.Gate)
			}
		}
	}
	return out, nil
}
