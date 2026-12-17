package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// digestStore is the digest part's store: its SQL on the base's pool.
type digestStore struct {
	*storeBase
	*planningStore
	*workflowStore
}

func (s *digestStore) CardBrief(ctx context.Context, taskID string) (CardBrief, error) {
	return ReadCardBrief(ctx, s, taskID)
}

// CaseDesk reads repository's CaseDesk.
func (s *digestStore) CaseDesk(ctx context.Context, repository string) (CaseDesk, error) {
	var d CaseDesk
	var err error
	if d.Cases, err = s.OpenCasesIn(ctx, repository); err != nil {
		return d, err
	}
	if d.Asks, err = s.caseAsks(ctx, repository); err != nil {
		return d, err
	}
	return d, s.caseAnalyses(ctx, repository, d.Asks)
}

// caseAnalyses adds to asks the project agent's newest analysis of each
// live case of repository, one recorded on its card since the case opened
// that names the case by its id (AttachAnalysis).
func (s *digestStore) caseAnalyses(ctx context.Context, repository string, asks map[int64]cases.CaseAsk) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (c.id) c.id, e.detail
		FROM cases c JOIN events e ON e.task_id = c.task_id AND e.kind = $2 AND e.at >= c.opened_at
		AND e.detail->>'case_id' = c.id::text
		WHERE c.repository = $1 AND c.`+cases.CaseLive+` ORDER BY c.id, e.id DESC`, repository, kernel.EventAnalysisAttached)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		var detail map[string]any
		if err := json.Unmarshal(raw, &detail); err != nil {
			return err
		}
		a := asks[id]
		a.Analysis = AnalysisLine(detail)
		asks[id] = a
	}
	return rows.Err()
}

// caseAsks are the newest question_asked of each live case of repository,
// by case id: every ask names the case it opened or went to.
func (s *digestStore) caseAsks(ctx context.Context, repository string) (map[int64]cases.CaseAsk, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (c.id) c.id, e.at, e.detail
		FROM cases c JOIN events e ON e.task_id = c.task_id AND e.kind = $2
		AND e.detail->>'case_id' = c.id::text
		WHERE c.repository = $1 AND c.`+cases.CaseLive+` ORDER BY c.id, e.id DESC`, repository, kernel.EventQuestionAsked)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	asks := map[int64]cases.CaseAsk{}
	for rows.Next() {
		var id int64
		var a cases.CaseAsk
		var detail []byte
		if err := rows.Scan(&id, &a.At, &detail); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(detail, &a.Detail); err != nil {
			return nil, err
		}
		asks[id] = a
	}
	return asks, rows.Err()
}

// BriefReads are the store's reads a card's brief is built from.
type BriefReads interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	Dependencies(ctx context.Context, id string) ([]plans.Dependency, error)
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
	PlanCards(ctx context.Context, plan string) ([]kernel.Task, error)
	PlanQuestions(ctx context.Context, id string, revision int) ([]plans.PlanQuestion, error)
}

// ReadCardBrief is card id's brief, every store's CardBrief: the stored
// text, the cards it depends on that the store holds, and the plan its
// parent chain reaches (cardPlan) at its newest revision, each card of
// the plan read through the successors it was cut into.
func ReadCardBrief(ctx context.Context, s BriefReads, id string) (CardBrief, error) {
	t, ok, err := s.Task(ctx, id)
	switch {
	case err != nil:
		return CardBrief{}, err
	case !ok:
		return CardBrief{}, fmt.Errorf("card %s: %w", id, kernel.ErrNotFound)
	}
	b := CardBrief{Text: storedBrief(t)}
	deps, err := s.Dependencies(ctx, id)
	if err != nil {
		return CardBrief{}, fmt.Errorf("the dependencies of %s: %w", id, err)
	}
	for _, d := range deps {
		dep, found, err := s.Task(ctx, d.TaskID)
		if err != nil {
			return CardBrief{}, fmt.Errorf("dependency %s of %s: %w", d.TaskID, id, err)
		}
		if !found {
			continue
		}
		ref := CardRef{Issue: int(d.Issue), Title: brief.CardTitle(dep), State: d.Status}
		b.DependsOn = append(b.DependsOn, ref)
		if summary := strings.TrimSpace(sanitize.Inbound(dep.AgentSummary)); summary != "" && (d.Status == "done" || d.Status == "merged") {
			b.Delivered = append(b.Delivered, DeliveredCard{Card: ref, Summary: summary})
		}
	}
	plan, p, revision, err := cardPlan(ctx, s, t)
	if err != nil || plan.ID == "" {
		return b, err
	}
	if b.Plan, err = planOfBrief(ctx, s, t, plan, p, revision, &b); err != nil {
		return CardBrief{}, err
	}
	return b, nil
}

// PlanCardRefs are plan p's cards, plan task plan's, in filing order: each
// the card its key filed, read through the successors it was cut into, or
// its title alone while none is filed.
func PlanCardRefs(ctx context.Context, s BriefReads, plan kernel.Task, p plans.Plan) ([]CardRef, error) {
	rows, err := s.PlanCards(ctx, plan.ID)
	if err != nil {
		return nil, fmt.Errorf("the cards of plan %s: %w", plan.ID, err)
	}
	var out []CardRef
	for _, c := range p.FilingOrder() {
		ref := CardRef{Title: c.Title}
		if row := slices.IndexFunc(rows, func(r kernel.Task) bool { return r.PlanKey == c.Key }); row >= 0 {
			end, ok, err := ThroughSuccessors(ctx, s, rows[row])
			if err != nil {
				return nil, err
			}
			if !ok {
				end = rows[row]
			}
			ref = CardRef{Issue: int(end.IssueNumber), Title: brief.CardTitle(end), State: end.Status}
		}
		out = append(out, ref)
	}
	return out, nil
}

// planOfBrief is plan p, at revision of plan task plan, as card t reads it,
// t's acceptance items and their criteria set on b.
func planOfBrief(ctx context.Context, s BriefReads, t, plan kernel.Task, p plans.Plan, revision int, b *CardBrief) (*BriefPlan, error) {
	bp := &BriefPlan{Task: plan.ID, Issue: int(plan.IssueNumber), Name: cmp.Or(plan.PlanName, brief.CardTitle(plan)), Key: t.PlanKey,
		Summary: strings.TrimSpace(p.Summary), Brief: storedBrief(plan)}
	if p.Spec != nil {
		bp.Outcome, bp.Glossary = strings.TrimSpace(p.Spec.Outcome), p.Spec.Glossary
	}
	order := p.FilingOrder()
	bp.Of = len(order)
	var err error
	if bp.Cards, err = PlanCardRefs(ctx, s, plan, p); err != nil {
		return nil, err
	}
	for i, c := range order {
		if t.PlanKey == "" || c.Key != t.PlanKey {
			continue
		}
		bp.Index, bp.Role, bp.Section, b.Acceptance = i+1, c.Role, c.Section, c.Acceptance
		for _, k := range p.Criteria {
			if slices.ContainsFunc(c.Acceptance, func(it plans.PlanItem) bool { return it.Criterion == k.ID }) {
				b.Criteria = append(b.Criteria, k)
			}
		}
		for _, f := range c.FollowUps {
			if j := slices.IndexFunc(order, func(o plans.PlanCard) bool { return o.Key == f.Card }); j >= 0 {
				bp.FollowUps = append(bp.FollowUps, FollowUpRef{What: strings.TrimSpace(f.What), Card: bp.Cards[j]})
			}
		}
	}
	for j, o := range order {
		for _, f := range o.FollowUps {
			if t.PlanKey != "" && f.Card == t.PlanKey && o.Key != t.PlanKey {
				bp.LeftHere = append(bp.LeftHere, FollowUpRef{What: strings.TrimSpace(f.What), Card: bp.Cards[j]})
			}
		}
	}
	for rev := 0; rev <= revision; rev++ {
		qs, err := s.PlanQuestions(ctx, plan.ID, rev)
		if err != nil {
			return nil, fmt.Errorf("the questions of plan %s revision %d: %w", plan.ID, rev, err)
		}
		for _, q := range qs {
			a := AnsweredQuestion{Question: strings.TrimSpace(q.Text), Answer: strings.TrimSpace(q.Reply())}
			if q.Kind != plans.QuestionConfirmation && q.Answered() && !slices.Contains(bp.Answers, a) {
				bp.Answers = append(bp.Answers, a)
			}
		}
	}
	return bp, nil
}

// cardPlan is the plan card t belongs to, none (a zero plan task) for a
// card of no plan: the first task up its parent chain that holds a plan,
// and that plan at its newest revision with the revision's number. So a
// successor, a retry's replacement, a hand-over and a card a plan's card
// delegated belong to the plan their card does. A report task is a step
// of its parent card, whose guide carries what its job reads of a plan,
// and belongs to none; nor does a plan itself, whatever its parent.
func cardPlan(ctx context.Context, s interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
}, t kernel.Task) (plan kernel.Task, p plans.Plan, revision int, err error) {
	if kernel.IsReport(t) || t.Track == policy.TrackPlan {
		return kernel.Task{}, plans.Plan{}, 0, nil
	}
	seen := map[string]bool{t.ID: true}
	for id := t.Parent; id != "" && !seen[id]; id = plan.Parent {
		seen[id] = true
		var ok bool
		if plan, ok, err = s.Task(ctx, id); err != nil || !ok {
			return kernel.Task{}, plans.Plan{}, 0, err
		}
		rev, has, err := s.PlanRevision(ctx, id, 0)
		if err != nil {
			return kernel.Task{}, plans.Plan{}, 0, err
		}
		if has {
			p, err = revisionPlan(rev)
			return plan, p, rev.Revision, err
		}
	}
	return kernel.Task{}, plans.Plan{}, 0, nil
}

// storedBrief is t's brief as the store holds it: its title, why line and
// summary, and its full text without the lines the intake reads into the
// card's fields (briefBody).
func storedBrief(t kernel.Task) brief.Text {
	_, body, _ := strings.Cut(t.Objective, "\n\n")
	return brief.Text{Title: brief.CardTitle(t), Why: strings.TrimSpace(t.Why), Summary: strings.TrimSpace(t.Summary), Body: briefBody(body)}
}

// CaseDesk is what a board read needs of one repository's cases: its live
// cases, oldest first, and the newest ask of each, read in two queries
// however many cards wait.
type CaseDesk struct {
	Cases []cases.Case
	Asks  map[int64]cases.CaseAsk
}

// AnalysisLine is an analysis_attached row's words as the card shows
// them: what the project agent found, and what it recommends.
func AnalysisLine(detail map[string]any) string {
	found, _ := detail["found"].(string)
	line := "The project agent found: " + strings.TrimSpace(found)
	if rec, _ := detail["recommendation"].(string); strings.TrimSpace(rec) != "" {
		line += "\n\nIt recommends: " + strings.TrimSpace(rec)
	}
	return line
}

// revisionPlan is the plan revision rev holds; a revision that does not
// read as one is a terminal error.
func revisionPlan(rev plans.PlanRevision) (plans.Plan, error) {
	var p plans.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		return plans.Plan{}, activityio.TerminalError("plan %s revision %d: %v", rev.TaskID, rev.Revision, err)
	}
	return p, nil
}

// briefBody is a card's full text as its brief carries it: without its
// card block.
func briefBody(body string) string {
	_, rest, _ := alerts.ParseCard(body)
	return rest
}
