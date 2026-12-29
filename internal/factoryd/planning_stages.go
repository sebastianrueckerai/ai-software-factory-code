package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// stageList are p's stages in build order, with the stage that has no id
// first when the plan holds one: a plan filed with no stage, or one whose
// cards were filed before stages.
func stageList(p plans.Plan) []plans.Stage {
	if p.Stage == "" || slices.ContainsFunc(p.Cards, func(c plans.PlanCard) bool { return c.Stage == "" }) {
		return append([]plans.Stage{{}}, p.Stages...)
	}
	return p.Stages
}

// stageIndex is the place of stage id in p's stageList, -1 for none.
func stageIndex(p plans.Plan, id string) int {
	return slices.IndexFunc(stageList(p), func(s plans.Stage) bool { return s.ID == id })
}

// earlierStage tells whether card c belongs to a stage before the one p
// cuts: its cards ended before p's stage started.
func earlierStage(p plans.Plan, c plans.PlanCard) bool {
	return stageIndex(p, c.Stage) < stageIndex(p, p.Stage)
}

// stageCards are p's cards of the stage p cuts, in p's order.
func stageCards(p plans.Plan) []plans.PlanCard {
	var out []plans.PlanCard
	for _, c := range p.Cards {
		if c.Stage == p.Stage {
			out = append(out, c)
		}
	}
	return out
}

// The states of a stage of a plan, from its place against the stage the
// plan cuts: the stages before are done, it runs, and the stages after
// are ahead; in a first plan's draft the stage it cuts comes next.
const (
	stageDone    = "done"
	stageRunning = "running"
	stageAhead   = "ahead"
	stageNext    = "next"
)

// stageState is the state of stage id in plan p.
func stageState(p plans.Plan, id string) string {
	switch i, r := stageIndex(p, id), stageIndex(p, p.Stage); {
	case i < r:
		return stageDone
	case i == r:
		return stageRunning
	}
	return stageAhead
}

// stageCell is stage id as a cell of a row: "-" for the stage with no id.
func stageCell(id string) string {
	if id == "" {
		return "-"
	}
	return id
}

// filingStage is the stage the next revision of a plan cuts: the stage of
// its pending replan step when the step names one, else the stage of
// prev, its newest revision, else the first of stages, the draft's; ""
// for a plan of one stage with no id.
func filingStage(step plans.ReplanStep, prev *plans.Plan, stages []plans.Stage) string {
	switch {
	case step.Stage != "":
		return step.Stage
	case prev != nil:
		return prev.Stage
	case len(stages) > 0:
		return stages[0].ID
	}
	return ""
}

// StageNames are p's stages as a line names them, the stage p cuts
// marked now and the stage with no id as "-"; none for a plan of one
// stage.
func StageNames(p plans.Plan) []string {
	list := stageList(p)
	if len(list) < 2 {
		return nil
	}
	names := make([]string, len(list))
	for i, st := range list {
		names[i] = stageCell(st.ID)
		if st.ID == p.Stage {
			names[i] += " (now)"
		}
	}
	return names
}

// The phases of a stage's end: the factory judges its criteria, or every
// one is settled and the factory starts the next stage or closes the plan.
const (
	StageJudging = "judging"
	StageSettled = "settled"
)

// StageEnd is a plan whose running stage's cards all ended while the
// factory's own next step on that end is still to come: Phase says which,
// "" for a plan in any other state. The rest names the plan and the stage.
type StageEnd struct {
	Phase string
	Plan  int64 // the plan's issue
	At    int   // the stage's place among Of, from 1
	Of    int
}

// StageEnd reads how the running stage of plan t ends, by the rules the
// close check acts on (planCloseCheck): the criteria gate runs, or is to
// run, on cards that all ended, or every criterion is settled. A plan the
// check asks about, one with a granted card still to draft, one whose
// cards all closed without a merge, and one with a replan pending are in no
// such state.
func (r *planning) StageEnd(ctx context.Context, t kernel.Task) (StageEnd, error) {
	if !kernel.Final(t.Status) || t.Status == "closed" {
		return StageEnd{}, nil
	}
	p, _, err := r.planAt(ctx, t.ID, 0)
	if err != nil || p == nil || len(p.Criteria) == 0 {
		return StageEnd{}, err
	}
	if _, closed, err := r.store.PlanClosed(ctx, t.ID); err != nil || closed {
		return StageEnd{}, err
	}
	filed, err := r.store.PlanCards(ctx, t.ID)
	if err != nil {
		return StageEnd{}, err
	}
	integration, ok := integrationCardOf(filed, *p)
	if !ok {
		return StageEnd{}, nil
	}
	g, err := planGateOf(ctx, r.store, t.ID, integration)
	if err != nil || !closesItself(g.cards) || deliveredNothing(g.cards) {
		return StageEnd{}, err
	}
	rows, err := r.store.CriteriaVerdicts(ctx, integration.ID)
	if err != nil {
		return StageEnd{}, err
	}
	rows = g.settling(rows)
	end := StageEnd{Phase: StageSettled, Plan: t.IssueNumber, At: stageIndex(*p, p.Stage) + 1, Of: len(stageList(*p))}
	if len(openCriteria(*p, rows)) > 0 {
		end.Phase = StageJudging
		if due, err := r.undraftedDues(ctx, t.ID); err != nil || len(due) > 0 {
			return StageEnd{}, err
		}
		if wanted, err := r.gateWanted(ctx, t, *p, rows, g); err != nil || !wanted && !r.gateBusy(t.ID) {
			return StageEnd{}, err
		}
	}
	if _, pending, err := r.pendingReplan(ctx, t); err != nil || pending {
		return StageEnd{}, err
	}
	return end, nil
}

// Refusal is the refusal of a person's replan or restart of the plan while
// its stage ends (plans.ErrNoReplan), nil in any other state.
func (e StageEnd) Refusal() error {
	what, criteria, next := fmt.Sprintf("plan #%d", e.Plan), "its criteria", "closes the plan"
	if e.Of > 1 {
		what, criteria = fmt.Sprintf("stage %d of plan #%d", e.At, e.Plan), "the stage's criteria"
	}
	if e.At < e.Of {
		next = fmt.Sprintf("starts stage %d", e.At+1)
	}
	switch e.Phase {
	case StageJudging:
		return plans.ErrNoReplan(fmt.Sprintf("Every card of %s has ended, and the factory judges %s now. It %s by itself once every criterion is met or waived, and asks about a criterion that is not met. Read the plan again in a few minutes.",
			what, criteria, next))
	case StageSettled:
		return plans.ErrNoReplan(fmt.Sprintf("Every criterion of %s is met or waived, and the factory %s by itself now. Read the plan again in a few minutes.", what, next))
	}
	return nil
}

// StageItem is one stage of a plan as a reader of its work shows it: its
// id, title and summary, its state (done, running or ahead), the phase of
// the running stage (planning while its turn's planner runs, a StageEnd's
// while the stage ends, else building), and its cards and how many of them
// are done.
type StageItem struct {
	ID, Title, Summary string
	State, Phase       string
	Cards, Done        int
}

// StageItems are p's stages in build order, given the plan's cards
// (PlanWaits) and whether a stage turn's replan is pending, which makes
// the stage after p's the running one, in planning; none for a plan of
// one stage.
func StageItems(p plans.Plan, cards []kernel.Task, pending bool) []StageItem {
	list := stageList(p)
	if len(list) < 2 {
		return nil
	}
	stageOf := map[string]string{}
	for _, c := range p.Cards {
		stageOf[c.Key] = c.Stage
	}
	run, phase := stageIndex(p, p.Stage), "building"
	if pending {
		run, phase = run+1, "planning"
	}
	out := make([]StageItem, len(list))
	for i, st := range list {
		item := StageItem{ID: st.ID, Title: st.Title, Summary: st.Summary, State: stageAhead}
		switch {
		case i < run:
			item.State = stageDone
		case i == run:
			item.State, item.Phase = stageRunning, phase
		}
		for _, k := range cards {
			if s, ok := stageOf[k.PlanKey]; ok && s == st.ID {
				item.Cards++
				if k.Status == "done" {
					item.Done++
				}
			}
		}
		out[i] = item
	}
	return out
}

// stamped is p, the plan a hand-in files on newest (nil for none), with
// stage, the stage it cuts, stamped on the plan and on each card and
// criterion newest does not hold.
func stamped(newest *plans.Plan, p plans.Plan, stage string) plans.Plan {
	held := func(key string, criterion bool) bool {
		if newest == nil {
			return false
		}
		if criterion {
			return slices.ContainsFunc(newest.Criteria, func(c plans.PlanCriterion) bool { return c.ID == key })
		}
		return slices.ContainsFunc(newest.Cards, func(c plans.PlanCard) bool { return c.Key == key })
	}
	p.Stage = stage
	p.Cards, p.Criteria = slices.Clone(p.Cards), slices.Clone(p.Criteria)
	for i, c := range p.Cards {
		if !held(c.Key, false) {
			p.Cards[i].Stage = stage
		}
	}
	for i, c := range p.Criteria {
		if !held(c.ID, true) {
			p.Criteria[i].Stage = stage
		}
	}
	return p
}

// stageSetFindings are the findings of tool's hand-in on p's stages as a
// set: a shape without an integration card holds none, each stage builds
// on stages before it, and a plan of more than one says why its first
// comes first.
func stageSetFindings(tool string, p plans.Plan, shape policy.PlanShape) []string {
	var out []string
	if !shape.Integration && len(p.Stages) > 0 {
		return []string{tool + ": this process's plans have no integration card, so a plan is one block of work and has no stages: " + policy.ToolPlanDrop + " each stage"}
	}
	for i, st := range p.Stages {
		for _, a := range st.After {
			if !slices.ContainsFunc(p.Stages[:i], func(e plans.Stage) bool { return e.ID == a }) {
				out = append(out, fmt.Sprintf("%s: stage %s builds on %s, which is no stage before it: name an earlier stage in after, or give %s a position after %s", tool, st.ID, a, st.ID, a))
			}
		}
	}
	if len(p.Stages) > 1 && strings.TrimSpace(p.OrderWhy) == "" {
		out = append(out, fmt.Sprintf("%s: the plan has %d stages and no order_why: %s order_why with one sentence on why stage %s comes first", tool, len(p.Stages), policy.ToolPutSpec, p.Stages[0].ID))
	}
	return out
}

// nextStageOf is the stage after the one plan p cuts, false for none.
func nextStageOf(p plans.Plan) (plans.Stage, bool) {
	list := stageList(p)
	if i := stageIndex(p, p.Stage) + 1; i > 0 && i < len(list) {
		return list[i], true
	}
	return plans.Stage{}, false
}

// nextStage starts stage next of done plan t at revision, whose running
// stage is done: the stage turn's replan step sends the plan back to its
// planner, its open issue left as it is. A paused merge queue, for a red main or
// a revert, holds the start until a later check; a close of the issue that counts (CloseCounts), by a person the
// webhook missed, ends the plan instead (EndDonePlan); any other close
// does not count, as on the webhook: the issue opens again and the stage
// starts. A replan of another origin already pending is left as it is;
// the turn of next already pending is requeued, since its requeue failed.
func (r *planning) nextStage(ctx context.Context, t kernel.Task, repo kernel.Repo, revision int, next plans.Stage) error {
	if why, err := mainWait(ctx, r.store, t); err != nil || why != "" {
		return err
	}
	counts, closer, closed, err := r.personClosedIssue(ctx, t, repo)
	switch {
	case err != nil:
		return err
	case counts:
		return r.planHolder().EndDonePlan(ctx, t, closer)
	}
	step, pending, err := r.pendingReplan(ctx, t)
	switch {
	case err != nil:
		return err
	case pending && (step.Origin != kernel.ReplanStage || step.Stage != next.ID):
		return nil
	case !pending:
		wrote, err := r.timeline.AppendUnlessPending(ctx, t.ID, plans.StepReplan,
			map[string]any{"origin": kernel.ReplanStage, "revision": revision, "stage": next.ID}, replanClosers...)
		if err != nil || !wrote {
			return err
		}
		r.timeline.RecordRow(ctx, t.ID, kernel.EventStageStarted, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"stage": next.ID, "revision": revision})
	}
	return r.requeuePlan(ctx, t, closed)
}

// stageTurnFinding is the finding that opens the turn of stage id of plan
// p, issue: the stage's place, title and summary, and the work of the
// turn.
func stageTurnFinding(p plans.Plan, id string, issue int64) string {
	list := stageList(p)
	i := slices.IndexFunc(list, func(s plans.Stage) bool { return s.ID == id })
	if i < 0 {
		return fmt.Sprintf("This is the turn of stage %s of plan #%d, which the plan no longer holds: end the session.", id, issue)
	}
	return fmt.Sprintf("This is stage %d of %d of plan #%d, %s: %s The stages before it are done. Add, replace or retire the plan's criteria as this stage's work needs, or keep them; then the cards step cuts the stage's cards on the code as it is now.",
		i+1, len(list), issue, list[i].Title, cases.EndSentence(strings.TrimSpace(list[i].Summary)))
}

// recordStage is recordReplan of a stage turn's replan step: the cards of
// next's stage in filing order and the stages ahead, on plan p's issue
// once, then its filing row and the plan's replanned step, which ends the
// turn.
func (r *planning) recordStage(ctx context.Context, p kernel.Task, repo kernel.Repo, revision int, next plans.Plan, issues map[string]int64) error {
	var cards []int64
	var refs []string
	for _, c := range plans.PlanOrder(next, plans.PlanEdges(next)) {
		if c.Stage == next.Stage {
			cards = append(cards, issues[c.Key])
			refs = append(refs, fmt.Sprintf("#%d", issues[c.Key]))
		}
	}
	list, at := stageList(next), stageIndex(next, next.Stage)
	note := fmt.Sprintf("Stage %d of %d, %s, planned at revision %d: %s.", at+1, len(list), cmp.Or(list[at].Title, stageCell(next.Stage)), revision, strings.Join(refs, ", "))
	var ahead []string
	for _, s := range list[at+1:] {
		ahead = append(ahead, s.ID)
	}
	if len(ahead) > 0 {
		note += " Stages ahead: " + strings.Join(ahead, ", ") + "."
	} else {
		note += " It is the last stage."
	}
	if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, p.IssueNumber, r.untrusted(p, note)); err != nil {
		return fmt.Errorf("comment stage %s on #%d: %w", next.Stage, p.IssueNumber, err)
	}
	filing := metrics.PlanFilingFact{Plan: p.ID, Revision: revision, Origin: kernel.ReplanStage}
	if err := r.timeline.RecordFactRow(ctx, filing.Event(p.Repository, p.IssueNumber, map[string]any{"stage": at + 1})); err != nil {
		return fmt.Errorf("record the stage's row: %w", err)
	}
	if err := r.carryHumanVerdicts(ctx, p.ID, next); err != nil {
		return fmt.Errorf("carry the human verdicts to stage %s: %w", next.Stage, err)
	}
	detail := map[string]any{"revision": revision, "origin": kernel.ReplanStage, "stage": next.Stage, "cards": cards}
	if err := r.timeline.Append(ctx, p.ID, "replanned", detail); err != nil {
		return fmt.Errorf("record replanned: %w", err)
	}
	return nil
}

// carryHumanVerdicts writes on the integration card of the stage plan id
// cuts, by next, a human's met verdict of each human criterion that
// stands on the integration card of the stage before and that no card of
// next's stage cites: no gate judges a human criterion, and a stage whose
// work leaves it alone shows the human nothing new. A criterion a card
// of the stage cites is the human's to judge again.
func (r *planning) carryHumanVerdicts(ctx context.Context, id string, next plans.Plan) error {
	at := stageIndex(next, next.Stage)
	if at < 1 {
		return nil
	}
	before := next
	before.Stage = stageList(next)[at-1].ID
	cards, err := r.store.PlanCards(ctx, id)
	if err != nil {
		return err
	}
	from, ok := integrationCardOf(cards, before)
	to, onto := integrationCardOf(cards, next)
	if !ok || !onto {
		return nil
	}
	rows, err := r.store.CriteriaVerdicts(ctx, from.ID)
	if err != nil {
		return err
	}
	stage := next
	stage.Cards = stageCards(next)
	cited := citations(stage)
	by := map[string][]gateresults.CriterionVerdict{}
	for _, c := range next.Criteria {
		v, ok := StandingRow(rows, c)
		if c.Kind != plans.CriterionHuman || !ok || v.Source != CriteriaSourceApprover || v.Verdict != "met" || len(cited[c.ID]) > 0 {
			continue
		}
		by[v.DecidedBy] = append(by[v.DecidedBy], gateresults.CriterionVerdict{Criterion: c.ID, Verdict: v.Verdict, Evidence: v.Evidence, Kind: c.Kind})
	}
	for _, who := range slices.Sorted(maps.Keys(by)) {
		if err := r.store.PutCriteriaVerdicts(ctx, to.ID, CriteriaSourceApprover, who, by[who]); err != nil {
			return err
		}
	}
	return nil
}

// doneIssueCheck takes a close of done plan parent's issue: a close that
// counts (CloseCounts), by a person the webhook missed, ends the plan as
// EndDonePlan does, unless it is under a replan. It reads the issue, and
// once that is closed the plan's timeline and the closer's write access.
// A closed plan and one whose own group revert runs are left as they are.
func (r *planning) doneIssueCheck(ctx context.Context, parent string) {
	if err := r.endDoneIssue(ctx, parent); err != nil {
		log.Printf("plan %s: the close of its issue: %v", parent, err)
	}
}

// endDoneIssue is doneIssueCheck's work, its error the check's log line.
func (r *planning) endDoneIssue(ctx context.Context, parent string) error {
	t, repo, err := r.Task(ctx, parent)
	if err != nil || t.Status != "done" || r.planClosed(ctx, parent) {
		return err
	}
	if pause, paused, err := r.store.QueuePause(ctx, t.Repository); err != nil || paused && pause.Plan == t.ID {
		return err
	}
	counts, closer, _, err := r.personClosedIssue(ctx, t, repo)
	if err != nil || !counts || closer == r.forgejo.BotUser {
		return err
	}
	if _, pending, err := r.pendingReplan(ctx, t); err != nil || pending {
		return err
	}
	return r.planHolder().EndDonePlan(ctx, t, closer)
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
// have told, closer who. The issue of a repository Forgejo no longer has
// stands closed, by no one; a 404 on the issue alone may be a read the
// token lost or a repository mid-migration, and stays an error.
func (r *planning) personClosedIssue(ctx context.Context, t kernel.Task, repo kernel.Repo) (counts bool, closer string, closed bool, err error) {
	if t.IssueNumber == 0 {
		return false, "", false, nil
	}
	closer, _, err = r.forgejo.IssueClosedBy(ctx, repo.Owner, repo.Name, t.IssueNumber)
	if errors.Is(err, kube.ErrForgejoNotFound) {
		if _, rerr := r.forgejo.RepoDefaultBranch(ctx, repo.Owner, repo.Name); errors.Is(rerr, kube.ErrForgejoNotFound) {
			log.Printf("plan %s: the repository %s is gone: the plan ends with it", t.ID, repo)
			return true, "", true, nil
		}
	}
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

// LeavesStages tells whether plan id leaves stages: its newest revision has some
// ahead, or its running stage did not land. A plan without a revision leaves none.
func LeavesStages(ctx context.Context, store interface {
	planRevisions
	StageBranch(ctx context.Context, plan string) (StageBranch, bool, error)
}, id string) (bool, error) {
	if _, runs, err := store.StageBranch(ctx, id); err != nil || runs {
		return runs, err
	}
	rev, ok, err := store.PlanRevision(ctx, id, 0)
	if err != nil || !ok {
		return false, err
	}
	var p plans.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		return false, fmt.Errorf("plan %s revision %d: %w", id, rev.Revision, err)
	}
	return stageIndex(p, p.Stage) < len(stageList(p))-1, nil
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
	// a close by no one is an issue Forgejo no longer has: nothing to hold
	if !closed && closer != "" {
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
	return EndClosed(ctx, h.Store, h.Forgejo, t.ID, []string{"done"}, "", closer, h.Forgejo.BotUser)
}

// planHolder is the runner's hold of a done plan's issue.
func (r *planning) planHolder() PlanHolder {
	return PlanHolder{Store: r.store, Forgejo: r.forgejo, Timeline: r.timeline, Scrub: r.Scrub, Untrusted: r.untrusted}
}
