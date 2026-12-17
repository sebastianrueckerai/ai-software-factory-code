package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// ladderStore is the ladder part's store: its SQL on the base's pool.
type ladderStore struct{ *storeBase }

// DB is the store's database handle, for a reader that runs its own SQL.
func (s *ladderStore) DB() *sql.DB { return s.db }

// KindWords say case c's kind as a human reads it: its row's words, and a
// thin issue's request its own.
func KindWords(c cases.Case) string {
	if thinCase(c) {
		return thinKindWords
	}
	return cases.KindRow(c.Kind).Words
}

// caseWords says case c of card as a human reads it, with no case id: the
// kind in words, the card, and the problem cut short.
func caseWords(card string, c cases.Case) string {
	kind := cmp.Or(KindWords(c), strings.ReplaceAll(string(c.Kind), "_", " "), "ask")
	words := "the " + kind
	if card != "" {
		words += " on " + card
	}
	if problem := strings.Join(strings.Fields(c.Problem), " "); problem != "" {
		words += " (\"" + textutil.Truncate(problem, 80) + "\")"
	}
	return words
}

// The results of an action rung 2 did not run: proposed on its own
// authority at a level below autonomous, recommended in an analysis. Both
// reach the face as the preselected action.
const (
	resultProposed    = "proposed"
	resultRecommended = "recommended"
)

// CasesColumns are the columns of a cases row in the order QueryCases
// scans them.
const CasesColumns = `id, task_id, repository, kind, state_key, status, problem, facts, money, case_face_comment(id), COALESCE(follows, 0), opened_at, resolved_at, resolution, owner_rung, next_wake_at, wake_on, edit, edit_error`

func scanCase(row rowScanner) (cases.Case, error) {
	var c cases.Case
	var facts, money, resolution, edit []byte
	// the array arrives as a string through database/sql; pgx's scanner
	// decodes it into the slice
	if err := row.Scan(&c.ID, &c.TaskID, &c.Repository, &c.Kind, &c.StateKey, &c.Status, &c.Problem, &facts, &money,
		&c.CommentID, &c.Follows, &c.OpenedAt, &c.ResolvedAt, &resolution, &c.OwnerRung, &c.NextWakeAt, pgtype.NewMap().SQLScanner(&c.WakeOn), &edit, &c.EditError); err != nil {
		return cases.Case{}, err
	}
	if err := json.Unmarshal(facts, &c.Facts); err != nil {
		return cases.Case{}, err
	}
	if len(money) > 0 {
		if err := json.Unmarshal(money, &c.Money); err != nil {
			return cases.Case{}, err
		}
	}
	if len(resolution) > 0 {
		if err := json.Unmarshal(resolution, &c.Resolution); err != nil {
			return cases.Case{}, err
		}
	}
	if len(edit) > 0 {
		if err := json.Unmarshal(edit, &c.Edit); err != nil {
			return cases.Case{}, err
		}
	}
	return c, nil
}

// OpenCase inserts c unless an open or at_human case with the same
// task, kind and state key exists; then it returns that case and false,
// and changes nothing on it. The case opens open, owned by rung 0 and due
// at c.NextWakeAt; any other status is refused, for only the door
// (ToHuman) moves a case to the human.
func (s *storeBase) OpenCase(ctx context.Context, c cases.Case) (cases.Case, bool, error) {
	return openCase(ctx, s.db, c)
}

func openCase(ctx context.Context, q rowQuerier, c cases.Case) (cases.Case, bool, error) {
	if c.Status = cmp.Or(c.Status, cases.CaseOpen); c.Status != cases.CaseOpen {
		return cases.Case{}, false, errOpenOnly
	}
	if c.Facts == nil {
		c.Facts = map[string]any{}
	}
	facts, err := toJSON(c.Facts)
	if err != nil {
		return cases.Case{}, false, err
	}
	var money any
	if c.Money != nil {
		if money, err = toJSON(c.Money); err != nil {
			return cases.Case{}, false, err
		}
	}
	// the live case the insert met may end before the select reads it:
	// then the insert goes in on its second try
	for try := 0; ; try++ {
		got, err := scanCase(q.QueryRowContext(ctx,
			`INSERT INTO cases (task_id, repository, kind, state_key, status, problem, facts, money, follows, owner_rung, next_wake_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, NULLIF($9::bigint, 0), $10, $11)
			 ON CONFLICT (task_id, kind, state_key) WHERE `+cases.CaseLive+` DO NOTHING
			 RETURNING `+CasesColumns,
			c.TaskID, c.Repository, c.Kind, c.StateKey, c.Status, c.Problem, facts, money, c.Follows, 0, c.NextWakeAt))
		if !errors.Is(err, sql.ErrNoRows) {
			return got, err == nil, err
		}
		got, err = scanCase(q.QueryRowContext(ctx,
			`SELECT `+CasesColumns+` FROM cases WHERE task_id = $1 AND kind = $2 AND state_key = $3 AND `+cases.CaseLive,
			c.TaskID, c.Kind, c.StateKey))
		if !errors.Is(err, sql.ErrNoRows) || try == 1 {
			return got, false, err
		}
	}
}

// AppendCaseStep inserts step st of its case and answers its id. StartedAt
// is the store's now; an empty Outcome is in_progress; a nil DueAt bounds
// nothing.
func (s *storeBase) AppendCaseStep(ctx context.Context, st cases.CaseStep) (int64, error) {
	return appendCaseStep(ctx, s.db, st)
}

func appendCaseStep(ctx context.Context, q rowQuerier, st cases.CaseStep) (int64, error) {
	read, err := toJSON(kernel.NonNil(st.Read))
	if err != nil {
		return 0, err
	}
	did, err := toJSON(kernel.NonNil(st.Did))
	if err != nil {
		return 0, err
	}
	var id int64
	err = q.QueryRowContext(ctx,
		`INSERT INTO case_steps (case_id, rung, actor, read, found, did, decision, grounds, cost_eur, outcome, due_at, comment_id)
		 VALUES ($1, $2, $3, $4::jsonb, $5, $6::jsonb, $7, $8, $9, $10, $11, $12) RETURNING id`,
		st.CaseID, st.Rung, st.Actor, read, st.Found, did, st.Decision, st.Grounds, st.CostEUR, cmp.Or(st.Outcome, cases.StepInProgress), st.DueAt, st.CommentID).Scan(&id)
	return id, err
}

// EndCaseStep ends in-progress step st.ID with st.Outcome and what the
// step found, did, decided and cost; a nil st.Read keeps the list the step
// began with. ErrNotFound when no such step is in progress, as after its
// case ended.
func (s *storeBase) EndCaseStep(ctx context.Context, st cases.CaseStep) error {
	if st.Outcome == cases.StepInProgress {
		return errors.New("EndCaseStep ends a step as resolved, handed_up or withdrawn, not in_progress")
	}
	did, err := toJSON(kernel.NonNil(st.Did))
	if err != nil {
		return err
	}
	var read any
	if st.Read != nil {
		if read, err = toJSON(st.Read); err != nil {
			return err
		}
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE case_steps SET outcome = $2, found = $3, did = $4::jsonb, decision = $5, grounds = $6, cost_eur = $7, read = COALESCE($9::jsonb, read), ended_at = now()
		 WHERE id = $1 AND outcome = $8`,
		st.ID, st.Outcome, st.Found, did, st.Decision, st.Grounds, st.CostEUR, cases.StepInProgress, read)
	return OneRow(res, err, fmt.Sprintf("case step %d in progress", st.ID))
}

// AddRungCost adds eur to the cost of case caseID's newest step of rung, the
// turn's spend once the turn that ended it is over.
func (s *storeBase) AddRungCost(ctx context.Context, caseID int64, rung int, eur float64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE case_steps SET cost_eur = cost_eur + $3
		WHERE id = (SELECT max(id) FROM case_steps WHERE case_id = $1 AND rung = $2)`, caseID, rung, eur)
	return OneRow(res, err, fmt.Sprintf("a step of rung %d on case %d", rung, caseID))
}

// errOpenOnly refuses a case opened at any status but open.
var errOpenOnly = errors.New("OpenCase opens a case only as open: the door moves it to the human")

// ToHuman moves live case id to the human, the one writer of at_human:
// owned by rung 3 with no wake, once doorRefusal passes it. A case at the
// human already stays as it is. ErrNotFound when the case is not live.
func (s *storeBase) ToHuman(ctx context.Context, id int64) error {
	return toHuman(ctx, s.db, id)
}

// toHuman is ToHuman inside q, the events writer's transaction for a face's
// ask row and the asks that reach the human at their opening.
func toHuman(ctx context.Context, q rowQuerier, id int64) error {
	c, err := scanCase(q.QueryRowContext(ctx, `SELECT `+CasesColumns+` FROM cases WHERE id = $1 AND `+cases.CaseLive, id))
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("live case %d: %w", id, kernel.ErrNotFound)
	}
	if err != nil || c.Status == cases.CaseAtHuman {
		// a case at the human already moves nowhere
		return err
	}
	var climbed bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM case_steps WHERE case_id = $1 AND (rung IN (1, 2)
		OR rung = 0 AND EXISTS (SELECT 1 FROM unnest($2::text[]) mark WHERE starts_with(found, mark))))`, id, notJudgedMarks).Scan(&climbed); err != nil {
		return err
	}
	if err := doorRefusal(c, climbed); err != nil {
		return err
	}
	err = q.QueryRowContext(ctx, `UPDATE cases SET status = $2, owner_rung = 3, next_wake_at = NULL WHERE id = $1 AND `+cases.CaseLive+` RETURNING id`,
		id, cases.CaseAtHuman).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("live case %d: %w", id, kernel.ErrNotFound)
	}
	return err
}

// doorRefusal is why case c may not reach the human, nil when it may: a
// step lets it through (climbed), or the kind table names its kind an
// exception.
func doorRefusal(c cases.Case, climbed bool) error {
	if climbed || cases.KindRow(c.Kind).Exception != "" {
		return nil
	}
	return fmt.Errorf("case %d (%s) has no rung 1 or rung 2 step and no exception: the case climbs first", c.ID, c.Kind)
}

// notJudgedMarks lead rung 0's step on a case no rung could judge.
var notJudgedMarks = []string{markJudgmentSpent, markJudgmentUnread, markProviderRefused, markCapRefused}

// climbed says a step among steps lets its case through the door: one of
// rung 1 or rung 2, or rung 0's that marks the case not judged.
func climbed(steps []cases.CaseStep) bool {
	return slices.ContainsFunc(steps, func(s cases.CaseStep) bool {
		return s.Rung == 1 || s.Rung == 2 ||
			s.Rung == 0 && slices.ContainsFunc(notJudgedMarks, func(mark string) bool { return strings.HasPrefix(s.Found, mark) })
	})
}

func (s *storeBase) SetCaseFact(ctx context.Context, id int64, key, value string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE cases SET facts = CASE WHEN $3::text = '' THEN facts - $2::text
		ELSE jsonb_set(facts, ARRAY[$2::text], to_jsonb($3::text)) END WHERE id = $1 AND `+cases.CaseLive, id, key, value)
	return OneRow(res, err, fmt.Sprintf("live case %d", id))
}

func (s *storeBase) SetCaseFacts(ctx context.Context, id int64, facts map[string]any) error {
	b, err := json.Marshal(facts)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE cases SET facts = facts || $2::jsonb WHERE id = $1 AND `+cases.CaseLive, id, string(b))
	return OneRow(res, err, fmt.Sprintf("live case %d", id))
}

func (s *storeBase) StartRung1Step(ctx context.Context, taskID string, limit int, st cases.CaseStep) (int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var locked string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE id = $1 FOR NO KEY UPDATE`, taskID).Scan(&locked); err != nil {
		return 0, false, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM case_steps s JOIN cases c ON c.id = s.case_id WHERE c.task_id = $1 AND s.rung = 1`, taskID).Scan(&n); err != nil {
		return 0, false, err
	}
	if n >= limit {
		return 0, true, nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE cases SET owner_rung = $2, wake_on = '{}', next_wake_at = $3 WHERE id = $1 AND `+cases.CaseLive, st.CaseID, st.Rung, st.DueAt)
	if err := OneRow(res, err, fmt.Sprintf("live case %d", st.CaseID)); err != nil {
		return 0, false, err
	}
	id, err := appendCaseStep(ctx, tx, st)
	if err != nil {
		return 0, false, err
	}
	return id, false, tx.Commit()
}

// StartRungStep appends st, the in-progress step of a rung that works on its
// case until st.DueAt, in one transaction with the case's owner and wake: an
// open case's owner is that rung with its wake at the due, so no step holds
// an open case the case-wake pass would not wake; a case at the human stays
// owned by rung 3 with no wake, its answer its end, and the due bounds the
// step alone (ExpireSteps). ErrNotFound when the case is not live.
func (s *storeBase) StartRungStep(ctx context.Context, st cases.CaseStep) (int64, error) {
	var id int64
	err := s.commitRows(ctx, func(tx *sql.Tx) ([]kernel.Event, error) {
		res, err := tx.ExecContext(ctx, `UPDATE cases SET owner_rung = CASE WHEN status = $4 THEN $2 ELSE owner_rung END,
			wake_on = CASE WHEN status = $4 THEN '{}' ELSE wake_on END, next_wake_at = CASE WHEN status = $4 THEN $3 ELSE next_wake_at END
			WHERE id = $1 AND `+cases.CaseLive, st.CaseID, st.Rung, st.DueAt, cases.CaseOpen)
		if err := OneRow(res, err, fmt.Sprintf("live case %d", st.CaseID)); err != nil {
			return nil, err
		}
		id, err = appendCaseStep(ctx, tx, st)
		return nil, err
	})
	return id, err
}

// PendingSignal is a case's signal to its card's run that no send delivered
// yet (case_signals): Name and Signal as the run takes them, Tries the
// heal's failed sends, Status the card's.
type PendingSignal struct {
	CaseID int64
	TaskID string
	Name   string
	Signal activityio.TaskSignal
	Tries  int
	Status string
	Kind   string
}

// pendCaseSignal writes name, case caseID's signal sig to card taskID's run,
// as pending in tx, the transaction that writes what it announces.
func pendCaseSignal(ctx context.Context, tx *sql.Tx, caseID int64, taskID, name string, sig activityio.TaskSignal) error {
	payload, err := toJSON(sig)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO case_signals (case_id, signal, task_id, payload) VALUES ($1, $2, $3, $4::jsonb)
		ON CONFLICT (case_id, signal) DO UPDATE SET payload = EXCLUDED.payload, pending_since = now(), tries = 0`, caseID, name, taskID, payload)
	return err
}

// PendingCaseSignals lists the case signals pending since before at, the
// oldest first, at most limit, with their cards' status and kind.
func (s *storeBase) PendingCaseSignals(ctx context.Context, at time.Time, limit int) ([]PendingSignal, error) {
	return queryAll(ctx, s.db, `SELECT p.case_id, p.task_id, p.signal, p.payload, p.tries, t.status, t.kind
		FROM case_signals p JOIN tasks t ON t.id = p.task_id WHERE p.pending_since < $1 ORDER BY p.pending_since, p.case_id LIMIT $2`,
		[]any{at, limit}, func(row rowScanner) (p PendingSignal, err error) {
			var payload []byte
			if err := row.Scan(&p.CaseID, &p.TaskID, &p.Name, &payload, &p.Tries, &p.Status, &p.Kind); err != nil {
				return p, err
			}
			return p, json.Unmarshal(payload, &p.Signal)
		})
}

// SettleCaseSignal ends case caseID's pending signal name when done, and
// else counts a failed send of it. No such row is no error.
func (s *storeBase) SettleCaseSignal(ctx context.Context, caseID int64, name string, done bool) error {
	q := `UPDATE case_signals SET tries = tries + 1 WHERE case_id = $1 AND signal = $2`
	if done {
		q = `DELETE FROM case_signals WHERE case_id = $1 AND signal = $2`
	}
	_, err := s.db.ExecContext(ctx, q, caseID, name)
	return err
}

// SetCaseWake sets who owns the next move on live case id, the events that
// end its wait, and when the case-wake pass wakes it if none does; a nil at clears
// the wake. ErrNotFound when the case is not live.
func (s *storeBase) SetCaseWake(ctx context.Context, id int64, rung int, on []string, at *time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE cases SET owner_rung = $2, wake_on = $3, next_wake_at = $4 WHERE id = $1 AND `+cases.CaseLive,
		id, rung, kernel.NonNil(on), at)
	return OneRow(res, err, fmt.Sprintf("live case %d", id))
}

// DueCases are the live cases whose wake is at or before now, the oldest
// wake first, at most limit.
func (s *storeBase) DueCases(ctx context.Context, now time.Time, limit int) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE `+cases.CaseLive+` AND next_wake_at <= $1 ORDER BY next_wake_at, id LIMIT $2`, now, limit)
}

// ExpireSteps hands up every in-progress step whose due_at is before now,
// its Found naming the bound its rung did not answer within after what it
// found before, or what its rung took since, and answers them, oldest
// first.
func (s *storeBase) ExpireSteps(ctx context.Context, now time.Time) ([]cases.CaseStep, error) {
	// the constant outcome lets the partial index case_steps_due serve
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.rung, s.started_at, s.due_at, s.found,
		COALESCE((SELECT r.decision FROM case_steps r WHERE r.case_id = s.case_id AND r.rung = s.rung AND r.id > s.id AND r.outcome = '`+cases.StepResolved+`'
			ORDER BY r.id DESC LIMIT 1), '')
		FROM case_steps s WHERE s.outcome = '`+cases.StepInProgress+`' AND s.due_at < $1`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	var found []string
	for rows.Next() {
		var id int64
		var rung int
		var started, due time.Time
		var before, took string
		if err := rows.Scan(&id, &rung, &started, &due, &before, &took); err != nil {
			return nil, err
		}
		ids, found = append(ids, id), append(found, stepExpired(before, rung, took, started, due))
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return nil, err
	}
	// a step its rung ended since the read keeps its own end
	return s.caseSteps(ctx,
		`WITH ended AS (
		     UPDATE case_steps c SET outcome = $3, found = e.found, ended_at = now()
		     FROM unnest($1::bigint[], $2::text[]) AS e(id, found)
		     WHERE c.id = e.id AND c.outcome = $4
		     RETURNING c.*
		 )
		 SELECT `+caseStepColumns+` FROM ended ORDER BY id`, ids, found, cases.StepHandedUp, cases.StepInProgress)
}

// stepExpired is the Found of a step of rung that ended at due, after
// found, what the step found before: its bound, due less its start, to the
// minute as DurationText writes it, which its rung did not answer within,
// or after which the card still waits on took, the choice the rung took
// since (tookSince).
func stepExpired(found string, rung int, took string, started, due time.Time) string {
	expired := expiredWords(rung, took, due.Sub(started))
	if found == "" {
		return expired
	}
	return found + ", then " + expired
}

// expiredWords say how a step of rung ended at its bound, after bound: its
// rung did not answer, or it took took, a choice that keeps the card
// waiting.
func expiredWords(rung int, took string, bound time.Duration) string {
	if took != "" {
		return fmt.Sprintf("rung %d took %s and the card still waits after %s", rung, took, textutil.DurationText(bound.Round(time.Minute)))
	}
	return expiredMark + textutil.DurationText(bound.Round(time.Minute))
}

// tookSince is the decision of the newest step of st's rung that resolved
// after st on its case, among steps: a choice that kept the card waiting,
// such as rerun_again. "" for none.
func tookSince(steps []cases.CaseStep, st cases.CaseStep) string {
	for k := len(steps) - 1; k >= 0; k-- {
		if s := steps[k]; s.CaseID == st.CaseID && s.Rung == st.Rung && s.ID > st.ID && s.Outcome == cases.StepResolved {
			return s.Decision
		}
	}
	return ""
}

// caseAnswer is the action of a case an answer row resolved: an answer
// comment, or a press that names no action.
const CaseAnswer = "answer"

// ErrCaseEnded refuses an answer on a case that ended: Case says how.
type ErrCaseEnded struct {
	Case cases.Case
	Card string
}

func (e ErrCaseEnded) Error() string {
	c := e.Case
	words := caseWords(cmp.Or(e.Card, c.TaskID), cases.Case{Kind: c.Kind})
	if c.Resolution == nil || c.ResolvedAt == nil {
		return fmt.Sprintf("%s is %s", words, c.Status)
	}
	at := e.Moments()[0].Words()
	if c.Status == cases.CaseWithdrawn {
		return fmt.Sprintf("%s was withdrawn at %s: %s", words, at, c.Resolution.Reason)
	}
	return fmt.Sprintf("%s was resolved by %s with %s at %s", words, c.Resolution.By, c.Resolution.Action, at)
}

// Moments are the instants the refusal names: when the case ended, none
// for a case with no resolution.
func (e ErrCaseEnded) Moments() kernel.Moments {
	if e.Case.Resolution == nil || e.Case.ResolvedAt == nil {
		return nil
	}
	return kernel.Moments{{At: e.Case.ResolvedAt.UTC(), Layout: kernel.LayoutClock}}
}

// CaseDraw is what an answer on Rung draws beside its resolution: a raise
// of the card's ceiling by Raise (0 for none), then Extend's sessions and
// agent time, then FundEUR into the budget, which the card's
// ceiling bounds, else PolicyCeiling. CardBound and Pool are the card's
// draw bound, which rungs 0 and 1 draw within, and the project's month of
// draws, which rungs 0 to 2 draw within. Below are the rooms of the counts
// under the one asked, with the money as asked, smallest first, among
// which a refusal past a bound names the largest that fits; none for a
// draw no room made. RunGrants: the card's run grants
// Extend's sessions and agent time itself, so the rows record them against
// the pool and the card's row raises neither. Event is the rows'
// repository, issue, actor, via and detail.
type CaseDraw struct {
	Rung          int
	Raise         float64
	Extend        policy.Draw
	FundEUR       float64
	PolicyCeiling float64
	CardBound     policy.Draw
	Pool          policy.Draw
	Below         []cases.Room
	RunGrants     bool
	Event         kernel.Event
}

// amount is what d takes from the pool: its sessions, agent time and
// money, the raise's included.
func (d CaseDraw) amount() policy.Draw {
	return d.Extend.Plus(policy.Draw{EUR: d.FundEUR + d.Raise})
}

// rows are d's events: the ceiling's, the extend's and the fund's. A
// raise moves no money, so its row is no draw from the pool.
func (d CaseDraw) rows() (ceiling, extend, fund kernel.Event) {
	ceiling, extend, fund = d.Event, d.Event, d.Event
	ceiling.Detail = maps.Clone(d.Event.Detail)
	delete(ceiling.Detail, "pool")
	extend.Kind, fund.Kind = kernel.EventCardExtended, kernel.EventCardFunded
	return ceiling, extend, fund
}

// ResolveCase ends live case id by r, withdrawn when r withdraws it,
// else resolved, its in-progress steps with it, and in the same
// transaction writes draw d for the case's card and appends step st (nil
// for none). A case the webhook's copy of r's answer comment
// (r.Args["comment"]) resolved first as a plain answer is resolved again
// by r. A step st that names an in-progress step (ID set) is that step
// ended with st's content, not a second step. sig, nil for none, is the
// case_resolved the card's run is told, pending until a send delivers it.
// A case that ended otherwise is ErrCaseEnded, no case ErrNotFound.
func (s *storeBase) ResolveCase(ctx context.Context, id int64, r cases.CaseResolution, d *CaseDraw, st *cases.CaseStep, sig *activityio.TaskSignal) error {
	comment, _ := sessionfacts.ToInt(r.Args["comment"])
	status, outcome := cases.CaseResolved, cases.StepResolved
	if r.Action == cases.ActWithdraw {
		status, outcome = cases.CaseWithdrawn, cases.StepWithdrawn
	}
	return s.commitRows(ctx, func(tx *sql.Tx) ([]kernel.Event, error) {
		taskID, err := endCase(ctx, tx, id, status, outcome, r, int64(comment))
		if errors.Is(err, kernel.ErrNotFound) {
			c, cerr := scanCase(tx.QueryRowContext(ctx, `SELECT `+CasesColumns+` FROM cases WHERE id = $1`, id))
			if errors.Is(cerr, sql.ErrNoRows) {
				return nil, fmt.Errorf("case %d: %w", id, kernel.ErrNotFound)
			}
			if cerr != nil {
				return nil, cerr
			}
			return nil, ErrCaseEnded{Case: c}
		}
		if err != nil {
			return nil, err
		}
		var rows []kernel.Event
		if d != nil {
			if rows, err = s.drawCase(ctx, tx, taskID, *d); err != nil {
				return nil, err
			}
		}
		if sig != nil {
			if err := pendCaseSignal(ctx, tx, id, taskID, stepnames.SignalCaseResolved, *sig); err != nil {
				return nil, err
			}
		}
		if st != nil {
			step := *st
			step.CaseID = id
			if step.ID != 0 {
				if err := endOwnStep(ctx, tx, step); err != nil {
					return nil, err
				}
			} else if _, err := appendCaseStep(ctx, tx, step); err != nil {
				return nil, err
			}
		}
		return rows, nil
	})
}

// endOwnStep writes what step st did over the row of the in-progress step
// it names, which the case's end ended with its outcome alone.
func endOwnStep(ctx context.Context, tx *sql.Tx, st cases.CaseStep) error {
	read, err := toJSON(kernel.NonNil(st.Read))
	if err != nil {
		return err
	}
	did, err := toJSON(kernel.NonNil(st.Did))
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE case_steps SET outcome = $3, read = $4::jsonb, found = $5, did = $6::jsonb, decision = $7, grounds = $8, cost_eur = $9, actor = $10, ended_at = now()
		 WHERE id = $1 AND case_id = $2`,
		st.ID, st.CaseID, st.Outcome, read, st.Found, did, st.Decision, st.Grounds, st.CostEUR, st.Actor)
	return OneRow(res, err, fmt.Sprintf("case step %d", st.ID))
}

// drawCase writes d for card taskID inside tx once its rung's bounds fit
// it (drawFits), the raise first, and answers the rows it wrote: a row its
// identity dropped (ID 0) is no row to publish.
func (s *storeBase) drawCase(ctx context.Context, tx *sql.Tx, taskID string, d CaseDraw) ([]kernel.Event, error) {
	if err := s.drawFits(ctx, tx, taskID, d); err != nil {
		return nil, err
	}
	ceiling, extend, fund := d.rows()
	var rows []kernel.Event
	wrote := func(stored kernel.Event) {
		if stored.ID != 0 {
			rows = append(rows, stored)
		}
	}
	if d.Raise != 0 {
		stored, err := s.raiseCeiling(ctx, tx, taskID, d.Raise, d.PolicyCeiling, ceiling)
		if err != nil {
			return nil, err
		}
		wrote(stored)
	}
	if !d.Extend.IsZero() {
		_, _, stored, err := s.extendCard(ctx, tx, taskID, d.Extend, d.RunGrants, extend)
		if err != nil {
			return nil, err
		}
		wrote(stored)
	}
	if d.FundEUR > 0 {
		_, _, stored, err := s.fundCard(ctx, tx, taskID, d.FundEUR, d.PolicyCeiling, fund)
		if err != nil {
			return nil, err
		}
		wrote(stored)
	}
	return rows, nil
}

func resolveCase(ctx context.Context, q rowQuerier, id int64, r cases.CaseResolution) error {
	_, err := endCase(ctx, q, id, cases.CaseResolved, cases.StepResolved, r, 0)
	return err
}

// WithdrawCase ends live case id as withdrawn by the factory for reason,
// and its in-progress steps with it; ErrNotFound when the case is not
// live.
func (s *storeBase) WithdrawCase(ctx context.Context, id int64, reason string) error {
	return withdrawCase(ctx, s.db, id, reason)
}

func withdrawCase(ctx context.Context, q rowQuerier, id int64, reason string) error {
	_, err := endCase(ctx, q, id, cases.CaseWithdrawn, cases.StepWithdrawn, cases.CaseResolution{By: kernel.FactoryDecider, Rung: 0, Action: "withdraw", Reason: reason}, 0)
	return err
}

// endCase ends case id with status by r, its in-progress steps with
// outcome, and answers its card. It ends a live case, and with answered
// set also a case the webhook's copy of that answer comment resolved as a
// plain answer. Any other case is ErrNotFound.
func endCase(ctx context.Context, q rowQuerier, id int64, status, outcome string, r cases.CaseResolution, answered int64) (string, error) {
	b, err := toJSON(r)
	if err != nil {
		return "", err
	}
	var taskID string
	err = q.QueryRowContext(ctx,
		`WITH ended AS (
		     UPDATE cases SET status = $2, resolved_at = now(), resolution = $3::jsonb
		     WHERE id = $1 AND (`+cases.CaseLive+` OR $6::bigint <> 0 AND status = $7 AND resolution->>'action' = $8
		         AND resolution->'args'->>'comment' = $6::bigint::text)
		     RETURNING id, task_id
		 ), steps AS (
		     UPDATE case_steps SET outcome = $4, ended_at = now() WHERE case_id IN (SELECT id FROM ended) AND outcome = $5
		 )
		 SELECT task_id FROM ended`,
		id, status, b, outcome, cases.StepInProgress, answered, cases.CaseResolved, CaseAnswer).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("live case %d: %w", id, kernel.ErrNotFound)
	}
	return taskID, err
}

// CaseByID is case id; ErrNotFound when there is none.
func (s *storeBase) CaseByID(ctx context.Context, id int64) (cases.Case, error) {
	c, err := scanCase(s.db.QueryRowContext(ctx, `SELECT `+CasesColumns+` FROM cases WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return cases.Case{}, fmt.Errorf("case %d: %w", id, kernel.ErrNotFound)
	}
	return c, err
}

// OpenCasesOf are the open and at_human cases of task taskID, oldest
// first.
func (s *storeBase) OpenCasesOf(ctx context.Context, taskID string) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE task_id = $1 AND `+cases.CaseLive+` ORDER BY id`, taskID)
}

// CasesOf are every case of task taskID, oldest first.
func (s *storeBase) CasesOf(ctx context.Context, taskID string) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE task_id = $1 ORDER BY id`, taskID)
}

// OpenCasesIn are the open and at_human cases of repository, oldest
// first.
func (s *storeBase) OpenCasesIn(ctx context.Context, repository string) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE repository = $1 AND `+cases.CaseLive+` ORDER BY id`, repository)
}

// OpenCasesOfKinds are the open and at_human cases of kinds in every
// repository whose card has not ended, oldest first.
func (s *storeBase) OpenCasesOfKinds(ctx context.Context, kinds ...casekinds.CaseKind) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases c WHERE `+cases.CaseLive+` AND kind = ANY($1::text[])
		AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = c.task_id AND t.status = ANY($2)) ORDER BY id`, kindNames(kinds), cases.FinalStatuses)
}

// kindNames are kinds as the text a query's array parameter takes.
// kindsWhere are the kinds whose row holds, in table order.
func kindsWhere(hold func(cases.CaseKindRow) bool) []casekinds.CaseKind {
	var out []casekinds.CaseKind
	for _, r := range cases.KindTable {
		if hold(r) {
			out = append(out, r.Kind)
		}
	}
	return out
}

func kindNames(kinds []casekinds.CaseKind) []string {
	out := make([]string, len(kinds))
	for i, k := range kinds {
		out[i] = string(k)
	}
	return out
}

// QueryCases are the cases rows query selects, its columns CasesColumns.
func (s *storeBase) QueryCases(ctx context.Context, query string, args ...any) ([]cases.Case, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cases.Case
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const caseStepColumns = `id, case_id, rung, actor, started_at, ended_at, read, found, did, decision, grounds, cost_eur::float8, outcome, due_at, comment_id`

// CaseSteps are the steps of case caseID, oldest first.
func (s *storeBase) CaseSteps(ctx context.Context, caseID int64) ([]cases.CaseStep, error) {
	return s.caseSteps(ctx, `SELECT `+caseStepColumns+` FROM case_steps WHERE case_id = $1 ORDER BY id`, caseID)
}

func (s *storeBase) caseSteps(ctx context.Context, query string, args ...any) ([]cases.CaseStep, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cases.CaseStep
	for rows.Next() {
		var st cases.CaseStep
		var read, did []byte
		if err := rows.Scan(&st.ID, &st.CaseID, &st.Rung, &st.Actor, &st.StartedAt, &st.EndedAt, &read, &st.Found, &did,
			&st.Decision, &st.Grounds, &st.CostEUR, &st.Outcome, &st.DueAt, &st.CommentID); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(read, &st.Read); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(did, &st.Did); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// FreezeCards lists the freeze cards (source provider_freeze) in status,
// every repository's, in id order.
func (s *ladderStore) FreezeCards(ctx context.Context, status string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE source = $1 AND status = $2 ORDER BY id`, kernel.SourceFreezeCard, status)
}

// WaitCaseStep puts in-progress step id on the model provider's wait with
// found as its words: no due ends it and its case gets no wake, until
// RearmCaseSteps. A step already waiting keeps when its wait began.
// ErrNotFound when the step is not in progress.
func (s *ladderStore) WaitCaseStep(ctx context.Context, id int64, found string) error {
	res, err := s.db.ExecContext(ctx, `WITH step AS (
			UPDATE case_steps SET due_at = NULL, waiting_since = COALESCE(waiting_since, now()), found = $2 WHERE id = $1 AND outcome = $3 RETURNING case_id)
		UPDATE cases SET next_wake_at = NULL WHERE id = (SELECT case_id FROM step)`, id, found, cases.StepInProgress)
	return OneRow(res, err, fmt.Sprintf("in-progress step %d", id))
}

// ProviderWaits lists the rung-2 steps in progress of every repository
// that waits on its model provider, the oldest wait first and the steps
// still running to their due last.
func (s *ladderStore) ProviderWaits(ctx context.Context) ([]WaitingStep, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.case_id, c.task_id, t.repository, t.issue_number, c.kind, c.problem, s.waiting_since, s.found
		FROM case_steps s JOIN cases c ON c.id = s.case_id JOIN tasks t ON t.id = c.task_id
		WHERE s.rung = 2 AND s.outcome = $1 AND t.repository IN (
			SELECT t2.repository FROM case_steps s2 JOIN cases c2 ON c2.id = s2.case_id JOIN tasks t2 ON t2.id = c2.task_id
			WHERE s2.rung = 2 AND s2.outcome = $1 AND s2.waiting_since IS NOT NULL)
		ORDER BY s.waiting_since NULLS LAST, s.id`, cases.StepInProgress)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WaitingStep
	for rows.Next() {
		var w WaitingStep
		var since sql.NullTime
		if err := rows.Scan(&w.StepID, &w.CaseID, &w.TaskID, &w.Repository, &w.Issue, &w.Kind, &w.Problem, &since, &w.Found); err != nil {
			return nil, err
		}
		w.Since = since.Time
		out = append(out, w)
	}
	return out, rows.Err()
}

// RearmCaseSteps ends the wait of steps ids at a new due, an open case's
// wake with it, and answers the ids it re-armed.
func (s *ladderStore) RearmCaseSteps(ctx context.Context, ids []int64, due time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `WITH ended AS (
			UPDATE case_steps SET due_at = $2, waiting_since = NULL WHERE id = ANY($1::bigint[]) AND outcome = $3 AND waiting_since IS NOT NULL RETURNING id, case_id),
		woken AS (UPDATE cases SET next_wake_at = $2 WHERE status = $4 AND id IN (SELECT case_id FROM ended) RETURNING id)
		SELECT id FROM ended`, ids, due, cases.StepInProgress, cases.CaseOpen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ProviderOutageCards lists the provider outage cards, every repository's
// in any status, newest first.
func (s *ladderStore) ProviderOutageCards(ctx context.Context) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE source = $1 ORDER BY created_at DESC, id DESC`, kernel.SourceProviderOutage)
}
