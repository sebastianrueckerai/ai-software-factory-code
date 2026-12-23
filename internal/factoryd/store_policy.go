package factoryd

import (
	"context"
	"database/sql"
	"math"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// policyStore holds the configuration versions, the holds and the cost
// ledger: its SQL on the base's pool.
type policyStore struct{ *storeBase }

// RecordPolicy is PolicyStore.RecordPolicy (policy.Record): tree stored
// under commit unless known, then activated.
func (s *policyStore) RecordPolicy(ctx context.Context, commit string, tree policy.Tree) (policy.Version, bool, error) {
	return policy.Record(ctx, s.db, commit, tree)
}

// PolicyVersion is version id (policy.VersionByID), the one a task
// pinned.
func (s *policyStore) PolicyVersion(ctx context.Context, id int64) (policy.Version, bool, error) {
	return policy.VersionByID(ctx, s.db, id)
}

// CurrentPolicy is the version in force (policy.Current), false when
// none was ever loaded.
func (s *policyStore) CurrentPolicy(ctx context.Context) (policy.Version, bool, error) {
	return policy.Current(ctx, s.db)
}

// CheckinSpent is what the ledger booked for card's check-in calls since
// since: the rows of the conversations on the card itself, not the ones a
// case judges.
func (s *policyStore) CheckinSpent(ctx context.Context, card string, since time.Time) (float64, error) {
	var eur float64
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(sum(eur), 0)::float8 FROM ledger WHERE card = $1 AND case_id = 0 AND split_part(ref, '/', 1) = $2 AND created_at >= $3`,
		card, policy.PurposeCheckin, since).Scan(&eur)
	return eur, err
}

// Costs is the ledger's days from from to to, both included
// (policy.LedgerCosts).
func (s *policyStore) Costs(ctx context.Context, from, to time.Time) (policy.Costs, error) {
	return policy.LedgerCosts(ctx, s.db, from, to)
}

// TaskLines is task taskID's spend by ledger kind and ref
// (policy.TaskLines).
func (s *policyStore) TaskLines(ctx context.Context, taskID string) ([]policy.CostLine, error) {
	return policy.TaskLines(ctx, s.db, taskID)
}

// Enforced is the spend the caps count at at, the board's figures
// against the day, month and premium caps (policy.LedgerEnforced).
func (s *policyStore) Enforced(ctx context.Context, at time.Time) (policy.Enforced, error) {
	return policy.LedgerEnforced(ctx, s.db, at)
}

// ResetCap restarts cap's count for login (policy.ResetCap): the day's
// and the month's with repository "", a project's with its repository,
// when seen is the newest reset of the cap in its period, 0 for none.
func (s *policyStore) ResetCap(ctx context.Context, cap, repository, login string, seen int64) (policy.CapReset, error) {
	return policy.ResetCap(ctx, s.db, cap, repository, login, seen, time.Now())
}

// CapResets are the resets with at in [from, to), newest first
// (policy.CapResets).
func (s *policyStore) CapResets(ctx context.Context, from, to time.Time) ([]policy.CapReset, error) {
	return policy.CapResets(ctx, s.db, from, to)
}

// NewestCapReset is the newest reset of cap, of repository for a
// project's ("" for the day's and the month's), in the cap's UTC period of
// at (policy.NewestCapReset); nil without one.
func (s *policyStore) NewestCapReset(ctx context.Context, cap, repository string, at time.Time) (*policy.CapReset, error) {
	return policy.NewestCapReset(ctx, s.db, cap, repository, at)
}

// ModelCalls are task taskID's model calls, oldest first
// (policy.ModelCalls).
func (s *policyStore) ModelCalls(ctx context.Context, taskID string) ([]policy.ModelCall, error) {
	return policy.ModelCalls(ctx, s.db, taskID)
}

// Free is the headroom the gateway fits a task's next call into
// (policy.ReadFree): the task's own and its outstanding holds, and the
// free task, day, month and project headroom under r's caps.
func (s *policyStore) Free(ctx context.Context, r policy.HoldRequest, at time.Time) (policy.TaskFree, policy.Free, error) {
	return policy.ReadFree(ctx, s.db, r, at)
}

// CalibrateEstimate is model call r calibrated for an estimate of calls
// not yet made, and the ref's mean output (policy.CalibrateEstimate).
func (s *policyStore) CalibrateEstimate(ctx context.Context, r policy.HoldRequest) (policy.HoldRequest, int, error) {
	return policy.CalibrateEstimate(ctx, s.db, r)
}

// Opening is how the task's own newest sessions opened on ref
// (policy.ReadOpening).
func (s *policyStore) Opening(ctx context.Context, taskID, ref string) (policy.Opening, error) {
	return policy.ReadOpening(ctx, s.db, taskID, ref)
}

// CallTotals sums the tasks' audit call rows, their tokens and modeled
// pay-as-you-go cost to date, in one query, with no stored aggregate
// (roadmap 206). A task without call rows is absent from the answer.
func (s *policyStore) CallTotals(ctx context.Context, tasks []string) (map[string]policy.CallTotals, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, sum(prompt_tokens), sum(cached_tokens), sum(output_tokens), COALESCE(sum(call_cost_eur), 0)::float8
		 FROM audit WHERE task_id = ANY($1) GROUP BY task_id`, tasks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := map[string]policy.CallTotals{}
	for rows.Next() {
		var id string
		var t policy.CallTotals
		if err := rows.Scan(&id, &t.Prompt, &t.Cached, &t.Output, &t.ModeledEUR); err != nil {
			return nil, err
		}
		totals[id] = t
	}
	return totals, rows.Err()
}

// AccountLine is one line of a plan's account: its stage ("" for the
// total, or for the one stage of a plan filed without stages), the EUR
// booked on its tasks, spent on their cases and on their check-ins, the
// sessions that made a call, the cards filed and done, and of EUR the
// parts the project's chat pays: CaseEUR, the steps of their cases, and
// CheckinEUR, their check-ins outside a case.
type AccountLine struct {
	Stage                    string
	EUR, CaseEUR, CheckinEUR float64
	Sessions                 int
	Filed, Done              int
}

// PlanAccount is a plan's account: a line per stage in build order, each
// to the cent, and the total, their sum. No guard reads it.
type PlanAccount struct {
	Stages []AccountLine
	Total  AccountLine
}

// PlanAccount is plan's account by the stages of p, its newest revision,
// in one query with no stored aggregate. It holds the ledger rows of the
// plan's card, of each card it filed and its successors, of its prover and
// of every helper task under them, the cost of the case steps on those
// tasks, and the ledger rows of their check-ins outside a case, which name
// the task in card. A card's rows count in the stage its key is stamped with
// in p; every other row in the stage window it fell in: the first stage
// from the plan's start, each later one from its stage_started row; a
// row of a stage p no longer holds opens no window. A key p no longer
// holds counts in the window its card was filed in.
func (s *policyStore) PlanAccount(ctx context.Context, plan string, p plans.Plan) (PlanAccount, error) {
	list := stageList(p)
	var ids, keys, stamps []string
	for _, st := range list {
		ids = append(ids, st.ID)
	}
	for _, c := range p.Cards {
		keys, stamps = append(keys, c.Key), append(stamps, c.Stage)
	}
	rows, err := s.db.QueryContext(ctx, `WITH windows AS (
			SELECT stage, at AS since, lead(at) OVER (ORDER BY at) AS till FROM (
				SELECT $4::text AS stage, '-infinity'::timestamptz AS at
				UNION ALL SELECT detail->>'stage', at FROM events WHERE task_id = $1 AND kind = $5 AND detail->>'stage' = ANY($6)) s),
		stamps AS (SELECT * FROM unnest($2::text[], $3::text[]) AS m(key, stage)),
		tree AS (
			SELECT id, NULL::text AS key, NULL::timestamptz AS filed FROM tasks WHERE id = $1
			UNION ALL SELECT id, plan_key, CASE WHEN plan_key IS NOT NULL THEN created_at END FROM tasks WHERE parent_task = $1
			UNION ALL SELECT g.id, c.plan_key, CASE WHEN c.plan_key IS NOT NULL THEN c.created_at END
				FROM tasks g JOIN tasks c ON c.id = g.parent_task WHERE c.parent_task = $1),
		spent AS (
			SELECT t.key, COALESCE(t.filed, l.created_at) AS at, l.eur, 0::numeric AS case_eur, 0::numeric AS checkin_eur, l.session, 0 AS filed, 0 AS done
				FROM ledger l JOIN tree t ON t.id = l.task_id
			UNION ALL SELECT t.key, COALESCE(t.filed, st.started_at), st.cost_eur, st.cost_eur, 0, '', 0, 0
				FROM case_steps st JOIN cases c ON c.id = st.case_id JOIN tree t ON t.id = c.task_id
			UNION ALL SELECT t.key, COALESCE(t.filed, l.created_at), l.eur, 0, l.eur, '', 0, 0
				FROM ledger l JOIN tree t ON t.id = l.card WHERE l.card <> '' AND l.case_id = 0 AND split_part(l.ref, '/', 1) = $7
			UNION ALL SELECT plan_key, min(created_at), 0, 0, 0, '', 1, CASE WHEN bool_or(status = 'done') THEN 1 ELSE 0 END
				FROM tasks WHERE parent_task = $1 AND plan_key IS NOT NULL GROUP BY plan_key)
		SELECT COALESCE(m.stage, w.stage) AS stage, GROUPING(COALESCE(m.stage, w.stage)) = 1,
			COALESCE(sum(x.eur), 0)::float8, COALESCE(sum(x.case_eur), 0)::float8, COALESCE(sum(x.checkin_eur), 0)::float8,
			count(DISTINCT x.session) FILTER (WHERE x.session <> ''), COALESCE(sum(x.filed), 0), COALESCE(sum(x.done), 0)
		FROM spent x LEFT JOIN stamps m ON m.key = x.key
			JOIN windows w ON x.at >= w.since AND (w.till IS NULL OR x.at < w.till)
		GROUP BY ROLLUP(COALESCE(m.stage, w.stage))`,
		plan, keys, stamps, list[0].ID, kernel.EventStageStarted, ids, policy.PurposeCheckin)
	if err != nil {
		return PlanAccount{}, err
	}
	defer rows.Close()
	by := map[string]AccountLine{}
	var a PlanAccount
	for rows.Next() {
		var l AccountLine
		var stage sql.NullString
		var total bool
		if err := rows.Scan(&stage, &total, &l.EUR, &l.CaseEUR, &l.CheckinEUR, &l.Sessions, &l.Filed, &l.Done); err != nil {
			return PlanAccount{}, err
		}
		if total {
			a.Total = l
			continue
		}
		l.Stage = stage.String
		by[l.Stage] = l
	}
	if err := rows.Err(); err != nil {
		return PlanAccount{}, err
	}
	if len(list) > 1 {
		a.Total.EUR, a.Total.CaseEUR, a.Total.CheckinEUR = 0, 0, 0
		for _, st := range list {
			l := by[st.ID]
			l.Stage, l.EUR, l.CaseEUR, l.CheckinEUR = st.ID, cents(l.EUR), cents(l.CaseEUR), cents(l.CheckinEUR)
			a.Total.EUR, a.Total.CaseEUR, a.Total.CheckinEUR = a.Total.EUR+l.EUR, a.Total.CaseEUR+l.CaseEUR, a.Total.CheckinEUR+l.CheckinEUR
			a.Stages = append(a.Stages, l)
		}
	}
	return a, nil
}

// cents is eur to the cent, so the stage lines sum to the total they show.
func cents(eur float64) float64 { return math.Round(eur*100) / 100 }
