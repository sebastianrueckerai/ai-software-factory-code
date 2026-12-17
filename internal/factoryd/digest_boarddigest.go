package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// BoardDigest is a project's board as a few lines at At: its live cards
// with their flags, the queue with what holds each card, the work slots,
// the open plans by their cards' statuses, and the caps.
type BoardDigest struct {
	At    time.Time
	Cards []BoardDigestCard   // live cards: not done, failed or closed, and not in the queue
	Queue []BoardDigestQueued // queued cards no slot took yet, in filing order
	Slots BoardDigestSlots
	Plans []BoardDigestPlan
	Caps  []BoardDigestCap
}

// BoardDigestCard is a live card: its status and gate, the time since its
// newest status event, whether it holds a work slot, and its digest's
// flags. Blind and Criteria count its plan's criteria a blind gate row
// met, of all the plan's, for an integration card. Unreadable is why its
// digest could not be read, "" when it could.
type BoardDigestCard struct {
	Issue           int
	Status, Gate    string
	Age             time.Duration
	SlotHeld        bool
	Flags           []carddigest.DigestFlag
	Unreadable      string
	Blind, Criteria int
}

// BoardDigestQueued is a queued card, by issue and task id (the one name
// a card without an issue has), and what holds it: a human's hold, its
// line and the time since it was put, else the reason admit last refused
// it ("waits on #N", "project month cap", "work bound H of B" with H the
// slots held then) and Age, the time since the first refusal with that
// reason. A card admit never refused is "no issue" while it has none,
// else "next", with no age.
type BoardDigestQueued struct {
	Issue  int
	TaskID string
	Reason string
	Age    time.Duration
}

// BoardDigestSlots are the work slots the project's cards hold, and its
// work_in_progress.
type BoardDigestSlots struct{ Held, Bound int }

// BoardDigestPlan is an open plan: its issue, its name, its cards by
// status, its proofs stored or opened of those its prover owes, and its
// live prover's status, "" when none runs. Unreadable says its newest
// revision does not decode.
type BoardDigestPlan struct {
	Issue                      int
	Name                       string
	Children                   map[string]int
	ProofsStored, ProofsWanted int
	Prover                     string
	Unreadable                 bool
}

// BoardDigestCap is a cap by name, the spend it counts and its size, and
// the reset its count starts at, nil without one.
type BoardDigestCap struct {
	Name             string
	SpentEUR, CapEUR float64
	Hit              bool
	Reset            *policy.CapReset
}

// CapResetWords says reset r as of now: its time in UTC (ResetStamp), who
// pressed it and the count it ended.
func CapResetWords(r policy.CapReset, now time.Time) string {
	return fmt.Sprintf("reset %s by %s, %s EUR before", ResetStamp(r.At, now), r.Login, textutil.EUR(r.BeforeEUR))
}

// ResetStamp is the time in UTC of a reset pressed at at, dated when that
// was on another UTC day than now's.
func ResetStamp(at, now time.Time) string {
	return kernel.Moment{At: at, Layout: carddigest.ResetLayout(at, now)}.Words()
}

// BoardDigest builds repository's board digest at the runner's clock: one
// CardDigest per live card out of the queue, for its flags, and the reason
// admit stored for each queued card.
func (r *digest) BoardDigest(ctx context.Context, repository string) (BoardDigest, error) {
	now, v := time.Now(), r.cfg.Policy()
	live, err := r.store.BoardTasks(ctx, repository)
	if err != nil {
		return BoardDigest{}, err
	}
	slices.SortFunc(live, func(a, b cardfaces.BoardTask) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.IssueNumber, b.IssueNumber), strings.Compare(a.ID, b.ID))
	})
	held, err := r.store.CountAdmitted(ctx, repository)
	if err != nil {
		return BoardDigest{}, err
	}
	b := BoardDigest{At: now, Slots: BoardDigestSlots{Held: held, Bound: v.WorkInProgressOf(repository)}}
	for _, t := range live {
		if !waitsForSlot(t.Task) {
			card, err := r.boardCard(ctx, t.ID, now)
			if err != nil {
				card = BoardDigestCard{Issue: int(t.IssueNumber), Status: t.Status, Gate: t.Gate, Unreadable: err.Error()}
			}
			b.Cards = append(b.Cards, card)
			continue
		}
		q := BoardDigestQueued{Issue: int(t.IssueNumber), TaskID: t.ID, Reason: t.QueueReason}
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
	if b.Plans, err = r.boardPlans(ctx, repository); err != nil {
		return BoardDigest{}, err
	}
	e, err := r.store.Enforced(ctx, now)
	if err != nil {
		return BoardDigest{}, err
	}
	month, day := v.Document.Budget.MonthEUR, v.Document.Budget.DayEUR
	b.Caps = []BoardDigestCap{{"month", e.Month, month, policy.CapHit(e.Month, month, e.MonthHit), e.MonthReset},
		{"day", e.Day, day, policy.CapHit(e.Day, day, e.DayHit), e.DayReset}}
	if _, cap := v.ProjectCap(repository); !math.IsInf(cap, 1) {
		spent, err := r.store.ProjectMonthSpend(ctx, repository, now)
		if err != nil {
			return BoardDigest{}, err
		}
		b.Caps = append(b.Caps, BoardDigestCap{"project", spent.EUR, cap, policy.CapHit(spent.EUR, cap, spent.Hit), spent.Reset})
	}
	return b, nil
}

// boardCard is live card taskID's line, its age the time from its
// status's since to now.
func (r *digest) boardCard(ctx context.Context, taskID string, now time.Time) (BoardDigestCard, error) {
	d, err := r.CardDigest(ctx, taskID)
	if err != nil {
		return BoardDigestCard{}, err
	}
	return BoardDigestCard{Issue: d.Head.Issue, Status: d.Head.Status, Gate: d.Head.Gate, Age: max(now.Sub(d.Head.StatusSince), 0),
		SlotHeld: d.Head.SlotHeld, Flags: d.Flags, Blind: d.Head.Blind, Criteria: d.Head.Criteria}, nil
}

// boardPlans are repository's open plans, each with its keys' cards
// (PlanWaits) counted by status and its proofs by its newest revision, or
// unreadable when that revision does not decode. A store read that fails
// is the error.
func (r *digest) boardPlans(ctx context.Context, repository string) ([]BoardDigestPlan, error) {
	plans, err := r.store.OpenPlans(ctx, repository)
	if err != nil {
		return nil, err
	}
	out := make([]BoardDigestPlan, len(plans))
	for i, p := range plans {
		cards, err := PlanWaits(ctx, r.store, p.ID)
		if err != nil {
			return nil, err
		}
		out[i] = BoardDigestPlan{Issue: int(p.IssueNumber), Name: p.PlanName, Children: map[string]int{}}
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

// planStatusOrder is the order a plan's cards are counted in: done, then
// the live statuses in the reverse of their order in Statuses, then
// failed and closed.
var planStatusOrder = func() []string {
	live := slices.DeleteFunc(slices.Clone(Statuses), kernel.Final)
	slices.Reverse(live)
	return slices.Concat([]string{"done"}, live, []string{"failed", "closed"})
}()

// Render is the board digest as text: a head line, one line per live
// card, then the queue, the open plans with the proofs they owe and their
// live prover, and the caps.
func (b BoardDigest) Render() string {
	var s strings.Builder
	fmt.Fprintf(&s, "cards %d live · slots %d of %d · queue %d\n", len(b.Cards)+len(b.Queue), b.Slots.Held, b.Slots.Bound, len(b.Queue))
	for _, c := range b.Cards {
		if c.Unreadable != "" {
			fmt.Fprintf(&s, "%-6s %-21s digest unreadable: %s\n", fmt.Sprintf("#%d", c.Issue), carddigest.StatusText(c.Status, c.Gate), c.Unreadable)
			continue
		}
		slot, flags := "", ""
		if c.SlotHeld {
			slot = "slot"
		}
		if len(c.Flags) > 0 {
			flags = "flags " + carddigest.FlagsText(c.Flags)
		}
		age := fmt.Sprintf("%dh%02dm", int(c.Age/time.Hour), int(c.Age%time.Hour/time.Minute))
		line := fmt.Sprintf("%-6s %-21s %-7s  %-4s", fmt.Sprintf("#%d", c.Issue), carddigest.StatusText(c.Status, c.Gate), age, slot)
		if c.Criteria > 0 {
			line += fmt.Sprintf("  blind %d of %d", c.Blind, c.Criteria)
		}
		line += "  " + flags
		s.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	if len(b.Queue) > 0 {
		s.WriteString("queue:\n")
	}
	for _, q := range b.Queue {
		card := fmt.Sprintf("#%d", q.Issue)
		if q.Issue == 0 {
			card += " " + q.TaskID
		}
		why := q.Reason
		if age := q.Age.Truncate(time.Minute); age > 0 {
			why += " for " + textutil.DurationText(age)
		}
		fmt.Fprintf(&s, "%-5s  %s\n", card, why)
	}
	if len(b.Plans) > 0 {
		s.WriteString("plans:\n")
	}
	for _, p := range b.Plans {
		name := strings.TrimSpace(fmt.Sprintf("#%d %s", p.Issue, p.Name))
		if p.Unreadable {
			fmt.Fprintf(&s, "%s  unreadable\n", name)
			continue
		}
		var counts []string
		for _, status := range planStatusOrder {
			if n := p.Children[status]; n > 0 {
				counts = append(counts, fmt.Sprintf("%s %d", status, n))
			}
		}
		line := cmp.Or(strings.Join(counts, " · "), "no cards")
		if p.ProofsWanted > 0 {
			line += fmt.Sprintf(" · proofs %d of %d stored", p.ProofsStored, p.ProofsWanted)
		}
		if p.Prover != "" {
			line += " · prover " + p.Prover
		}
		fmt.Fprintf(&s, "%s  %s\n", name, line)
	}
	caps := make([]string, len(b.Caps))
	for i, c := range b.Caps {
		caps[i] = fmt.Sprintf("%s %s of %s EUR", c.Name, textutil.EUR(c.SpentEUR), textutil.EUR(c.CapEUR))
		if c.Hit {
			caps[i] += " (hit)"
		}
		if c.Reset != nil {
			caps[i] += " (" + CapResetWords(*c.Reset, b.At) + ")"
		}
	}
	s.WriteString("caps:\n" + strings.Join(caps, " · ") + "\n")
	return s.String()
}
