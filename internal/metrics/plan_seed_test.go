package metrics_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func dInsert(t *testing.T, s *factoryd.PGStore, task kernel.Task) {
	t.Helper()
	task.Objective = "the divide panels' fixture"
	task.Kind, task.Track, task.BudgetEUR = "agent", "direct", 5
	if err := s.InsertTask(context.Background(), task, ""); err != nil {
		t.Fatal(err)
	}
}

// dPlan inserts a done plan task.
func dPlan(t *testing.T, s *factoryd.PGStore, id, repo string, issue int64) {
	t.Helper()
	dInsert(t, s, kernel.Task{ID: id, Status: "done", Repository: repo, Source: "api", IssueNumber: issue})
	dExec(t, s, `UPDATE tasks SET track = $2 WHERE id = $1`, id, policy.TrackPlan)
}

// dPlanChild inserts a card a plan filed: source plan, parent the plan, no plan key.
func dPlanChild(t *testing.T, s *factoryd.PGStore, id, plan, repo string, issue int64) {
	t.Helper()
	dInsert(t, s, kernel.Task{ID: id, Status: "done", Repository: repo, Source: kernel.SourcePlan, Parent: plan, IssueNumber: issue})
}

func dClosed(t *testing.T, s *factoryd.PGStore, plan, repo string, at time.Time) {
	t.Helper()
	dRecord(t, s, kernel.Event{Repository: repo, TaskID: plan, Kind: kernel.EventPlanClosed,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"criteria": 3}}, at)
}

// dRawReplan records a plan_replanned row exactly as detail says, without an identity.
func dRawReplan(t *testing.T, s *factoryd.PGStore, plan, repo string, issue int64, detail map[string]any, at time.Time) int64 {
	t.Helper()
	return dRecord(t, s, kernel.Event{Repository: repo, TaskID: plan, IssueNumber: issue, Kind: kernel.EventPlanReplanned,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: detail}, at)
}

// dFiling records a canonical filing row: revision-level when card is 0, a card's own otherwise.
func dFiling(t *testing.T, s *factoryd.PGStore, plan, repo string, revision int, origin string, card int64, key string, extra map[string]any, at time.Time) int64 {
	t.Helper()
	return dRecord(t, s, metrics.PlanFilingFact{Plan: plan, Revision: revision, Origin: origin, Card: card, Key: key}.Event(repo, 1, extra), at)
}

func dPlanRevision(t *testing.T, s *factoryd.PGStore, plan string, revision, round int, created time.Time) {
	t.Helper()
	dExec(t, s, `INSERT INTO plan_revisions (task_id, revision, plan, sha256, created_at) VALUES ($1, $2, $3, $4, $5)`,
		plan, revision, fmt.Sprintf(`{"round": %d}`, round), fmt.Sprintf("sha-%s-%d", plan, revision), created)
}
