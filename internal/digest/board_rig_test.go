package digest_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// boardBoard is a world for the board digest: sf/app with work_in_progress 3, the month cap 600 and
// the day cap 150 EUR. The runner's clock is the real one, so the board's fixtures sit at exact
// durations before base, taken once: an age then reads as its duration however long the test runs.
type boardBoard struct {
	*digestWorld
	base time.Time
}

func newU5Board(t *testing.T, change func(*policy.ProjectConfig)) *boardBoard {
	t.Helper()
	b := &boardBoard{digestWorld: bareDigest(t, 0), base: time.Now().UTC()}
	b.setTree(func(tr *policy.Tree) {
		p := tr.Projects["app"]
		p.WorkInProgress = 3
		if change != nil {
			change(&p)
		}
		tr.Projects["app"] = p
		tr.Document.Budget.MonthEUR, tr.Document.Budget.DayEUR = 600, 150
	})
	return b
}

// ago is d before base.
func (b *boardBoard) ago(d time.Duration) time.Time { return b.base.Add(-d) }

// boardCard files an agent card of sf/app with budget 5, m minutes into the day before base.
func (b *boardBoard) boardCard(id string, issue int64, status, gate string, m int, change func(*kernel.Task)) {
	b.t.Helper()
	t := kernel.Task{ID: id, Kind: "agent", Repository: "sf/app", IssueNumber: issue, Status: status, Gate: gate, BudgetEUR: 5,
		CreatedAt: b.base.Add(-24*time.Hour + time.Duration(m)*time.Minute)}
	if change != nil {
		change(&t)
	}
	b.task(t)
}

// boardChild makes a card plan t1344's card under key.
func boardChild(key string) func(*kernel.Task) {
	return func(t *kernel.Task) { t.Source, t.Parent, t.PlanKey = factoryd.SourcePlan, "t1344", key }
}

// boardPlan files plan card t1344 named name, with revision plan.
func (b *boardBoard) boardPlan(name string, plan any) {
	b.t.Helper()
	b.boardPlanCard("t1344", 1344, name, 0)
	if _, err := b.pg.AddPlanRevision(b.t.Context(), "t1344", mustJSON(plan), "r1"); err != nil {
		b.t.Fatal(err)
	}
}

// boardPlanCard files done plan card id of the issue named name, m minutes into the day before base.
func (b *boardBoard) boardPlanCard(id string, issue int64, name string, m int) {
	b.t.Helper()
	b.boardCard(id, issue, "done", "", m, func(t *kernel.Task) { t.Track = policy.TrackPlan })
	if err := b.pg.SetPlanName(b.t.Context(), id, name); err != nil {
		b.t.Fatal(err)
	}
}

// boardMoved records card id's move to status and gate ago before base.
func (b *boardBoard) boardMoved(id, status, gate string, ago time.Duration) {
	b.t.Helper()
	if _, err := b.pg.Record(b.t.Context(), kernel.Event{At: b.ago(ago), Repository: "sf/app", TaskID: id, Kind: factoryd.EventTaskStatus,
		Actor: factoryd.FactoryDecider, Detail: map[string]any{"status": status, "gate": gate}}); err != nil {
		b.t.Fatal(err)
	}
}

// boardLine appends a timeline line of card id ago before base.
func (b *boardBoard) boardLine(id string, ago time.Duration, step string, detail map[string]any) {
	b.t.Helper()
	b.lineOf(id, b.ago(ago), step, detail)
}

// boardQueued stores reason as admit's refusal of queued card id, first given ago before base.
func (b *boardBoard) boardQueued(id, reason string, ago time.Duration) {
	b.t.Helper()
	if err := b.pg.SetQueueReason(b.t.Context(), id, reason, b.ago(ago)); err != nil {
		b.t.Fatal(err)
	}
}

func (b *boardBoard) boardDigestOf() factoryd.BoardDigest {
	b.t.Helper()
	d, err := b.r.BoardDigest(b.t.Context(), "sf/app")
	if err != nil {
		b.t.Fatalf("BoardDigest: %v", err)
	}
	return d
}

// boardLedger books eur of a model call of card id ago before base.
func (b *boardBoard) boardLedger(id string, ago time.Duration, eur float64) {
	b.t.Helper()
	exec(b.t, b.pg, `INSERT INTO ledger (task_id, kind, ref, eur, created_at, day) VALUES ($1, 'model', 'small', $2, $3, ($3::timestamptz AT TIME ZONE 'UTC')::date)`,
		id, eur, b.ago(ago))
}

// boardProverPlan is a plan owing three proofs of its own: two test criteria, a judgement and an
// invariant, of which the invariant needs none.
func boardProverPlan() factoryd.Plan {
	return factoryd.Plan{
		Spec:    &factoryd.Spec{Outcome: "Sizes over the bound are refused, and every key turn is logged.", Glossary: []string{"bound: the largest size a request may name"}},
		Summary: "s",
		Criteria: []factoryd.PlanCriterion{
			{ID: "size_bound", Kind: factoryd.CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
				Expected: "400 and no row in the store"},
			{ID: "door", Kind: factoryd.CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
			{ID: "reads_calm", Kind: factoryd.CriterionJudgement, Claim: "The sizes page reads calm", Inputs: "the sizes page with three sizes",
				Prompt: "Does the page read calm? Answer met or unmet."},
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: factoryd.RoleFoundation, Title: "t", Brief: "Lay out internal/server.New, the Store interface in internal/store and the user a handler reads from auth.User."},
			{Key: "sizes", Role: factoryd.RoleFeature, Title: "t", Brief: "b"},
			{Key: "integration", Role: factoryd.RoleIntegration, Title: "t", Brief: "b"},
		},
	}
}
