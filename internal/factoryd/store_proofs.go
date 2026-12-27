package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// proofsStore is the proofs part's store: its SQL on the base's pool.
type proofsStore struct{ *storeBase }

// PutPlanProofs stores round's hold-out proposals: false when the round
// holds hold-outs already, so an activity retry adds nothing.
func (s *proofsStore) PutPlanProofs(ctx context.Context, id string, round int, proposals []gateresults.PlanProof) (bool, error) {
	b, err := json.Marshal(proposals)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO plan_proofs (task_id, idx, round, id, origin, criterion, claim, inputs, expected,
			state, path, suite, name, code, artifact)
		SELECT $1, (h->>'idx')::int, $2, h->>'id', h->>'origin', h->>'criterion', h->>'claim', h->>'inputs', h->>'expected',
			h->>'state', h->>'path', h->>'suite', h->>'name', h->>'code', h->>'artifact'
		FROM jsonb_array_elements($3::jsonb) h
		WHERE NOT EXISTS (SELECT 1 FROM plan_proofs WHERE task_id = $1 AND round = $2 AND origin = 'hold-out')
		ON CONFLICT DO NOTHING`, id, round, b)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PlanProofs are task id's proof rows in idx order, every round's, a
// hold-out not dropped that a criteria gate found green Met.
func (s *proofsStore) PlanProofs(ctx context.Context, id string) ([]gateresults.PlanProof, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT idx, round, id, origin, criterion, claim, inputs, expected,
		state, path, suite, name, code, artifact, result, output, judgment, blocker, judgment_reason, recommendation, asserts, repairs, return_note, drop_reason,
		origin = 'hold-out' AND state <> 'dropped' AND `+holdoutMet+` FROM plan_proofs
		WHERE task_id = $1 ORDER BY idx`, id) // #nosec G202 -- holdoutMet is a constant
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []gateresults.PlanProof
	for rows.Next() {
		var h gateresults.PlanProof
		if err := rows.Scan(&h.Idx, &h.Round, &h.ID, &h.Origin, &h.Criterion, &h.Claim, &h.Inputs, &h.Expected,
			&h.State, &h.Path, &h.Suite, &h.Name, &h.Code, &h.Artifact, &h.Result, &h.Output,
			&h.Judgment, &h.Blocker, &h.JudgmentReason, &h.Recommendation, &h.Asserts, &h.Repairs, &h.ReturnNote, &h.DropReason, &h.Met); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// UndecidedProofs is how many of round's hold-outs wait for the human's
// okay or drop.
func (s *proofsStore) UndecidedProofs(ctx context.Context, id string, round int) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plan_proofs
		WHERE task_id = $1 AND round = $2 AND state = 'proposed'`, id, round).Scan(&n)
	return n, err
}

// DecidePlanProof stores the click on proposed hold-out idx of round as
// its new state, okayed or dropped, a drop with its reason: a row decided
// already, or a click its state takes not, is ErrHoldoutClick; a hold-out
// the task does not hold is ErrNoHoldout.
func (s *proofsStore) DecidePlanProof(ctx context.Context, id string, round, idx int, state, reason string) error {
	var decided, holds bool
	err := s.db.QueryRowContext(ctx, `WITH done AS (UPDATE plan_proofs SET state = $4, decided_at = now(),
				drop_reason = CASE WHEN $4 = 'dropped' THEN $5 ELSE '' END
			WHERE task_id = $1 AND round = $2 AND idx = $3 AND origin = 'hold-out' AND state = 'proposed'
				AND $4 IN ('okayed', 'dropped')
			RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM done), EXISTS (SELECT 1 FROM plan_proofs WHERE task_id = $1 AND idx = $3 AND origin = 'hold-out')`,
		id, round, idx, state, reason).Scan(&decided, &holds)
	switch {
	case err != nil:
		return err
	case decided:
		return nil
	case holds:
		return ErrHoldoutClick
	default:
		return ErrNoHoldout
	}
}

// SweepPlanProofs drops every hold-out proposal of task id: the round
// closed (its confirmation answered, or a newer round asked), and a
// proposal no click can reach is not a hold-out.
func (s *proofsStore) SweepPlanProofs(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plan_proofs SET state = 'dropped', decided_at = now(), drop_reason = $2
		WHERE task_id = $1 AND state = 'proposed'`, id, sweptReason)
	return err
}

// sweptReason is the reason of a proposal no decision reached.
const sweptReason = "no decision came before a newer revision"

// FilePlanProofs stores the prover's filing of plan id in one
// transaction, every row it writes in state filed: a criterion's row in
// place by its criterion, its round, claim, inputs and expected numbers
// the filing's, or inserted with the next idx; a hold-out's, found by its
// idx, takes the test's path, suite, name, code and artifact, unless a
// human dropped it meanwhile, which stands. Each takes
// its run's result and output, and loses the judgment of an earlier
// filing's run, which the new run at main is not.
func (s *proofsStore) FilePlanProofs(ctx context.Context, id string, filed []gateresults.PlanProof) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	for _, pp := range filed {
		if pp.Origin == gateresults.ProofOriginHoldout {
			var filed, dropped bool
			if err := tx.QueryRowContext(ctx, `WITH done AS (UPDATE plan_proofs SET state = 'filed', path = $3, suite = $4, name = $5, code = $6, artifact = $7,
					result = $8, output = $9, judgment = '', blocker = '', judgment_reason = '', recommendation = '', asserts = ''
				WHERE task_id = $1 AND idx = $2 AND origin = 'hold-out' AND state <> 'dropped'
				RETURNING 1)
				SELECT EXISTS (SELECT 1 FROM done), EXISTS (SELECT 1 FROM plan_proofs WHERE task_id = $1 AND idx = $2 AND origin = 'hold-out' AND state = 'dropped')`,
				id, pp.Idx, pp.Path, pp.Suite, pp.Name, pp.Code, pp.Artifact, pp.Result, pp.Output).Scan(&filed, &dropped); err != nil {
				return err
			}
			if !filed && !dropped {
				return fmt.Errorf("hold-out %d of %s: %w", pp.Idx, id, kernel.ErrNotFound)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plan_proofs (task_id, idx, round, id, origin, criterion, claim, inputs, expected,
				state, path, suite, name, code, artifact, result, output)
			VALUES ($1, (SELECT COALESCE(MAX(idx), 0) + 1 FROM plan_proofs WHERE task_id = $1), $2, $3, 'criterion', $3, $4, $5, $6,
				'filed', $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (task_id, criterion) WHERE criterion <> '' DO UPDATE SET state = 'filed', round = EXCLUDED.round,
				claim = EXCLUDED.claim, inputs = EXCLUDED.inputs, expected = EXCLUDED.expected,
				path = EXCLUDED.path, suite = EXCLUDED.suite, name = EXCLUDED.name, code = EXCLUDED.code, artifact = EXCLUDED.artifact,
				result = EXCLUDED.result, output = EXCLUDED.output,
				judgment = '', blocker = '', judgment_reason = '', recommendation = '', asserts = ''`,
			id, pp.Round, pp.Criterion, pp.Claim, pp.Inputs, pp.Expected, pp.Path, pp.Suite, pp.Name, pp.Code, pp.Artifact,
			pp.Result, pp.Output); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// JudgePlanProofs stores the review model's judgment on each row of
// judged of plan id, found by its idx.
func (s *proofsStore) JudgePlanProofs(ctx context.Context, id string, judged []gateresults.PlanProof) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	for _, pp := range judged {
		res, err := tx.ExecContext(ctx, `UPDATE plan_proofs SET judgment = $3, blocker = $4, judgment_reason = $5, recommendation = $6, asserts = $7
			WHERE task_id = $1 AND idx = $2`, id, pp.Idx, pp.Judgment, pp.Blocker, pp.JudgmentReason, pp.Recommendation, pp.Asserts)
		if err := OneRow(res, err, fmt.Sprintf("proof %d of %s", pp.Idx, id)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RerunPlanProofs stores a new run at main of each row of ran of plan id,
// found by its idx: its result and output, and the judgment of the earlier
// run goes. A row that is not stored any more, as one a gate opened during
// the run, stays as it is.
func (s *proofsStore) RerunPlanProofs(ctx context.Context, id string, ran []gateresults.PlanProof) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	for _, pp := range ran {
		if _, err := tx.ExecContext(ctx, `UPDATE plan_proofs SET result = $3, output = $4,
				judgment = '', blocker = '', judgment_reason = '', recommendation = '', asserts = ''
			WHERE task_id = $1 AND idx = $2 AND state = 'stored'`, id, pp.Idx, pp.Result, pp.Output); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DropPlanProof takes kept hold-out idx of plan id off the plan for
// reason: a row okayed, filed, stored or opened moves to dropped, so the
// prover writes no test for it and the criteria gate neither runs it nor
// waits for it. It answers false for a row no such state holds, as when a
// later press drops it again, ErrHoldoutMet for one a criteria gate of the
// plan's cards found green, which stays, and ErrNoHoldout for a hold-out
// the plan does not hold.
func (s *proofsStore) DropPlanProof(ctx context.Context, id string, idx int, reason string) (bool, error) {
	var dropped, holds, met bool
	err := s.db.QueryRowContext(ctx, `WITH done AS (UPDATE plan_proofs SET state = 'dropped', drop_reason = $3, decided_at = now()
				WHERE task_id = $1 AND idx = $2 AND origin = 'hold-out' AND state IN ('okayed', 'filed', 'stored', 'opened')
					AND NOT `+holdoutMet+`
				RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM done), EXISTS (SELECT 1 FROM plan_proofs WHERE task_id = $1 AND idx = $2 AND origin = 'hold-out'),
			EXISTS (SELECT 1 FROM plan_proofs WHERE task_id = $1 AND idx = $2 AND origin = 'hold-out' AND state <> 'dropped' AND `+holdoutMet+`)`,
		id, idx, reason).Scan(&dropped, &holds, &met) // #nosec G202 -- holdoutMet is a constant
	switch {
	case err != nil:
		return false, err
	case !holds:
		return false, ErrNoHoldout
	case met:
		return false, ErrHoldoutMet
	}
	return dropped, nil
}

// StorePlanProofs moves filed rows idxs of plan id to stored.
func (s *proofsStore) StorePlanProofs(ctx context.Context, id string, idxs []int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plan_proofs SET state = 'stored' WHERE task_id = $1 AND state = 'filed' AND idx = ANY($2)`, id, idxs)
	return err
}

// SendBackPlanProofs moves stored rows idxs of plan id back to okayed, each
// with one more repair and note, the words of the answer that sent it: the
// prover owes their tests again.
func (s *proofsStore) SendBackPlanProofs(ctx context.Context, id string, idxs []int, note string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plan_proofs SET state = 'okayed', repairs = repairs + 1, return_note = $3
		WHERE task_id = $1 AND state = 'stored' AND idx = ANY($2)`, id, idxs, note)
	return err
}

// OpenPlanProof moves stored row idx of plan id to opened: true when it
// did, false when the row was not stored.
func (s *proofsStore) OpenPlanProof(ctx context.Context, id string, idx int) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE plan_proofs SET state = 'opened' WHERE task_id = $1 AND idx = $2 AND state = 'stored'`, id, idx)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// PlansOwedProofs are the open plans, by id, whose cards are filed: the
// prover pass reads each plan's own proofs to see what it owes, so a plan
// whose replan added a criterion is among them although its prover ran.
func (s *proofsStore) PlansOwedProofs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id FROM tasks p
		WHERE p.track = 'plan'
			AND NOT EXISTS (SELECT 1 FROM events WHERE task_id = p.id AND kind = 'plan_closed')
			AND EXISTS (SELECT 1 FROM tasks c WHERE c.parent_task = p.id AND c.source = 'plan' AND c.plan_key IS NOT NULL)
		ORDER BY p.id`)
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

// PastReverts are the project's last revert objectives, one line each:
// the material a hold-out proposal may draw on, so the project's own
// failures shape its proofs.
func (s *proofsStore) PastReverts(ctx context.Context, repository string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT objective FROM tasks
		WHERE repository = $1 AND source = 'revert' ORDER BY created_at DESC LIMIT 3`, repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var objective string
		if err := rows.Scan(&objective); err != nil {
			return nil, err
		}
		if line, _, _ := strings.Cut(objective, "\n"); strings.TrimSpace(line) != "" {
			out = append(out, textutil.Truncate(strings.TrimSpace(line), maxRevertLine))
		}
	}
	return out, rows.Err()
}

// ErrNoHoldout names a hold-out the task does not hold.
var ErrNoHoldout = errors.New("no such hold-out")

// ErrHoldoutClick refuses a click the hold-out's state takes not: a row
// decided already.
var ErrHoldoutClick = errors.New("the hold-out's state allows no such click now")

// holdoutMet says, of the plan_proofs row in its query, whether a
// criteria gate of its plan's cards found it green: its gate_criteria
// event names its entry id (holdoutEntry) green among the hold-outs, or
// met among the opened proofs.
const holdoutMet = `EXISTS (SELECT 1 FROM events e JOIN tasks c ON c.id = e.task_id
	WHERE c.parent_task = plan_proofs.task_id AND e.kind = 'gate_criteria'
		AND (e.detail->'holdouts' @> jsonb_build_array(jsonb_build_object('id', 'holdout-' || plan_proofs.idx, 'verdict', 'green'))
			OR e.detail->'proofs' @> jsonb_build_array(jsonb_build_object('id', 'holdout-' || plan_proofs.idx, 'met', true))))`

// ErrHoldoutMet refuses the drop of a hold-out a criteria gate found green.
var ErrHoldoutMet = errors.New("a criteria gate found the hold-out met")

// maxRevertLine bounds each past revert's line in the proposer's input.
const maxRevertLine = 200
