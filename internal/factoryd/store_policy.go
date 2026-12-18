package factoryd

import (
	"context"
	"log"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// policyStore holds the configuration versions, the holds and the cost
// ledger: its SQL on the base's pool.
type policyStore struct {
	*storeBase
	// CreditRates holds the plan's credit rate of each deployment
	// (policy.PriceBook); nil derives no credits.
	CreditRates interface {
		CreditRateOf(ctx context.Context, deployment string) (policy.CreditRate, bool, error)
	}
}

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

// Costs is the ledger's days from from to to, both included
// (policy.LedgerCosts).
func (s *policyStore) Costs(ctx context.Context, from, to time.Time) (policy.Costs, error) {
	return policy.LedgerCosts(ctx, s.db, from, to)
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

// CallTotals sums the tasks' audit call rows — their tokens and modeled
// pay-as-you-go cost to date, and the credits the GLM Coding Plan derives
// from the tokens of each deployment that answered — in one query, with
// no stored aggregate. Credits are computed here, at read
// time, never stored (roadmap 206); a deployment LiteLLM's model_info
// sets no rate for contributes its tokens and cost but no credits. A task without
// call rows is absent from the answer.
func (s *policyStore) CallTotals(ctx context.Context, tasks []string) (map[string]policy.CallTotals, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, deployment, sum(prompt_tokens), sum(cached_tokens), sum(output_tokens), COALESCE(sum(call_cost_eur), 0)::float8
		 FROM audit WHERE task_id = ANY($1) GROUP BY task_id, deployment`, tasks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := map[string]policy.CallTotals{}
	for rows.Next() {
		var id, deployment string
		var t policy.CallTotals
		if err := rows.Scan(&id, &deployment, &t.Prompt, &t.Cached, &t.Output, &t.ModeledEUR); err != nil {
			return nil, err
		}
		if s.CreditRates != nil {
			rate, ok, err := s.CreditRates.CreditRateOf(ctx, deployment)
			if err != nil {
				log.Printf("call totals: no credit rate of %s, so no credits: %v", deployment, err)
			} else if ok {
				t.Credits = rate.Credits(t.Prompt, t.Cached, t.Output)
			}
		}
		sum := totals[id]
		sum.Prompt, sum.Cached, sum.Output = sum.Prompt+t.Prompt, sum.Cached+t.Cached, sum.Output+t.Output
		sum.ModeledEUR, sum.Credits = sum.ModeledEUR+t.ModeledEUR, sum.Credits+t.Credits
		totals[id] = sum
	}
	return totals, rows.Err()
}
