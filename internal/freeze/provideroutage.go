package freeze

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// providerOutageBound is how long the provider must refuse a project's
// calls before its card asks a human: past the wake turn's own retries.
const providerOutageBound = 16 * time.Minute

// providerWaitFound is what a step says that waits on the provider while
// the provider's words are unknown: one that still ran to its due when
// the outage was read.
const providerWaitFound = "waits on the model provider, which refuses the project agent's calls"

// ProviderOutageCards keeps the model provider's outage per project: while
// the provider refuses the project agent's calls, the rung-2 steps of the
// project wait with no due and no wake, so none expires to a face of its
// own; once the wait outlasts providerOutageBound the project's one card
// asks a human; once a call on big answers again the waiting steps get
// their due and their wake back, each with a case_climbed row the Waker
// wakes rung 2 on, and an open card closes itself. A card a human closed
// is not filed again for the same outage.
type ProviderOutageCards struct {
	mu       sync.Mutex
	Store    *Store
	Forgejo  *forge.Forgejo
	Timeline *factoryd.Timeline
	Policy   func() policy.Version
	Scrub    *redact.Scrubber
	Metrics  *telemetry.Metrics
	Now      func() time.Time
}

// Check is one pass over every project that waits on the provider or holds
// an open outage card.
func (c *ProviderOutageCards) Check(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	waits, err := c.Store.ProviderWaits(ctx)
	if err != nil {
		return err
	}
	cards, err := c.Store.ProviderOutageCards(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	var errs []error
	seen := map[string]bool{}
	for _, w := range waits {
		if !seen[w.Repository] {
			seen[w.Repository] = true
			if err := c.check(ctx, w.Repository, waits, cards, now); err != nil {
				errs = append(errs, fmt.Errorf("provider outage of %s: %w", w.Repository, err))
			}
		}
	}
	for _, card := range cards {
		if !seen[card.Repository] && slices.Contains(cases.HumanCardWaits, card.Status) {
			seen[card.Repository] = true
			if err := c.check(ctx, card.Repository, nil, cards, now); err != nil {
				errs = append(errs, fmt.Errorf("provider outage of %s: %w", card.Repository, err))
			}
		}
	}
	return errors.Join(errs...)
}

// check is one pass on repository: waits are its rung-2 steps in progress
// and cards its outage cards.
func (c *ProviderOutageCards) check(ctx context.Context, repository string, waits []factoryd.WaitingStep, cards []kernel.Task, now time.Time) error {
	var open *kernel.Task
	for i, card := range cards {
		if card.Repository == repository && slices.Contains(cases.HumanCardWaits, card.Status) {
			open = &cards[i]
			c.Timeline.CardCreated(ctx, card, c.Forgejo.BotUser)
			break
		}
	}
	var since time.Time
	var waiting, running []factoryd.WaitingStep
	for _, w := range waits {
		if w.Repository != repository {
			continue
		}
		if w.Since.IsZero() {
			running = append(running, w)
			continue
		}
		waiting = append(waiting, w)
		if since.IsZero() || w.Since.Before(since) {
			since = w.Since
		}
	}
	if len(waiting) == 0 {
		if open == nil {
			return nil
		}
		back, err := c.Store.ModelAnsweredSince(ctx, policy.Big, open.CreatedAt)
		if err != nil || back.IsZero() {
			return err
		}
		var said kernel.Moments
		return c.close(ctx, *open, back, &said)
	}
	// a step still running to its due waits too, so none expires to a face of its own
	for _, w := range running {
		if err := c.Store.WaitCaseStep(ctx, w.StepID, providerWaitFound); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return err
		}
	}
	back, err := c.Store.ModelAnsweredSince(ctx, policy.Big, since)
	if err != nil {
		return err
	}
	if back.IsZero() {
		if open != nil || now.Sub(since) < providerOutageBound || slices.ContainsFunc(cards, func(card kernel.Task) bool {
			return card.Repository == repository && !card.CreatedAt.Before(since)
		}) {
			return nil
		}
		return c.file(ctx, repository, waiting, since, now)
	}
	due := now.Add(c.Policy().WaitsOf(repository).RungAnswer)
	mine := append(slices.Clone(waiting), running...)
	ids := make([]int64, len(mine))
	for i, w := range mine {
		ids[i] = w.StepID
	}
	rearmed, err := c.Store.RearmCaseSteps(ctx, ids, due)
	if err != nil {
		return err
	}
	for _, id := range rearmed {
		i := slices.IndexFunc(mine, func(w factoryd.WaitingStep) bool { return w.StepID == id })
		if i < 0 {
			continue
		}
		w := mine[i]
		c.Timeline.RecordRow(ctx, w.TaskID, kernel.EventCaseClimbed, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{
			"case_id": w.CaseID, "rung": 2, "kind": string(w.Kind), "problem": textutil.Truncate(c.Scrub.String(w.Problem), 300)})
	}
	if open == nil {
		return nil
	}
	var said kernel.Moments
	return c.close(ctx, *open, back, &said)
}

// file opens repository's one card over its waiting steps.
func (c *ProviderOutageCards) file(ctx context.Context, repository string, waiting []factoryd.WaitingStep, since, now time.Time) error {
	p, ok, err := c.Store.ProjectByRepository(ctx, repository)
	if err != nil || !ok {
		return err
	}
	id, err := factoryd.FilingID(ctx, c.Store, "provider outage", repository)
	if err != nil {
		return err
	}
	t := kernel.Task{ID: id, Kind: "human", RiskClass: "standard", Source: kernel.SourceProviderOutage, Author: c.Forgejo.BotUser}
	_, issue, err := factoryd.FileHumanTask(ctx, c.Store, c.Forgejo, c.Timeline, p.Repo(), factoryd.ProviderOutageQuestion(waiting, since, now), nil, t, "")
	if err != nil {
		return err
	}
	log.Printf("provider outage: %s filed #%d, %s wait on the model provider", repository, issue, textutil.Plural(len(waiting), "ask", "asks"))
	return nil
}

// close ends open card card: its ask withdrawn with the words that a call
// on big answered at back, its issue closed, the card done.
func (c *ProviderOutageCards) close(ctx context.Context, card kernel.Task, back time.Time, said *kernel.Moments) error {
	msg := fmt.Sprintf("A call on the big model class answered at %s, so the asks that waited go to the factory agent again. The card closes.", said.Say(back, kernel.LayoutWords))
	if err := c.Timeline.WithdrawAsk(ctx, card, msg, *said); err != nil {
		return err
	}
	if err := factoryd.CloseIssueAsFactory(ctx, c.Store, c.Forgejo, card, msg); err != nil {
		return err
	}
	if err := c.Store.TransitionTask(ctx, card.ID, []string{"waiting-human"}, "done"); err != nil {
		return err
	}
	factoryd.CountOutcome(ctx, c.Metrics, c.Store, card, "done")
	log.Printf("provider outage: %s closed issue #%d of task %s", msg, card.IssueNumber, card.ID)
	return nil
}
