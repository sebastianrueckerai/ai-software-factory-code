package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// filingRound is the planning round the next revision of a plan files:
// the round of its pending replan step (zero: none) when the step names
// one, else the round of prev, its newest revision; a plan's first is
// round 1.
func filingRound(step plans.ReplanStep, prev *plans.Plan) int {
	switch {
	case step.Round > 0:
		return step.Round
	case prev != nil:
		return prev.Round
	}
	return 1
}

// settledCards are the entries of prev that a revision of round keeps as
// they are: those of earlier rounds whose card in cards is done and still
// on main, the integration card's aside, in prev's order.
func settledCards(prev plans.Plan, cards []kernel.Task, round int) []plans.PlanCard {
	done := map[string]bool{}
	for _, k := range cards {
		if k.PlanKey != "" && k.Status == "done" && k.RevertedAt == nil {
			done[k.PlanKey] = true
		}
	}
	var out []plans.PlanCard
	for _, c := range prev.Cards {
		if c.Round < round && c.Role != kernel.RoleIntegration && done[c.Key] {
			out = append(out, c)
		}
	}
	return out
}

// settledFindings refuses an answer p that names a settled card: as a
// card of its own, or in take_off_main.
func settledFindings(p plans.Plan, settled []plans.PlanCard) []string {
	round := map[string]int{}
	for _, c := range settled {
		round[c.Key] = c.Round
	}
	var out []string
	for _, c := range p.Cards {
		if n, ok := round[c.Key]; ok {
			out = append(out, fmt.Sprintf("plan: card %s: the key of a merged card of round %d; the plan keeps that card as it is, so leave it out and give a new card a new key", c.Key, n))
		}
	}
	for _, k := range p.TakeOffMain {
		if n, ok := round[k]; ok {
			out = append(out, fmt.Sprintf("plan: `take_off_main` names card %s, settled in round %d: it stays on main as it is. A human's off-main replan can take it off main", k, n))
			delete(round, k)
		}
	}
	return out
}

// planView is p as its planner reads it again: without the settled cards
// and without factoryd's round stamps.
func planView(p plans.Plan, settled []plans.PlanCard) plans.Plan {
	keys := map[string]bool{}
	for _, c := range settled {
		keys[c.Key] = true
	}
	cards := []plans.PlanCard{}
	for _, c := range p.Cards {
		if !keys[c.Key] {
			c.Round = 0
			cards = append(cards, c)
		}
	}
	p.Round, p.Cards = 0, cards
	return p
}

// roundTasks are the tasks of cards that file a card of p's round.
func roundTasks(p plans.Plan, cards []kernel.Task) []kernel.Task {
	keys := map[string]bool{}
	for _, c := range roundCards(p) {
		keys[c.Key] = true
	}
	var out []kernel.Task
	for _, k := range cards {
		if keys[k.PlanKey] {
			out = append(out, k)
		}
	}
	return out
}

// roundComplete tells whether p's round is over: each of its cards ended
// done or closed, one at least done, and no card outside p's keys, a
// delta card, is still open.
func roundComplete(p plans.Plan, cards []kernel.Task) bool {
	round := roundTasks(p, cards)
	if !slices.ContainsFunc(round, func(k kernel.Task) bool { return k.Status == "done" }) ||
		slices.ContainsFunc(round, func(k kernel.Task) bool { return k.Status != "done" && k.Status != "closed" }) {
		return false
	}
	keys := map[string]bool{}
	for _, c := range p.Cards {
		keys[c.Key] = true
	}
	return !slices.ContainsFunc(cards, func(k kernel.Task) bool { return !keys[k.PlanKey] && !kernel.Final(k.Status) })
}

// askRound is the round a person's replan of a plan files, given its
// newest revision and its cards: the next once the newest's round is
// complete, else 0 for the newest's own. A plan filed before rounds
// answers 0.
func askRound(newest plans.Plan, cards []kernel.Task) int {
	if newest.Round > 0 && roundComplete(newest, cards) {
		return newest.Round + 1
	}
	return 0
}

// recordRound is recordReplan of a round's replan step: the cards of
// next's round in filing order and what is still to plan, on plan p's
// issue once, then the plan's replanned step and its event.
func (r *planning) recordRound(ctx context.Context, p kernel.Task, repo kernel.Repo, revision int, next plans.Plan, issues map[string]int64) error {
	var cards []int64
	var refs []string
	for _, c := range plans.PlanOrder(next, plans.PlanEdges(next)) {
		if c.Round == next.Round {
			cards = append(cards, issues[c.Key])
			refs = append(refs, fmt.Sprintf("#%d", issues[c.Key]))
		}
	}
	note := fmt.Sprintf("round %d planned at revision %d, %s: %s.", next.Round, revision, textutil.Plural(len(cards), "card", "cards"), strings.Join(refs, ", "))
	if len(next.Outline) > 0 {
		note += " Still to plan: " + strings.Join(next.Outline, ", ") + "."
	} else {
		note += " It is the last round."
	}
	if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, p.IssueNumber, textutil.Capitalize(r.untrusted(p, note))); err != nil {
		return fmt.Errorf("comment round %d on #%d: %w", next.Round, p.IssueNumber, err)
	}
	detail := map[string]any{"revision": revision, "origin": kernel.ReplanRound, "round": next.Round, "cards": cards}
	// the row before the step that ends the round's replan, as recordReplan
	// writes its own
	filing := metrics.PlanFilingFact{Plan: p.ID, Revision: revision, Origin: kernel.ReplanRound}
	if err := r.timeline.RecordFactRow(ctx, filing.Event(p.Repository, p.IssueNumber, map[string]any{"round": next.Round})); err != nil {
		return fmt.Errorf("record the round's row: %w", err)
	}
	if err := r.timeline.Append(ctx, p.ID, "replanned", detail); err != nil {
		return fmt.Errorf("record replanned: %w", err)
	}
	return nil
}

// cardsDone is "<n> card(s), <d> done" of tasks.
func cardsDone(tasks []kernel.Task) string {
	done := 0
	for _, k := range tasks {
		if k.Status == "done" {
			done++
		}
	}
	return fmt.Sprintf("%s, %d done", textutil.Plural(len(tasks), "card", "cards"), done)
}

// RoundLine is the board's line of p's round, given the plan's cards: its
// cards and how many are done, then the parts still to plan. "" for a
// plan of one round, and for one filed before rounds.
func RoundLine(p plans.Plan, cards []kernel.Task) string {
	if p.Round <= 1 && len(p.Outline) == 0 {
		return ""
	}
	line := fmt.Sprintf("round %d: %s.", p.Round, cardsDone(roundTasks(p, cards)))
	if len(p.Outline) > 0 {
		line += " Still to plan: " + strings.Join(p.Outline, ", ") + "."
	}
	return line
}

// RoundItem is one line of a plan's rounds on the board: a round's cards,
// Current for the plan's round, or Still for a part still to plan.
type RoundItem struct {
	Text    string
	Current bool
	Still   bool
}

// RoundItems are the board's lines of p's rounds, given the plan's cards:
// one per round with a card in p, then one per part still to plan. nil
// when RoundLine is "".
func RoundItems(p plans.Plan, cards []kernel.Task) []RoundItem {
	if RoundLine(p, cards) == "" {
		return nil
	}
	rounds := map[string]int{}
	for _, c := range p.Cards {
		rounds[c.Key] = c.Round
	}
	var out []RoundItem
	for n := 1; n <= p.Round; n++ {
		if !slices.ContainsFunc(p.Cards, func(c plans.PlanCard) bool { return c.Round == n }) {
			continue
		}
		var tasks []kernel.Task
		for _, k := range cards {
			if rounds[k.PlanKey] == n {
				tasks = append(tasks, k)
			}
		}
		item := RoundItem{Text: fmt.Sprintf("round %d: %s.", n, cardsDone(tasks))}
		if n == p.Round {
			item = RoundItem{Text: item.Text + " This round.", Current: true}
		}
		out = append(out, item)
	}
	for _, part := range p.Outline {
		out = append(out, RoundItem{Text: "still to plan: " + part, Still: true})
	}
	return out
}

// roundCheck starts plan parent's next round: once the plan is done, its
// newest revision leaves parts to later rounds and its round is over, the
// round's replan step sends it back to its planner, its open issue left
// as it is. A round step whose reopen was lost is reopened. A plan issue
// closed at that point by a close that counts (CloseCounts) is a
// person's close the webhook missed: the card ends closed and nothing
// starts. Any other close does not count, as on the webhook: the issue
// opens again and the round starts. A done plan without later rounds
// whose issue a person's close that counts closed is taken the same way
// (EndDonePlan), unless it is under a replan; it reads the issue, and
// once that is closed its timeline and the closer's write access. A
// closed plan, one under another replan and one whose own group revert
// runs are left as they are.
func (r *planning) roundCheck(ctx context.Context, parent string) {
	if err := r.nextRound(ctx, parent); err != nil {
		log.Printf("plan %s: the round check: %v", parent, err)
	}
}

// nextRound is roundCheck's work, its error the check's log line. It
// reads no timeline for a plan whose round runs or whose issue stands
// open.
func (r *planning) nextRound(ctx context.Context, parent string) error {
	t, repo, err := r.Task(ctx, parent)
	if err != nil || t.Status != "done" {
		return err
	}
	p, revision, err := planOfStore(ctx, r.store, parent, "")
	if err != nil || r.planClosed(ctx, parent) {
		return err
	}
	if pause, paused, err := r.store.QueuePause(ctx, t.Repository); err != nil || paused && pause.Plan == t.ID {
		return err
	}
	if len(p.Outline) == 0 {
		counts, closer, _, err := r.personClosedIssue(ctx, t, repo)
		if err != nil || !counts || closer == r.forgejo.BotUser {
			return err
		}
		if _, pending, err := r.pendingReplan(ctx, t); err != nil || pending {
			return err
		}
		return r.planHolder().EndDonePlan(ctx, t, closer)
	}
	cards, err := PlanWaits(ctx, r.store, parent)
	if err != nil || !roundComplete(p, cards) {
		return err
	}
	step, pending, err := r.pendingReplan(ctx, t)
	if err != nil || pending && step.Origin != kernel.ReplanRound {
		return err
	}
	counts, closer, closed, err := r.personClosedIssue(ctx, t, repo)
	if err != nil {
		return err
	}
	if counts {
		return r.planHolder().EndDonePlan(ctx, t, closer)
	}
	if !pending {
		wrote, err := r.timeline.AppendUnlessPending(ctx, t.ID, plans.StepReplan,
			map[string]any{"origin": kernel.ReplanRound, "revision": revision, "round": p.Round + 1}, replanClosers...)
		if err != nil || !wrote {
			return err
		}
	}
	return r.requeuePlan(ctx, t, closed)
}

// steer counts, and the bot account only where factoryd recorded the
// close as its own (IntakeFactoryClosed): a leaked bot login ends no
// task.
func CloseCounts(ctx context.Context, store interface {
	IntakeEvents(context.Context, string) ([]kernel.IntakeEvent, error)
}, bot string, writes func(ctx context.Context, repository, user string) (bool, error), t kernel.Task, closer string) (bool, error) {
	if closer != bot {
		return writes(ctx, t.Repository, closer)
	}
	events, err := store.IntakeEvents(ctx, t.ID)
	switch {
	case err != nil:
		return false, err
	case cases.BotCloseRecorded(events, t):
		return true, nil
	}
	log.Printf("issue #%d on %s closed by %s, which factoryd did not record as its own: task %s left as it is", t.IssueNumber, t.Repository, closer, t.ID)
	return false, nil
}

// personClosedIssue reads plan t's issue: closed says it is closed, counts
// that a close that counts (CloseCounts) closed it, as a webhook would
// have told, closer who.
func (r *planning) personClosedIssue(ctx context.Context, t kernel.Task, repo kernel.Repo) (counts bool, closer string, closed bool, err error) {
	if t.IssueNumber == 0 {
		return false, "", false, nil
	}
	closer, _, err = r.forgejo.IssueClosedBy(ctx, repo.Owner, repo.Name, t.IssueNumber)
	closed = closer != "" || errors.Is(err, forge.ErrNoCloser)
	switch {
	case errors.Is(err, forge.ErrNoCloser):
		log.Printf("plan %s: issue #%d closed, its timeline names no closer: not counted", t.ID, t.IssueNumber)
	case err != nil:
		return false, "", false, err
	case closed:
		counts, err = CloseCounts(ctx, r.store, r.forgejo.BotUser, r.Writes, t, closer)
		return counts, closer, closed, err
	}
	return false, closer, closed, nil
}

// planRevisions reads plan revisions: the Store does, and the console's
// tasks.
type planRevisions interface {
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
}

// LeavesRounds tells whether plan id's newest revision leaves parts to
// later rounds: its outline has parts. A plan without a revision leaves
// none.
func LeavesRounds(ctx context.Context, store planRevisions, id string) (bool, error) {
	rev, ok, err := store.PlanRevision(ctx, id, 0)
	if err != nil || !ok {
		return false, err
	}
	var p plans.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		return false, fmt.Errorf("plan %s revision %d: %w", id, rev.Revision, err)
	}
	return len(p.Outline) > 0, nil
}

// PlanHolder is what the hold of a done plan's issue writes with: the
// store and the timeline of the ask, the forge of its comment, and the
// cleaning of text posted on the plan's repository.
type PlanHolder struct {
	Store     Store
	Forgejo   *forge.Forgejo
	Timeline  *Timeline
	Scrub     *redact.Scrubber
	Untrusted func(kernel.Task, string) string
}

// EndDonePlan takes a close that counts, closer's, of done plan t's
// issue: the card ends closed, for why its records say (EndClosed), once
// its plan_closed row stands (a close on the board wrote it) or no promise
// is open. A plan that still holds production with open
// promises stays done: it asks on the board what the close check of a
// closed plan asks (holdPlanAsk), its issue hears that ask once
// (HeldPlanComment) and opens again, since a close of the issue drops
// nothing. A comment that failed is tried again with the next close.
func (h PlanHolder) EndDonePlan(ctx context.Context, t kernel.Task, closer string) error {
	_, closed, err := h.Store.PlanClosed(ctx, t.ID)
	if err != nil {
		return err
	}
	if !closed {
		p, _, err := planOfStore(ctx, h.Store, t.ID, "")
		if err != nil {
			return err
		}
		open, _, err := planOpen(ctx, h.Store, t.ID, p)
		if err != nil {
			return err
		}
		if len(open) > 0 {
			waives, _, err := closeOpen(ctx, h.Store, t.ID, p)
			if err != nil {
				return err
			}
			repo, err := kernel.SplitRepo(t.Repository)
			if err != nil {
				return err
			}
			c, _, err := holdPlanAsk(ctx, h.Store, h.Timeline, h.Scrub, func(s string) string { return h.Untrusted(t, s) }, t, open, waives)
			if err != nil {
				return err
			}
			if err := h.Forgejo.CommentOnce(ctx, repo.Owner, repo.Name, t.IssueNumber, h.Untrusted(t, HeldPlanComment(c, t))); err != nil {
				return err
			}
			return h.Forgejo.ReopenIssue(ctx, repo.Owner, repo.Name, t.IssueNumber)
		}
	}
	return EndClosed(ctx, h.Store, t.ID, []string{"done"}, "", closer, h.Forgejo.BotUser)
}

// planHolder is the runner's hold of a done plan's issue.
func (r *planning) planHolder() PlanHolder {
	return PlanHolder{Store: r.store, Forgejo: r.forgejo, Timeline: r.timeline, Scrub: r.Scrub, Untrusted: r.untrusted}
}
