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
)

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

// errOpenOnly refuses a case opened at any status but open.
var errOpenOnly = errors.New("OpenCase opens a case only as open: the door moves it to the human")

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

func resolveCase(ctx context.Context, q rowQuerier, id int64, r cases.CaseResolution) error {
	_, err := endCase(ctx, q, id, cases.CaseResolved, cases.StepResolved, r, 0)
	return err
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

const caseStepColumns = `id, case_id, rung, actor, started_at, ended_at, read, found, did, decision, grounds, cost_eur::float8, outcome, due_at, comment_id`
