package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The hold-outs (the spec-intake concept, piece 6): criteria the confirmed
// spec's list misses, blind to the planner and the builder by routing and
// storage. A confirmation round's zone proposes them, the review model
// stating each as a claim with its inputs and expected numbers beside the
// project's past revert reasons, and no code; the human okays or drops
// each, and the prover writes an okayed one's test later, as it does every
// criterion's. Every blind proof is a plan_proofs row; stored hold-outs
// run at the criteria gate of the plan's integration card, their verdicts
// on the gate's timeline line alone.

// The plan proof states: a hold-out proposal waits for the human's okay
// or drop; okayed is a hold-out kept, a claim without a test until the
// prover files one; filed is the prover's last accepted filing until its
// session ends; stored runs at the criteria gate; opened is one whose test
// is public.
const (
	ProofProposed = "proposed"
	ProofOkayed   = "okayed"
	ProofDropped  = "dropped"
	ProofFiled    = "filed"
	ProofStored   = "stored"
	ProofOpened   = "opened"
)

// The plan proof origins: a criterion of the plan, or a hold-out.
const (
	ProofOriginCriterion = "criterion"
	ProofOriginHoldout   = "hold-out"
)

// ProofFlagUnrunnable flags a proof whose run at main does not fit its
// kind, which the prover's last filing stores as it is, its result beside
// it: a test of kind test that passed, an unclear run, one that timed out
// or one that did not run. It opens at the gate without a blind try.
const ProofFlagUnrunnable = "unrunnable"

// AtMain is pp's run at main when the prover filed it, as one sentence a
// human reads; "" for a row with no run.
func (pp PlanProof) AtMain() string {
	switch pp.Result {
	case ProofFailed:
		return "It failed at main, as a proof must before the work."
	case proofPassed:
		if pp.Flag != "" {
			return "It passed at main before the work, so it proves nothing."
		}
		return "It ran at main and wrote its artifact, as it must before the work."
	case ProofMissing:
		return "At main its run found no test of its name, as when the test does not build."
	case proofSkipped:
		return "It skipped itself at main."
	case proofNoReport:
		return "Its run at main wrote no report."
	case proofNoArtifact:
		return "It ran at main but wrote no artifact."
	case proofTimedOut:
		return "Its run at main ran out of time."
	case proofNotRun:
		return "It did not run at main: the factory could not start its run."
	}
	return ""
}

// PlanProof is one blind proof of a plan task as plan_proofs stores it: a
// criterion's test (origin criterion, Criterion its id) or a hold-out
// (origin hold-out), a claim with inputs and expected numbers until the
// prover files its test. Idx never changes; Round is the revision that
// added it. Path, Suite, Name and Code are the test, Artifact the file a
// judgement or human proof writes under CHECK_ARTIFACTS. Result is its run
// at main when the prover filed it, a proof* outcome, proofNoArtifact,
// proofTimedOut or proofNotRun, Output what that run showed (proofOutput),
// Flag ProofFlagUnrunnable when the result does not fit the proof's kind.
// Judgment, Blocker, JudgmentReason and Recommendation are the review
// model's judgment of the filing (ProofJudgment), "" for none.
type PlanProof struct {
	Idx       int    `json:"idx"`
	Round     int    `json:"round"`
	ID        string `json:"id"`
	Origin    string `json:"origin"`
	Criterion string `json:"criterion"`
	Claim     string `json:"claim"`
	Inputs    string `json:"inputs"`
	Expected  string `json:"expected"`
	State     string `json:"state"`
	Path      string `json:"path"`
	Suite     string `json:"suite"`
	Name      string `json:"name"`
	Code      string `json:"code"`
	Artifact  string `json:"artifact"`
	Result    string `json:"result"`
	Output    string `json:"output"`
	Flag      string `json:"flag"`

	Judgment       string `json:"judgment"`
	Blocker        string `json:"blocker"`
	JudgmentReason string `json:"judgment_reason"`
	Recommendation string `json:"recommendation"`
}

// The answer tool's decisions on one extra promise.
const (
	DecisionKeep = "keep"
	DecisionDrop = "drop"
)

// ErrHoldoutsOpen refuses a confirmation answer while its round's
// proposals wait for the human's okay or drop.
var ErrHoldoutsOpen = errors.New("the round's hold-outs wait for your okay or drop")

// ErrNoHoldout names a hold-out the task does not hold.
var ErrNoHoldout = errors.New("no such hold-out")

// ErrHoldoutClick refuses a click the hold-out's state takes not: a row
// decided already.
var ErrHoldoutClick = errors.New("the hold-out takes no such click now")

// holdoutID admits a hold-out id: the criterion charset.
var holdoutID = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)

// MaxHoldouts bounds one round's hold-outs.
const MaxHoldouts = 5

// maxRevertLine bounds each past revert's line in the proposer's input.
const maxRevertLine = 200

// pullRef is a pull request's head ref: what a repro pod fetches.
func pullRef(pr int64) string { return fmt.Sprintf("refs/pull/%d/head", pr) }

// holdoutEntry is a hold-out's id in the runner's list: a criterion id
// (answers.Criterion's pattern) admits no hyphen, so it never meets one.
func holdoutEntry(idx int) string { return fmt.Sprintf("holdout-%d", idx) }

// holdoutDryVerdict judges one hold-out's outcome: red is a hold-out's
// shape (the test runs and fails), green already passes (a guard to
// keep), unrunnable is anything else (no such test, a build that fails, a
// skip, no report).
func holdoutDryVerdict(o proofOutcome) string {
	switch o.Outcome {
	case ProofFailed:
		return "red"
	case proofPassed:
		return "green"
	}
	return "unrunnable"
}

// holdoutProposal is the review model's proposal of one hold-out, as its
// JSON call answers. From, the past failure a proposal may cite, is
// admitted so a citing answer decodes, and stored nowhere.
type holdoutProposal struct {
	ID       string `json:"id" desc:"lowercase letters, digits, underscores"`
	Claim    string `json:"claim" desc:"one plain sentence in the spec's words, no code; a human reads it on a card"`
	Inputs   string `json:"inputs"`
	Expected string `json:"expected" desc:"the numbers it expects"`
	From     string `json:"from,omitempty" desc:"the past failure the claim comes from"`
}

// askHoldouts runs a confirmation round's proposal: the review model
// states the claims the spec's criteria miss in one call, and the round's
// rows land proposed. The zone shows what landed; the human's only clicks
// are okay and drop. A failure leaves the round empty, the confirmation
// question stands on its own, and the timeline names why.
func (r *proofs) askHoldouts(ctx context.Context, t kernel.Task, revision int, p plans.Plan) error {
	defer beatUntilDone(ctx, "holdouts")()
	rows, err := r.store.PlanProofs(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, h := range rows {
		if h.Round == revision && h.Origin == ProofOriginHoldout {
			return nil // an activity retry: the round asked already
		}
	}
	if err := r.store.SweepPlanProofs(ctx, t.ID); err != nil {
		return err
	}
	reverts, err := r.store.PastReverts(ctx, t.Repository)
	if err != nil {
		return err
	}
	alias := r.callModel(t, policy.PurposeReview)
	if alias == "" {
		return nil
	}
	proposals, err := r.ProposeHoldouts(ctx, t, revision, p, alias, reverts)
	if err != nil {
		r.record(ctx, t.ID, "holdouts_not_drafted", map[string]any{"round": revision, "reason": err.Error()})
		return nil
	}
	if len(proposals) == 0 {
		return nil
	}
	inserted, err := r.store.PutPlanProofs(ctx, t.ID, revision, proposals)
	if err != nil || !inserted {
		return err
	}
	ids := make([]string, len(proposals))
	for i, h := range proposals {
		ids[i] = holdoutEntry(h.Idx)
	}
	r.record(ctx, t.ID, "holdouts_proposed", map[string]any{"round": revision, "holdouts": ids})
	return nil
}

// ProposeHoldouts is the one model call: the confirmed spec, the plan's
// criteria and the project's past failures in, the proposals out, each a
// proposed row of origin hold-out, its texts whole. Ids off the charset are dropped, as is a claim holding a
// question mark, an ask rather than a claim; an id a plan criterion or an
// earlier row holds gains _h.
func (r *proofs) ProposeHoldouts(ctx context.Context, t kernel.Task, revision int, p plans.Plan, alias string, reverts []string) ([]PlanProof, error) {
	spec := p.Spec
	if spec == nil {
		spec = &plans.Spec{}
	}
	takenRows, err := r.store.PlanProofs(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	input := holdoutInput{Spec: spec, Criteria: p.Criteria, PastFailures: reverts, Max: MaxHoldouts, taken: map[string]bool{}}
	next := 1
	for _, h := range takenRows {
		input.taken[h.ID] = true
		next = max(next, h.Idx+1)
	}
	for _, c := range p.Criteria {
		input.taken[c.ID] = true
	}
	system, err := prompts.Build("holdout-proposer", HoldoutSystem)
	if err != nil {
		return nil, err
	}
	answer, _, err := ChatAnswer[HoldoutAnswer](ctx, r.supervisor, t.ID, alias, r.cfg.Policy().Document.Limits.SupervisorTimeout, system, input)
	if err != nil {
		FileAnswerRepair(ctx, r.store, t, err, "the plan's confirmation rounds propose no hold-outs")
		return nil, err
	}
	out := []PlanProof{}
	for i, pr := range answer.Holdouts {
		out = append(out, PlanProof{Idx: next + i, Round: revision, ID: holdoutIDOf(pr.ID), Origin: ProofOriginHoldout,
			Claim: r.untrusted(t, singleSpaced(pr.Claim)), Inputs: r.untrusted(t, singleSpaced(pr.Inputs)), Expected: r.untrusted(t, singleSpaced(pr.Expected)), State: ProofProposed})
	}
	return out, nil
}

// holdoutInput is the proposal call's input; taken are the ids its
// proposals must not take, the plan's criteria's and its earlier hold-outs'
// (HoldoutAnswer.Faults).
type holdoutInput struct {
	Spec         *plans.Spec           `json:"spec"`
	Criteria     []plans.PlanCriterion `json:"criteria"`
	PastFailures []string              `json:"past_failures"`
	Max          int                   `json:"max"`
	taken        map[string]bool
}

// holdoutIDOf is a proposal's id as its row keeps it.
func holdoutIDOf(id string) string { return strings.ToLower(strings.TrimSpace(id)) }

// HoldoutSystem is the hold-out proposer's rules, the facts of its prompt.
var HoldoutSystem = `Rules:
- Prefer none over a weak one.
- The claim is a plain statement a human can judge true or false at the feature's surface: what it does for a caller through its HTTP API, its command line, its store or the files it writes. State the behaviour, not why it matters.
- A hold-out may come from one of the project's past failures; a gap in the spec itself is drafted from the spec.`

// DecideHoldout is the console's okay or drop of hold-out idx of round
// round of plan id, as a writer of its project: the round must be the
// newest (ErrStalePlan) and its confirmation undecided (ErrAnswered), as
// a changed spec asks the confirmation again;
// ErrHoldoutClick names a click the row's state takes not, ErrNoHoldout
// a row the task does not hold.
func DecideHoldout(ctx context.Context, store Store, taskID string, round, idx int, verb, by string) error {
	if _, err := pendingPlan(ctx, store, taskID); err != nil {
		return err
	}
	newest, ok, err := store.PlanRevision(ctx, taskID, 0)
	if err != nil {
		return err
	}
	if !ok || newest.Revision != round {
		return ErrStalePlan{Newest: newest.Revision}
	}
	qs, err := store.PlanQuestions(ctx, taskID, round)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return q.Kind == plans.QuestionConfirmation && q.Answered() }) {
		return ErrAnswered
	}
	state := map[string]string{"okay": ProofOkayed, "drop": ProofDropped}[verb]
	if state == "" {
		return fmt.Errorf("%w: %s", ErrHoldoutClick, verb)
	}
	return store.DecidePlanProof(ctx, taskID, round, idx, state)
}

// HoldoutGateResult is one hold-out a criteria gate reported red or
// unrunnable at the card's head, as a workflow history may hold it; its
// evidence is one line of the run.
type HoldoutGateResult struct {
	Idx      int    `json:"idx"`
	ID       string `json:"id"`
	Verdict  string `json:"verdict"`
	Evidence string `json:"evidence"`
}

// HoldoutSettlement is what settling the gate's red hold-outs came to,
// as the workflow reads it: Ask an escalation for the human whose answer
// runs the gate again; Findings route the card back to a session; else
// the hold-outs are settled and the gate runs again.
type HoldoutSettlement struct {
	Ask      string   `json:",omitempty"`
	Findings []string `json:",omitempty"`
	Settled  bool
}

// SettleHoldouts settles at once: no audit runs. The workflow's criteria
// loop calls it only for a history that recorded Holdouts.
func (r *proofs) SettleHoldouts(ctx context.Context, taskID string, pin int64, pr int64, commit string, reds []HoldoutGateResult) (HoldoutSettlement, error) {
	return HoldoutSettlement{Settled: true}, nil
}

// proofsStore is the proofs part's store: its SQL on the base's pool.
type proofsStore struct{ *storeBase }

// PutPlanProofs stores round's hold-out proposals: false when the round
// holds hold-outs already, so an activity retry adds nothing.
func (s *proofsStore) PutPlanProofs(ctx context.Context, id string, round int, proposals []PlanProof) (bool, error) {
	b, err := json.Marshal(proposals)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO plan_proofs (task_id, idx, round, id, origin, criterion, claim, inputs, expected,
			state, path, suite, name, code, artifact, flag)
		SELECT $1, (h->>'idx')::int, $2, h->>'id', h->>'origin', h->>'criterion', h->>'claim', h->>'inputs', h->>'expected',
			h->>'state', h->>'path', h->>'suite', h->>'name', h->>'code', h->>'artifact', h->>'flag'
		FROM jsonb_array_elements($3::jsonb) h
		WHERE NOT EXISTS (SELECT 1 FROM plan_proofs WHERE task_id = $1 AND round = $2 AND origin = 'hold-out')
		ON CONFLICT DO NOTHING`, id, round, b)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PlanProofs are task id's proof rows in idx order, every round's.
func (s *proofsStore) PlanProofs(ctx context.Context, id string) ([]PlanProof, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT idx, round, id, origin, criterion, claim, inputs, expected,
		state, path, suite, name, code, artifact, result, output, flag, judgment, blocker, judgment_reason, recommendation FROM plan_proofs
		WHERE task_id = $1 ORDER BY idx`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanProof
	for rows.Next() {
		var h PlanProof
		if err := rows.Scan(&h.Idx, &h.Round, &h.ID, &h.Origin, &h.Criterion, &h.Claim, &h.Inputs, &h.Expected,
			&h.State, &h.Path, &h.Suite, &h.Name, &h.Code, &h.Artifact, &h.Result, &h.Output, &h.Flag,
			&h.Judgment, &h.Blocker, &h.JudgmentReason, &h.Recommendation); err != nil {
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

// DecidePlanProof stores the human's click on hold-out idx of round as its
// new state, okayed or dropped: a row decided already, or a click its
// state takes not, is ErrHoldoutClick; a hold-out the task does not hold
// is ErrNoHoldout.
func (s *proofsStore) DecidePlanProof(ctx context.Context, id string, round, idx int, state string) error {
	var decided, holds bool
	err := s.db.QueryRowContext(ctx, `WITH done AS (UPDATE plan_proofs SET state = $4, decided_at = now()
			WHERE task_id = $1 AND round = $2 AND idx = $3 AND origin = 'hold-out' AND state = 'proposed'
				AND $4 IN ('okayed', 'dropped')
			RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM done), EXISTS (SELECT 1 FROM plan_proofs WHERE task_id = $1 AND idx = $3 AND origin = 'hold-out')`,
		id, round, idx, state).Scan(&decided, &holds)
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
	_, err := s.db.ExecContext(ctx, `UPDATE plan_proofs SET state = 'dropped', decided_at = now()
		WHERE task_id = $1 AND state = 'proposed'`, id)
	return err
}

// FilePlanProofs stores the prover's filing of plan id in one
// transaction, every row it writes in state filed: a criterion's row in
// place by its criterion, its round, claim, inputs and expected numbers
// the filing's, or inserted with the next idx; a hold-out's, found by its
// idx, takes the test's path, suite, name, code and artifact. Each takes
// its run's result, output and flag, and loses the judgment of an earlier
// filing's run, which the new run at main is not.
func (s *proofsStore) FilePlanProofs(ctx context.Context, id string, filed []PlanProof) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	for _, pp := range filed {
		if pp.Origin == ProofOriginHoldout {
			res, err := tx.ExecContext(ctx, `UPDATE plan_proofs SET state = 'filed', path = $3, suite = $4, name = $5, code = $6, artifact = $7,
					result = $8, output = $9, flag = $10, judgment = '', blocker = '', judgment_reason = '', recommendation = ''
				WHERE task_id = $1 AND idx = $2 AND origin = 'hold-out'`, id, pp.Idx, pp.Path, pp.Suite, pp.Name, pp.Code, pp.Artifact, pp.Result, pp.Output, pp.Flag)
			if err := OneRow(res, err, fmt.Sprintf("hold-out %d of %s", pp.Idx, id)); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plan_proofs (task_id, idx, round, id, origin, criterion, claim, inputs, expected,
				state, path, suite, name, code, artifact, result, output, flag)
			VALUES ($1, (SELECT COALESCE(MAX(idx), 0) + 1 FROM plan_proofs WHERE task_id = $1), $2, $3, 'criterion', $3, $4, $5, $6,
				'filed', $7, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT (task_id, criterion) WHERE criterion <> '' DO UPDATE SET state = 'filed', round = EXCLUDED.round,
				claim = EXCLUDED.claim, inputs = EXCLUDED.inputs, expected = EXCLUDED.expected,
				path = EXCLUDED.path, suite = EXCLUDED.suite, name = EXCLUDED.name, code = EXCLUDED.code, artifact = EXCLUDED.artifact,
				result = EXCLUDED.result, output = EXCLUDED.output, flag = EXCLUDED.flag,
				judgment = '', blocker = '', judgment_reason = '', recommendation = ''`,
			id, pp.Round, pp.Criterion, pp.Claim, pp.Inputs, pp.Expected, pp.Path, pp.Suite, pp.Name, pp.Code, pp.Artifact,
			pp.Result, pp.Output, pp.Flag); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// JudgePlanProofs stores the review model's judgment on each row of
// judged of plan id, found by its idx, with the row's flag as judged sets
// it.
func (s *proofsStore) JudgePlanProofs(ctx context.Context, id string, judged []PlanProof) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	for _, pp := range judged {
		res, err := tx.ExecContext(ctx, `UPDATE plan_proofs SET judgment = $3, blocker = $4, judgment_reason = $5, recommendation = $6, flag = $7
			WHERE task_id = $1 AND idx = $2`, id, pp.Idx, pp.Judgment, pp.Blocker, pp.JudgmentReason, pp.Recommendation, pp.Flag)
		if err := OneRow(res, err, fmt.Sprintf("proof %d of %s", pp.Idx, id)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DropPlanProof takes hold-out idx of plan id off the plan, as the
// human's drop of a proposal does: a kept row (okayed), one the prover
// filed or one stored moves to dropped, so the prover writes no test for
// it and the criteria gate neither runs it nor waits for it. It answers
// false for a row no such state holds, as when a later press drops it
// again, and ErrNoHoldout for a hold-out the plan does not hold.
func (s *proofsStore) DropPlanProof(ctx context.Context, id string, idx int) (bool, error) {
	var dropped, holds bool
	err := s.db.QueryRowContext(ctx, `WITH done AS (UPDATE plan_proofs SET state = 'dropped', decided_at = now()
			WHERE task_id = $1 AND idx = $2 AND origin = 'hold-out' AND state IN ('okayed', 'filed', 'stored')
			RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM done), EXISTS (SELECT 1 FROM plan_proofs WHERE task_id = $1 AND idx = $2 AND origin = 'hold-out')`,
		id, idx).Scan(&dropped, &holds)
	switch {
	case err != nil:
		return false, err
	case !holds:
		return false, ErrNoHoldout
	}
	return dropped, nil
}

// StorePlanProofs moves every filed row of plan id to stored.
func (s *proofsStore) StorePlanProofs(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plan_proofs SET state = 'stored' WHERE task_id = $1 AND state = 'filed'`, id)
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
