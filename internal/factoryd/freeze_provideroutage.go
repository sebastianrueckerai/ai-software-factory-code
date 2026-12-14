package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// SourceProviderOutage is the source of the human-lane card factoryd files
// when the model provider keeps refusing the project agent's calls.
const SourceProviderOutage = "provider_outage"

// providerOutageBound is how long the provider must refuse a project's
// calls before its card asks a human: past the wake turn's own retries.
const providerOutageBound = 16 * time.Minute

// providerWaitFound is what a step says that waits on the provider while
// the provider's words are unknown: one that still ran to its due when
// the outage was read.
const providerWaitFound = "waits on the model provider, which refuses the project agent's calls"

// WaitingStep is a rung-2 step in progress of a repository whose model
// provider is waited on: Since is when its wait began, zero while the step
// still runs to its due, and Found what the step says.
type WaitingStep struct {
	StepID, CaseID int64
	TaskID         string
	Repository     string
	Issue          int64
	Kind           CaseKind
	Problem        string
	Since          time.Time
	Found          string
}

// WaitCaseStep puts in-progress step id on the model provider's wait with
// found as its words: no due ends it and its case gets no wake, until
// RearmCaseSteps. A step already waiting keeps when its wait began.
// ErrNotFound when the step is not in progress.
func (s *freezeStore) WaitCaseStep(ctx context.Context, id int64, found string) error {
	res, err := s.db.ExecContext(ctx, `WITH step AS (
			UPDATE case_steps SET due_at = NULL, waiting_since = COALESCE(waiting_since, now()), found = $2 WHERE id = $1 AND outcome = $3 RETURNING case_id)
		UPDATE cases SET next_wake_at = NULL WHERE id = (SELECT case_id FROM step)`, id, found, StepInProgress)
	return oneRow(res, err, fmt.Sprintf("in-progress step %d", id))
}

// ProviderWaits lists the rung-2 steps in progress of every repository
// that waits on its model provider, the oldest wait first and the steps
// still running to their due last.
func (s *freezeStore) ProviderWaits(ctx context.Context) ([]WaitingStep, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.case_id, c.task_id, t.repository, t.issue_number, c.kind, c.problem, s.waiting_since, s.found
		FROM case_steps s JOIN cases c ON c.id = s.case_id JOIN tasks t ON t.id = c.task_id
		WHERE s.rung = 2 AND s.outcome = $1 AND t.repository IN (
			SELECT t2.repository FROM case_steps s2 JOIN cases c2 ON c2.id = s2.case_id JOIN tasks t2 ON t2.id = c2.task_id
			WHERE s2.rung = 2 AND s2.outcome = $1 AND s2.waiting_since IS NOT NULL)
		ORDER BY s.waiting_since NULLS LAST, s.id`, StepInProgress)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WaitingStep
	for rows.Next() {
		var w WaitingStep
		var since sql.NullTime
		if err := rows.Scan(&w.StepID, &w.CaseID, &w.TaskID, &w.Repository, &w.Issue, &w.Kind, &w.Problem, &since, &w.Found); err != nil {
			return nil, err
		}
		w.Since = since.Time
		out = append(out, w)
	}
	return out, rows.Err()
}

// RearmCaseSteps ends the wait of steps ids at a new due, an open case's
// wake with it, and answers the ids it re-armed.
func (s *freezeStore) RearmCaseSteps(ctx context.Context, ids []int64, due time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `WITH ended AS (
			UPDATE case_steps SET due_at = $2, waiting_since = NULL WHERE id = ANY($1::bigint[]) AND outcome = $3 AND waiting_since IS NOT NULL RETURNING id, case_id),
		woken AS (UPDATE cases SET next_wake_at = $2 WHERE status = $4 AND id IN (SELECT case_id FROM ended) RETURNING id)
		SELECT id FROM ended`, ids, due, StepInProgress, CaseOpen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ProviderOutageCards lists the provider outage cards, every repository's
// in any status, newest first.
func (s *freezeStore) ProviderOutageCards(ctx context.Context) ([]kernel.Task, error) {
	return s.tasks(ctx, `SELECT `+taskColumns+` FROM tasks WHERE source = $1 ORDER BY created_at DESC, id DESC`, SourceProviderOutage)
}

// ProviderOutageCards keeps the model provider's outage per project: while
// the provider refuses the project agent's calls, the rung-2 steps of the
// project wait with no due and no wake, so none expires to a face of its
// own; once the wait outlasts providerOutageBound the project's one card
// asks a human; once a call on big answers again the waiting steps get
// their due and their wake back, each with a case_climbed row the Waker
// wakes rung 2 on, and an open card closes itself. A card a human closed
// is not filed again for the same outage.
type ProviderOutageCards struct {
	mu      sync.Mutex
	Runner  *Runner
	Metrics *telemetry.Metrics
	Now     func() time.Time
}

// Check is one pass over every project that waits on the provider or holds
// an open outage card.
func (c *ProviderOutageCards) Check(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.Runner
	waits, err := r.store.ProviderWaits(ctx)
	if err != nil {
		return err
	}
	cards, err := r.store.ProviderOutageCards(ctx)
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
		if !seen[card.Repository] && slices.Contains(humanCardWaits, card.Status) {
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
func (c *ProviderOutageCards) check(ctx context.Context, repository string, waits []WaitingStep, cards []kernel.Task, now time.Time) error {
	r := c.Runner
	var open *kernel.Task
	for i, card := range cards {
		if card.Repository == repository && slices.Contains(humanCardWaits, card.Status) {
			open = &cards[i]
			break
		}
	}
	var since time.Time
	var waiting, running []WaitingStep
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
		back, err := r.store.ModelAnsweredSince(ctx, policy.Big, open.CreatedAt)
		if err != nil || back.IsZero() {
			return err
		}
		var said kernel.Moments
		return c.close(ctx, *open, back, &said)
	}
	// a step still running to its due waits too, so none expires to a face of its own
	for _, w := range running {
		if err := r.store.WaitCaseStep(ctx, w.StepID, providerWaitFound); err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return err
		}
	}
	back, err := r.store.ModelAnsweredSince(ctx, policy.Big, since)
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
	due := now.Add(r.cfg.Policy().WaitsOf(repository).RungAnswer)
	mine := append(slices.Clone(waiting), running...)
	ids := make([]int64, len(mine))
	for i, w := range mine {
		ids[i] = w.StepID
	}
	rearmed, err := r.store.RearmCaseSteps(ctx, ids, due)
	if err != nil {
		return err
	}
	for _, id := range rearmed {
		i := slices.IndexFunc(mine, func(w WaitingStep) bool { return w.StepID == id })
		if i < 0 {
			continue
		}
		w := mine[i]
		r.timeline.RecordRow(ctx, w.TaskID, EventCaseClimbed, FactoryDecider, ViaFactoryd, map[string]any{
			"case_id": w.CaseID, "rung": 2, "kind": string(w.Kind), "problem": textutil.Truncate(r.scrub(w.Problem), 300)})
	}
	if open == nil {
		return nil
	}
	var said kernel.Moments
	return c.close(ctx, *open, back, &said)
}

// file opens repository's one card over its waiting steps.
func (c *ProviderOutageCards) file(ctx context.Context, repository string, waiting []WaitingStep, since, now time.Time) error {
	r := c.Runner
	p, ok, err := r.store.ProjectByRepository(ctx, repository)
	if err != nil || !ok {
		return err
	}
	t := kernel.Task{ID: kernel.NewTaskID(), Kind: "human", RiskClass: "standard", Source: SourceProviderOutage, Author: r.forgejo.BotUser}
	_, issue, err := fileHumanTask(ctx, r.store, r.forgejo, r.timeline, p.Repo(), ProviderOutageQuestion(waiting, since, now), nil, t, "")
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
	if err := c.Runner.timeline.WithdrawAsk(ctx, card, msg, *said); err != nil {
		return err
	}
	if err := closeIssueAsFactory(ctx, c.Runner.store, c.Runner.forgejo, card, msg); err != nil {
		return err
	}
	if err := c.Runner.store.TransitionTask(ctx, card.ID, []string{"waiting-human"}, "done"); err != nil {
		return err
	}
	countOutcome(ctx, c.Metrics, c.Runner.store, card, "done")
	log.Printf("provider outage: %s closed issue #%d of task %s", msg, card.IssueNumber, card.ID)
	return nil
}

// ProviderOutageQuestion is the outage card's ask over the steps waiting
// since since: the provider's newest words and the cards whose asks wait,
// ten named at most.
func ProviderOutageQuestion(waiting []WaitingStep, since, now time.Time) HumanQuestion {
	b := SourceBriefs[SourceProviderOutage](BriefFacts{})
	q := HumanQuestion{Ask: b.Title, Why: b.Why, Choices: choices(ActClose+"/"+variantNoted, KeyPark)}
	words := ""
	var cards []string
	for _, w := range waiting {
		if rest, ok := strings.CutPrefix(w.Found, providerWaitMark); ok && strings.TrimSpace(rest) != "" {
			words = rest
		}
		if w.Issue != 0 && !slices.Contains(cards, "#"+strconv.FormatInt(w.Issue, 10)) {
			cards = append(cards, "#"+strconv.FormatInt(w.Issue, 10))
		}
	}
	shown := cards[:min(len(cards), outageCardsShown)]
	list := textutil.AndList(shown)
	if len(cards) > len(shown) {
		list = fmt.Sprintf("%s and %d more", list, len(cards)-len(shown))
	}
	if len(cards) == 0 {
		list = "cards without an issue"
	}
	minutes := int(now.Sub(since).Round(time.Minute).Minutes())
	asks := textutil.Plural(len(waiting), "ask", "asks")
	q.Happened = fmt.Sprintf("The model provider refused the project agent's calls for %d minutes; %s wait on it.", minutes, asks)
	q.Waits = "The asks that wait on the provider come to you through this card alone, and are judged when it answers again."
	q.Info = fmt.Sprintf("The model provider has refused or not answered the project agent's calls since %s, %d minutes now. Its last words: %s\n\n"+
		"%s of %s wait on the provider and are judged when it answers again. "+
		"When a call on the big model class answers again, this card closes itself and those asks go to the factory agent at once. No agent works this card.",
		q.Moments.Say(since, kernel.LayoutWords), minutes, cmp.Or(words, "none heard"), asks, list)
	return q
}

// outageCardsShown is how many waiting cards the outage card's face names.
const outageCardsShown = 10
