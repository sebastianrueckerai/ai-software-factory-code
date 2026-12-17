package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// gatesStore is the gates part's store: its SQL on the base's pool.
type gatesStore struct{ *storeBase }

func (s *gatesStore) PlanClosed(ctx context.Context, plan string) (time.Time, bool, error) {
	var at sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT min(at) FROM events WHERE task_id = $1 AND kind = 'plan_closed'`, plan).Scan(&at)
	return at.Time, at.Valid, err
}

// QueuedPlans are the issues of repository's plans with a card
// (Task.PlanCard) in the merge queue, in review and holding an entry,
// waiting in gate merge-queue, or waiting for its approval, which takes a
// turn again before the merge (versionQueueWaits): its merge would open
// the plan's group on main. A card merged by hand keeps its gate but has
// left the queue.
func (s *gatesStore) QueuedPlans(ctx context.Context, repository string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT p.issue_number FROM tasks c JOIN tasks p ON p.id = c.parent_task
		WHERE c.repository = $1 AND `+kernel.PlanCardRow+` AND c.plan_key IS NOT NULL AND c.status = 'in-review'
			AND (c.gate IN ($2, $3) OR EXISTS (SELECT 1 FROM merge_queue q WHERE q.task_id = c.id))
		ORDER BY 1`, repository, gateresults.GateMergeQueue, gateresults.GateApproval)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var issue int64
		if err := rows.Scan(&issue); err != nil {
			return nil, err
		}
		out = append(out, issue)
	}
	return out, rows.Err()
}

func (s *gatesStore) OpenGroups(ctx context.Context) (map[string][]gateresults.Group, error) {
	rows, err := s.db.QueryContext(ctx, `WITH merged AS (`+kernel.GroupOpenings+`)
		SELECT p.id, p.issue_number, p.repository, m.first_merge, COALESCE(p.plan_name, ''), p.objective
		FROM merged m JOIN tasks p ON p.id = m.plan
		WHERE NOT EXISTS (SELECT 1 FROM events WHERE task_id = p.id AND kind = 'plan_closed')
		ORDER BY m.first_merge NULLS FIRST, p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var open []gateresults.Group
	for rows.Next() {
		var g gateresults.Group
		var first sql.NullTime
		var p kernel.Task
		if err := rows.Scan(&g.Plan, &g.Issue, &g.Repository, &first, &p.PlanName, &p.Objective); err != nil {
			return nil, err
		}
		g.Name = planName(p)
		g.FirstMerge, g.Children = first.Time, map[string]int{}
		open = append(open, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string][]gateresults.Group{}
	if len(open) == 0 {
		return out, nil
	}
	plans := make([]string, len(open))
	byPlan := map[string]*gateresults.Group{}
	for i := range open {
		plans[i], byPlan[open[i].Plan] = open[i].Plan, &open[i]
	}
	// each key counts once, as its newest card: the end of its chain of
	// successors
	counts, err := s.db.QueryContext(ctx, `SELECT parent_task, status, count(*) FROM (
			SELECT DISTINCT ON (c.parent_task, c.plan_key) c.parent_task, c.status FROM tasks c
			WHERE c.parent_task = ANY($1) AND `+kernel.PlanCardRow+` AND c.plan_key IS NOT NULL ORDER BY c.parent_task, c.plan_key, c.created_at DESC, c.id DESC
		) k GROUP BY 1, 2`, plans)
	if err != nil {
		return nil, err
	}
	defer counts.Close()
	for counts.Next() {
		var plan, status string
		var n int
		if err := counts.Scan(&plan, &status, &n); err != nil {
			return nil, err
		}
		byPlan[plan].Children[status] = n
	}
	if err := counts.Err(); err != nil {
		return nil, err
	}
	for _, g := range open {
		out[g.Repository] = append(out[g.Repository], g)
	}
	return out, nil
}

func (s *gatesStore) PlanClosesToFinish(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, COALESCE(e.detail->>'words', '') FROM tasks t JOIN events e ON e.task_id = t.id AND e.kind = 'plan_closed'
		WHERE t.track = $1 AND e.at < now() - interval '1 minute'
			AND (t.status = 'failed' OR t.status = 'done' AND COALESCE(e.detail->>'words', '') <> '')`, policy.TrackPlan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, words string
		if err := rows.Scan(&id, &words); err != nil {
			return nil, err
		}
		out[id] = words
	}
	return out, rows.Err()
}

// PlanMerged says whether a card of plan holds an unreverted merge: the
// plan has an opening in GroupOpenings, as OpenGroups reads it.
func (s *gatesStore) PlanMerged(ctx context.Context, plan string) (bool, error) {
	var merged bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM (`+kernel.GroupOpenings+`) g WHERE g.plan = $1)`, plan).Scan(&merged)
	return merged, err
}

// PlansAwaitingCriteria are the plan cards done or failed, the plans the
// criteria gate can still run for, or closed after a run of the gate on
// main's head, which may have withdrawn their rows, without a plan_closed
// event, whose newest revision names criteria and no later round, which
// filed the integration card of that revision, and whose cards, each
// successor that carries a key among them, are all final or merged, by
// id.
func (s *gatesStore) PlansAwaitingCriteria(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.task_id FROM plan_revisions r JOIN tasks t ON t.id = r.task_id
		WHERE (t.status IN ('done', 'failed') OR t.status = 'closed' AND EXISTS (SELECT 1 FROM events
				WHERE task_id = r.task_id AND kind = 'criteria_gate_run' AND detail->>'pr' = '0'))
			AND r.revision = (SELECT max(revision) FROM plan_revisions WHERE task_id = r.task_id)
			AND jsonb_typeof(r.plan->'criteria') = 'array' AND r.plan->'criteria' <> '[]'::jsonb
			AND COALESCE(r.plan->'outline', '[]'::jsonb) IN ('[]'::jsonb, 'null'::jsonb)
			AND NOT EXISTS (SELECT 1 FROM events WHERE task_id = r.task_id AND kind = 'plan_closed')
			AND EXISTS (SELECT 1 FROM tasks i WHERE i.parent_task = r.task_id AND i.source = 'plan'
				AND i.plan_key IN (SELECT x->>'key' FROM jsonb_array_elements(r.plan->'cards') x WHERE x->>'role' = 'integration'))
			AND NOT EXISTS (SELECT 1 FROM tasks c WHERE c.parent_task = r.task_id AND `+kernel.PlanCardRow+` AND c.plan_key IS NOT NULL
				AND c.status NOT IN ('done', 'failed', 'closed', 'merged'))
		ORDER BY r.task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *gatesStore) PlansBetweenRounds(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.task_id FROM plan_revisions r JOIN tasks t ON t.id = r.task_id
		WHERE t.status IN ('done', 'closed')
			AND r.revision = (SELECT max(revision) FROM plan_revisions WHERE task_id = r.task_id)
			AND jsonb_typeof(r.plan->'outline') = 'array' AND r.plan->'outline' <> '[]'::jsonb
			AND NOT EXISTS (SELECT 1 FROM events WHERE task_id = r.task_id AND kind = 'plan_closed')
		ORDER BY r.task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// UnnamedOpenPlans are the open plans — plan-track tasks without a
// plan_closed event whose card did not fail or close — that hold no name
// yet, oldest first: the naming pass's queue. A done plan stays: the
// gateway serves a done card's review.
func (s *gatesStore) UnnamedOpenPlans(ctx context.Context) ([]kernel.Task, error) {
	candidates, err := s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks
		WHERE track = 'plan' AND COALESCE(plan_name, '') = '' AND status NOT IN ('failed', 'closed')
		ORDER BY created_at, issue_number, id`)
	if err != nil {
		return nil, err
	}
	var out []kernel.Task
	for _, t := range candidates {
		if _, closed, err := s.PlanClosed(ctx, t.ID); err != nil {
			return nil, err
		} else if closed {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// PutMergeReceipt stores the task's merge receipt; the first write
// stands (ON CONFLICT DO NOTHING), so a merge path that runs again — the
// merge queue, the merge webhook — writes nothing over the receipt it
// already wrote. It reports true only when this call stored the receipt.
func (s *gatesStore) PutMergeReceipt(ctx context.Context, taskID string, receipt MergeReceipt) (bool, error) {
	b, err := json.Marshal(receipt)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO merge_receipts (task_id, document) VALUES ($1, $2)
		ON CONFLICT (task_id) DO NOTHING`, taskID, string(b))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// MergeReceipt is the task's stored receipt; false when it has none.
func (s *gatesStore) MergeReceipt(ctx context.Context, taskID string) (MergeReceipt, bool, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, `SELECT document FROM merge_receipts WHERE task_id = $1`, taskID).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return MergeReceipt{}, false, nil
	}
	if err != nil {
		return MergeReceipt{}, false, err
	}
	var r MergeReceipt
	if err := json.Unmarshal(b, &r); err != nil {
		return MergeReceipt{}, false, err
	}
	return r, true, nil
}

// PutCriteriaVerdicts stores task's verdict rows of one source, each row
// over the row of the same criterion and source.
func (s *gatesStore) PutCriteriaVerdicts(ctx context.Context, taskID, source, by string, rows []gateresults.CriterionVerdict) error {
	return putCriteriaVerdicts(ctx, s.db, taskID, source, by, rows)
}

func (s *gatesStore) PutGateVerdicts(ctx context.Context, writer, taskID, source string, rows []gateresults.CriterionVerdict, drop []string) error {
	if len(rows) == 0 && len(drop) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if writer != "" {
		var ended bool
		if err := tx.QueryRowContext(ctx, `SELECT status IN ('done', 'failed', 'closed') AND NOT (status = 'done' AND merge_commit <> '')
			FROM tasks WHERE id = $1 FOR SHARE`, writer).Scan(&ended); err != nil {
			return err
		}
		if ended {
			return ErrCardEnded
		}
	}
	if err := putCriteriaVerdicts(ctx, tx, taskID, source, kernel.FactoryDecider, rows); err != nil {
		return err
	}
	if len(drop) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM criteria_verdicts WHERE task_id = $1 AND criterion_id = ANY($2) AND source <> $3`,
			taskID, drop, CriteriaSourceApprover); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ClosePlanWithWaivers writes what prepare decides and ends plan's pending
// criteria asks in one transaction under a lock on the plan's task row: a
// plan not at rest, or closed already, is refused (ErrNotDonePlan,
// ErrPlanClosed), and prepare reads the open criteria after the lock. The
// close check never sees the waivers without the close.
func (s *gatesStore) ClosePlanWithWaivers(ctx context.Context, plan, by string, prepare func(context.Context) (PlanClose, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	var status, track string
	switch err := tx.QueryRowContext(ctx, `SELECT status, COALESCE(track, '') FROM tasks WHERE id = $1 FOR UPDATE`, plan).Scan(&status, &track); {
	case errors.Is(err, sql.ErrNoRows):
		return kernel.ErrNotFound
	case err != nil:
		return err
	case !plans.ClosablePlan(kernel.Task{Track: track, Status: status}):
		return ErrNotDonePlan
	}
	var stands bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE task_id = $1 AND kind = $2)`, plan, kernel.EventPlanClosed).Scan(&stands); err != nil {
		return err
	}
	if stands {
		return ErrPlanClosed
	}
	pc, err := prepare(ctx)
	if err != nil {
		return err
	}
	if err := putCriteriaVerdicts(ctx, tx, pc.Home, CriteriaSourceApprover, by, pc.Waive); err != nil {
		return err
	}
	var e kernel.Event
	var inserted bool
	if pc.Closed != nil {
		if e, inserted, err = s.InsertEventTx(ctx, tx, *pc.Closed); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE approval_requests SET status = 'approved', decided_by = $2, decided_at = now(), decision_note = $3
		WHERE task_id = $1 AND kind IN ($4, $5) AND status = 'pending'`, plan, by, pc.Words, kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun); err != nil {
		return err
	}
	if !CaseLeftToAct(ctx) {
		if err := endRequestCase(ctx, tx, plan, kernel.ApprovalCriteria, "approved", by, pc.Words); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if inserted {
		s.Publish(e)
	}
	return nil
}

func (s *gatesStore) DeleteVerdictsButApprover(ctx context.Context, taskID, criterion string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM criteria_verdicts WHERE task_id = $1 AND criterion_id = $2 AND source <> $3`, taskID, criterion, CriteriaSourceApprover)
	return err
}

// CriteriaVerdicts are task's verdict rows, in criterion order.
func (s *gatesStore) CriteriaVerdicts(ctx context.Context, taskID string) ([]gateresults.CriterionVerdict, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT criterion_id, COALESCE(kind, ''), verdict, evidence, fix, source, COALESCE(decided_by, ''), created_at
		FROM criteria_verdicts WHERE task_id = $1 ORDER BY criterion_id, source`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []gateresults.CriterionVerdict
	for rows.Next() {
		var v gateresults.CriterionVerdict
		if err := rows.Scan(&v.Criterion, &v.Kind, &v.Verdict, &v.Evidence, &v.Fix, &v.Source, &v.DecidedBy, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CriteriaVerdictTasks are the tasks that carry verdict rows, the plans
// whose criteria the sweep judges.
func (s *gatesStore) CriteriaVerdictTasks(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT task_id FROM criteria_verdicts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// PlanCatches are plan task id's catches, revision, kind and idx order.
func (s *gatesStore) PlanCatches(ctx context.Context, id string) ([]PlanCatch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, revision, kind, finder, detail FROM plan_catches
		WHERE task_id = $1 ORDER BY revision, kind, idx`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanCatch
	for rows.Next() {
		var c PlanCatch
		if err := rows.Scan(&c.TaskID, &c.Revision, &c.Kind, &c.Finder, &c.Detail); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// planName is plan p's name: its short name, else its title.
func planName(p kernel.Task) string {
	return strings.TrimSpace(cmp.Or(p.PlanName, strings.TrimRight(brief.CardTitle(p), ".?! ")))
}

const CriteriaSourceApprover = "approver"

func putCriteriaVerdicts(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, taskID, source, by string, rows []gateresults.CriterionVerdict) error {
	if len(rows) == 0 {
		return nil
	}
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO criteria_verdicts (task_id, criterion_id, kind, verdict, evidence, fix, source, decided_by)
		SELECT $1, (v->>'criterion'), COALESCE(v->>'kind', ''), COALESCE(v->>'verdict', ''), COALESCE(v->>'evidence', ''), COALESCE(v->>'fix', ''), $2, $3
		FROM jsonb_array_elements($4::jsonb) AS a(v)
		ON CONFLICT (task_id, criterion_id, source) DO UPDATE SET verdict = EXCLUDED.verdict, evidence = EXCLUDED.evidence,
			fix = EXCLUDED.fix, decided_by = EXCLUDED.decided_by, created_at = now()`,
		taskID, source, by, string(b))
	return err
}

// ErrCardEnded refuses the rows of a gate run on the pull request of a
// card that ended undelivered: closed, failed, or done with nothing
// merged, as an attempt still running after a human closed the card. It
// is terminal: a retry would run the proofs pod again to the same refusal.
var ErrCardEnded = activityio.TerminalError("the card ended undelivered: its gate run writes no row")

// ErrNotDonePlan refuses a close of a card that is not a plan at rest
// (done, failed or closed).
var ErrNotDonePlan = errors.New("the card is not a plan at rest")

// ErrPlanClosed refuses a close of a plan whose plan_closed row stands.
var ErrPlanClosed = errors.New("the plan is closed already")
