package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// planningStore is the planning part's store: its SQL on the base's pool.
type planningStore struct{ *storeBase }

func (s *planningStore) AddTaskDeps(ctx context.Context, id string, dependsOn []string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_deps (task_id, depends_on) SELECT $1, unnest($2::text[]) ON CONFLICT DO NOTHING`, id, dependsOn)
	return err
}

func (s *planningStore) RemoveTaskDeps(ctx context.Context, id string, dependsOn []string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM task_deps WHERE task_id = $1 AND depends_on = ANY($2::text[])`, id, dependsOn)
	return err
}

func (s *planningStore) SetRevisionWait(ctx context.Context, id, line string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET queue_reason = $2, queue_factory = false
		WHERE id = $1 AND status = 'waiting-deps' AND queue_reason <> $2 AND ($2 <> '' OR starts_with(queue_reason, $3))`, id, line, plans.RevisionWaitLine)
	return err
}

// dependencyMet is the SQL test that the work of the card of row dep is in the
// base of the card of row t, which depends on it, so that card starts
// (kernel.Task.Lands): done, which a card without a pull request reaches at
// once, or merged into main or into t's own base.
func dependencyMet(dep, t string) string {
	return `(` + dep + `.status = 'done' OR ` + dep + `.status = 'merged' AND ` + dep + `.base IN ('main', ` + t + `.base))`
}

// OpenDependencies are the cards task id waits for: their work is not in its base.
func (s *planningStore) OpenDependencies(ctx context.Context, id string) ([]plans.Dependency, error) {
	return s.dependencies(ctx, `SELECT t.id, t.issue_number, COALESCE(t.plan_key, ''), t.status
		FROM task_deps d JOIN tasks t ON t.id = d.depends_on JOIN tasks me ON me.id = d.task_id
		WHERE d.task_id = $1 AND NOT `+dependencyMet("t", "me")+` ORDER BY t.issue_number, t.id`, id)
}

// Dependencies are the cards task id depends on, those it waits for first.
func (s *planningStore) Dependencies(ctx context.Context, id string) ([]plans.Dependency, error) {
	return s.dependencies(ctx, `SELECT t.id, t.issue_number, COALESCE(t.plan_key, ''), t.status
		FROM task_deps d JOIN tasks t ON t.id = d.depends_on JOIN tasks me ON me.id = d.task_id
		WHERE d.task_id = $1 ORDER BY `+dependencyMet("t", "me")+`, t.issue_number, t.id`, id)
}

// Dependents are the cards that depend on task id.
func (s *planningStore) Dependents(ctx context.Context, id string) ([]plans.Dependency, error) {
	return s.dependencies(ctx, `SELECT t.id, t.issue_number, COALESCE(t.plan_key, ''), t.status
		FROM task_deps d JOIN tasks t ON t.id = d.task_id
		WHERE d.depends_on = $1 ORDER BY t.issue_number, t.id`, id)
}

// dependencies are the cards query selects (id, issue, plan key, status)
// for task id.
func (s *planningStore) dependencies(ctx context.Context, query, id string) ([]plans.Dependency, error) {
	rows, err := s.db.QueryContext(ctx, query, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []plans.Dependency
	for rows.Next() {
		var d plans.Dependency
		if err := rows.Scan(&d.TaskID, &d.Issue, &d.Key, &d.Status); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *planningStore) WaitingDependents(ctx context.Context, id string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT d.task_id FROM task_deps d JOIN tasks t ON t.id = d.task_id
		WHERE d.depends_on = $1 AND t.status = 'waiting-deps' ORDER BY d.task_id`, id)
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

func (s *planningStore) ReplaceCard(ctx context.Context, id, status string, t kernel.Task) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	// the key's unique index holds at every statement: the replaced card lets go first
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET plan_key = NULL WHERE id = $1 AND status = $3 AND plan_key IS NOT DISTINCT FROM NULLIF($2, '')`,
		id, t.PlanKey, status)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	// a card outside a plan has no key to let go: the row lock orders two
	// retries of it, and the second finds the first's replacement
	var replaced bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id = $1)`, t.ID).Scan(&replaced); err != nil || replaced {
		return false, err
	}
	if err := InsertTask(ctx, tx, t, ""); err != nil {
		return false, err
	}
	if err := takeOverEdges(ctx, tx, id, t.ID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *planningStore) CreateSuccessor(ctx context.Context, id string, t kernel.Task) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	if err := InsertTask(ctx, tx, t, ""); err != nil {
		return err
	}
	if err := takeOverEdges(ctx, tx, id, t.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *planningStore) MoveDependents(ctx context.Context, from, to string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `WITH moved AS (
			DELETE FROM task_deps d USING tasks c
			WHERE d.depends_on = $1 AND c.id = d.task_id AND `+kernel.PlanCardRow+` AND c.parent_task = $2
			RETURNING d.task_id),
		added AS (INSERT INTO task_deps (task_id, depends_on) SELECT task_id, $2 FROM moved ON CONFLICT DO NOTHING)
		SELECT task_id FROM moved ORDER BY task_id`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var moved []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		moved = append(moved, id)
	}
	return moved, rows.Err()
}

// addRevision is the statement of AddPlanRevision: plan as task $1's next
// revision unless the newest has its sha $3, which it answers then.
const addRevision = `WITH newest AS (SELECT revision, sha256 FROM plan_revisions WHERE task_id = $1 ORDER BY revision DESC LIMIT 1),
		added AS (INSERT INTO plan_revisions (task_id, revision, plan, sha256)
			SELECT $1, COALESCE((SELECT revision FROM newest), 0) + 1, $2::jsonb, $3
			WHERE NOT EXISTS (SELECT 1 FROM newest WHERE sha256 = $3) RETURNING revision),
		dropped AS (DELETE FROM plan_drafts WHERE task_id = $1 AND EXISTS (SELECT 1 FROM added))
		SELECT revision FROM added UNION ALL SELECT revision FROM newest WHERE sha256 = $3`

func (s *planningStore) AddPlanRevision(ctx context.Context, id string, plan json.RawMessage, sha string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, addRevision, id, []byte(plan), sha).Scan(&n)
	return n, err
}

func (s *planningStore) PlanDraft(ctx context.Context, id string) (PlanDraft, bool, error) {
	return readDraft(ctx, s.db, id, "")
}

// lockDraft is task id's draft read in tx under its row, which it makes
// when the task has none: a *HandedIn when the newest revision is not
// base, or the draft went with a hand-in while tx waited for its row.
func lockDraft(ctx context.Context, tx *sql.Tx, id string, base int) (PlanDraft, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO plan_drafts (task_id, findings) VALUES ($1, '[]') ON CONFLICT (task_id) DO NOTHING`, id); err != nil {
		return PlanDraft{}, err
	}
	d, ok, err := readDraft(ctx, tx, id, " FOR UPDATE")
	if err != nil {
		return PlanDraft{}, err
	}
	var newest int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(revision), 0) FROM plan_revisions WHERE task_id = $1`, id).Scan(&newest); err != nil {
		return PlanDraft{}, err
	}
	if !ok || newest != base {
		return PlanDraft{}, &HandedIn{Revision: newest}
	}
	return d, nil
}

func (s *planningStore) EditPlanDraft(ctx context.Context, id string, base int, edit func(d *PlanDraft) (bool, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	// the draft's row orders the edits of one plan: each reads what the one before stored
	d, err := lockDraft(ctx, tx, id, base)
	if err != nil {
		return err
	}
	held := map[[2]string]DraftItem{}
	for _, it := range d.Items {
		held[[2]string{it.Kind, it.ID}] = it
	}
	if ok, err := edit(&d); err != nil || !ok {
		return err
	}
	fb, err := json.Marshal(append([]string{}, d.Findings...))
	if err != nil {
		return err
	}
	tb, err := json.Marshal(append([]answers.Revert{}, d.TakeOff...))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plan_drafts SET base = $2, handed = $3::text[], take_off = $4::jsonb, findings = $5::jsonb, at = now() WHERE task_id = $1`,
		id, d.Base, append([]string{}, d.Handed...), tb, fb); err != nil {
		return err
	}
	for _, it := range d.Items {
		k := [2]string{it.Kind, it.ID}
		was, ok := held[k]
		delete(held, k)
		if ok && was.Pos == it.Pos && bytes.Equal(was.Body, it.Body) && slices.Equal(was.Findings, it.Findings) {
			continue
		}
		ib, err := json.Marshal(append([]string{}, it.Findings...))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plan_draft_items (task_id, kind, id, pos, body, findings) VALUES ($1, $2, $3, $4, $5::jsonb, $6::jsonb)
			ON CONFLICT (task_id, kind, id) DO UPDATE SET pos = EXCLUDED.pos, body = EXCLUDED.body, findings = EXCLUDED.findings, at = now()`,
			id, it.Kind, it.ID, it.Pos, []byte(it.Body), ib); err != nil {
			return err
		}
	}
	for k := range held {
		if _, err := tx.ExecContext(ctx, `DELETE FROM plan_draft_items WHERE task_id = $1 AND kind = $2 AND id = $3`, id, k[0], k[1]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *planningStore) HandInPlanDraft(ctx context.Context, id string, base int, hand func(d PlanDraft) (json.RawMessage, string, error)) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	d, err := lockDraft(ctx, tx, id, base)
	if err != nil {
		return 0, err
	}
	plan, sha, err := hand(d)
	if err != nil || plan == nil {
		return 0, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, addRevision, id, []byte(plan), sha).Scan(&n); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plan_drafts WHERE task_id = $1`, id); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// readDraft is task id's draft as db reads it, with lock after its row's
// select.
func readDraft(ctx context.Context, db interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, id, lock string) (PlanDraft, bool, error) {
	d := PlanDraft{TaskID: id}
	var takeOff, findings []byte
	err := db.QueryRowContext(ctx, `SELECT base, handed, take_off, findings FROM plan_drafts WHERE task_id = $1`+lock, id).Scan(&d.Base, pgtype.NewMap().SQLScanner(&d.Handed), &takeOff, &findings)
	if errors.Is(err, sql.ErrNoRows) {
		return PlanDraft{}, false, nil
	}
	if err != nil {
		return PlanDraft{}, false, err
	}
	if err := json.Unmarshal(findings, &d.Findings); err != nil {
		return PlanDraft{}, false, err
	}
	if err := json.Unmarshal(takeOff, &d.TakeOff); err != nil {
		return PlanDraft{}, false, err
	}
	rows, err := db.QueryContext(ctx, `SELECT kind, id, pos, body, findings FROM plan_draft_items WHERE task_id = $1 ORDER BY kind, pos`, id)
	if err != nil {
		return PlanDraft{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var it DraftItem
		var found []byte
		if err := rows.Scan(&it.Kind, &it.ID, &it.Pos, &it.Body, &found); err != nil {
			return PlanDraft{}, false, err
		}
		if err := json.Unmarshal(found, &it.Findings); err != nil {
			return PlanDraft{}, false, err
		}
		d.Items = append(d.Items, it)
	}
	return d, true, rows.Err()
}

func (s *planningStore) PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error) {
	var p plans.PlanRevision
	var plan []byte
	err := s.db.QueryRowContext(ctx, `SELECT task_id, revision, plan, sha256, created_at FROM plan_revisions
		WHERE task_id = $1 AND ($2 = 0 OR revision = $2) ORDER BY revision DESC LIMIT 1`, id, n).Scan(&p.TaskID, &p.Revision, &plan, &p.SHA256, &p.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return plans.PlanRevision{}, false, nil
	}
	p.Plan = plan
	return p, err == nil, err
}

// PlanRound is the round that wrote revision of plan id: the sessions the
// plan started after the revision before it, their time to their last
// ledger row, and the plan's ledger money in the same span; zero for a
// revision not recorded.
func (s *planningStore) PlanRound(ctx context.Context, id string, revision int) (cardfaces.PlanRound, error) {
	r := cardfaces.PlanRound{Revision: revision}
	var secs float64
	err := s.db.QueryRowContext(ctx, `WITH w AS (
			SELECT COALESCE((SELECT created_at FROM plan_revisions WHERE task_id = $1 AND revision = $2 - 1), '-infinity') AS since,
				(SELECT created_at FROM plan_revisions WHERE task_id = $1 AND revision = $2) AS upto),
		ran AS (SELECT s.id, s.created_at FROM sessions s, w WHERE s.task_id = $1 AND s.created_at > w.since AND s.created_at <= w.upto)
		SELECT (SELECT count(*) FROM ran),
			(SELECT COALESCE(sum(extract(epoch FROM l.last - ran.created_at)), 0)::float8 FROM ran
				JOIN (SELECT session, max(created_at) AS last FROM ledger WHERE task_id = $1 GROUP BY session) l ON l.session = ran.id),
			(SELECT COALESCE(sum(eur), 0)::float8 FROM ledger, w WHERE task_id = $1 AND created_at > w.since AND created_at <= w.upto)`,
		id, revision).Scan(&r.Sessions, &secs, &r.EUR)
	r.Time = time.Duration(secs * float64(time.Second))
	return r, err
}

func (s *planningStore) PutPlanQuestions(ctx context.Context, id string, revision int, qs []plans.PlanQuestion) (bool, error) {
	b, err := json.Marshal(qs)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO plan_questions (task_id, revision, idx, text, choices, kind, recommended, grounds, changes, offer_labels)
		SELECT $1, $2, i, q->>'text', q->'choices', 'question', COALESCE(q->>'recommended', ''), COALESCE(q->>'grounds', ''), COALESCE(q->'changes', '[]'::jsonb), q->'offer_labels'
		FROM jsonb_array_elements($3::jsonb) WITH ORDINALITY AS a(q, i) ON CONFLICT DO NOTHING`, id, revision, b)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// AppendPlanQuestion appends factoryd's own question q to revision's
// questions, after those it holds: of q's kind, confirmation or intent, the
// index after the last question the revision holds, nothing when it has
// one of that kind already (an activity retry).
func (s *planningStore) AppendPlanQuestion(ctx context.Context, id string, revision int, q plans.PlanQuestion) (int, bool, error) {
	b, err := json.Marshal(q)
	if err != nil {
		return 0, false, err
	}
	var idx int
	err = s.db.QueryRowContext(ctx, `INSERT INTO plan_questions (task_id, revision, idx, text, choices, kind, recommended, grounds, changes, intent, change)
		SELECT $1, $2, COALESCE(MAX(idx), 0) + 1, $3::jsonb->>'text', COALESCE(NULLIF($3::jsonb->'choices', 'null'::jsonb), '[]'::jsonb), $3::jsonb->>'kind',
			COALESCE($3::jsonb->>'recommended', ''), COALESCE($3::jsonb->>'grounds', ''), COALESCE($3::jsonb->'changes', '[]'::jsonb),
			COALESCE($3::jsonb->>'intent', ''), COALESCE($3::jsonb->'change', '[]'::jsonb)
		FROM plan_questions WHERE task_id = $1 AND revision = $2
		HAVING NOT EXISTS (SELECT 1 FROM plan_questions WHERE task_id = $1 AND revision = $2 AND kind = $3::jsonb->>'kind')
		RETURNING idx`, id, revision, b).Scan(&idx)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return idx, true, nil
}

// PlanConfirmed is the newest of plan task id's revisions whose
// confirmation question is decided confirm, and whether there is one: a
// later revision is judged against it.
func (s *planningStore) PlanConfirmed(ctx context.Context, id string) (int, bool, error) {
	var revision sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT max(revision) FROM plan_questions WHERE task_id = $1 AND kind = 'confirmation' AND decision = 'confirm'`, id).Scan(&revision)
	return int(revision.Int64), revision.Valid, err
}

// ConfirmationIndex is revision's confirmation question's index, and
// whether it has one.
func (s *planningStore) ConfirmationIndex(ctx context.Context, id string, revision int) (int, bool, error) {
	var idx int
	err := s.db.QueryRowContext(ctx, `SELECT idx FROM plan_questions WHERE task_id = $1 AND revision = $2 AND kind = 'confirmation'`, id, revision).Scan(&idx)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return idx, true, nil
}

// PutPlanCatches stores revision's hole catches of one kind and finder,
// the recording rule's ledger (the spec-intake concept, roadmap 285),
// after the kind's rows the revision holds: a detail the revision holds
// of the kind already adds nothing, so an activity retry adds nothing and
// a second grant adds its own dues. False when nothing was added.
func (s *planningStore) PutPlanCatches(ctx context.Context, id string, revision int, kind, finder string, details []string) (bool, error) {
	b, err := json.Marshal(details)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO plan_catches (task_id, revision, kind, idx, finder, detail)
		SELECT $1, $2, $3, (SELECT COALESCE(max(idx), 0) FROM plan_catches WHERE task_id = $1 AND revision = $2 AND kind = $3) + row_number() OVER (ORDER BY i), $4, d
		FROM jsonb_array_elements_text($5::jsonb) WITH ORDINALITY AS a(d, i)
		WHERE NOT EXISTS (SELECT 1 FROM plan_catches c WHERE c.task_id = $1 AND c.revision = $2 AND c.kind = $3 AND c.detail = a.d)
		ON CONFLICT DO NOTHING`,
		id, revision, kind, finder, b)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *planningStore) PlanQuestions(ctx context.Context, id string, revision int) ([]plans.PlanQuestion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT text, choices, changes, offer_labels, recommended, grounds, COALESCE(kind, 'question'), intent, change, COALESCE(decision, ''), COALESCE(answer, ''), COALESCE(answered_by, ''), answered_at FROM plan_questions
		WHERE task_id = $1 AND revision = $2 ORDER BY idx`, id, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []plans.PlanQuestion
	for rows.Next() {
		var q plans.PlanQuestion
		var choices, changes, labels, change []byte
		var at sql.NullTime
		if err := rows.Scan(&q.Text, &choices, &changes, &labels, &q.Recommended, &q.Grounds, &q.Kind, &q.Intent, &change, &q.Decision, &q.Answer, &q.AnsweredBy, &at); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(choices, &q.Choices); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(changes, &q.Changes); err != nil {
			return nil, err
		}
		if labels != nil {
			if err := json.Unmarshal(labels, &q.OfferLabels); err != nil {
				return nil, err
			}
		}
		if err := json.Unmarshal(change, &q.Change); err != nil {
			return nil, err
		}
		q.AnsweredAt = at.Time
		out = append(out, q)
	}
	return out, rows.Err()
}

// AnswerPlanQuestions stores every answer in one statement: any bad entry
// — an idx with an answer (ErrAnswered, a confirmation's being its
// decision) or without a question (ErrNotFound) — refuses the whole
// batch, so none is stored. Duplicate entries count once.
func (s *planningStore) AnswerPlanQuestions(ctx context.Context, id string, revision int, answers []PlanAnswer, by string) error {
	if len(answers) == 0 {
		return nil
	}
	b, err := json.Marshal(answers)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	var missing, answered, open int
	if err := tx.QueryRowContext(ctx, `WITH want (idx) AS (SELECT DISTINCT (e->>'idx')::int FROM jsonb_array_elements($3::jsonb) AS a(e)),
 		have AS (SELECT w.idx, ((COALESCE(q.kind, 'question') <> 'confirmation' AND q.answer IS NOT NULL)
 			OR (q.kind = 'confirmation' AND q.decision IS NOT NULL)) AS done FROM want w
 			JOIN plan_questions q ON q.task_id = $1 AND q.revision = $2 AND q.idx = w.idx),
 		miss AS (SELECT count(*) AS n FROM want w WHERE NOT EXISTS (SELECT 1 FROM have h WHERE h.idx = w.idx)),
 		got AS (SELECT count(*) AS n FROM have h WHERE h.done),
 		opn AS (SELECT count(*) AS n FROM have h WHERE NOT h.done)
 		SELECT (SELECT n FROM miss), (SELECT n FROM got), (SELECT n FROM opn)`,
		id, revision, string(b)).Scan(&missing, &answered, &open); err != nil {
		return err
	}
	switch {
	case missing > 0 && open == 0:
		return kernel.ErrNotFound
	case answered > 0:
		return ErrAnswered
	case missing > 0:
		return kernel.ErrNotFound
	}
	res, err := tx.ExecContext(ctx, `UPDATE plan_questions q SET answer = NULLIF(w.text, ''), decision = NULLIF(w.decision, ''), answered_by = $3, answered_at = now()
 		FROM (SELECT (e->>'idx')::int AS idx, e->>'text' AS text, e->>'decision' AS decision FROM jsonb_array_elements($4::jsonb) AS a(e)) AS w
 		WHERE q.task_id = $1 AND q.revision = $2 AND q.idx = w.idx
 		AND ((COALESCE(q.kind, 'question') <> 'confirmation' AND q.answer IS NULL) OR (q.kind = 'confirmation' AND q.decision IS NULL))`, id, revision, by, string(b))
	if err != nil {
		return err
	}
	// an answer that landed after the check holds its row: store none
	if n, err := res.RowsAffected(); err != nil || n != int64(open) {
		return cmp.Or(err, ErrAnswered)
	}
	return tx.Commit()
}

func (s *planningStore) AddPlanIntent(ctx context.Context, id string, e plans.IntentEntry) (int, bool, error) {
	var seq int
	err := s.db.QueryRowContext(ctx, `INSERT INTO plan_intent (task_id, seq, kind, author, text, ref)
		SELECT $1, COALESCE(max(seq), 0) + 1, $2, $3, $4, $5 FROM plan_intent WHERE task_id = $1
		ON CONFLICT (task_id, ref) DO NOTHING RETURNING seq`, id, e.Kind, e.Author, e.Text, e.Ref).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return seq, err == nil, err
}

func (s *planningStore) PlanIntent(ctx context.Context, id string) ([]plans.IntentEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, kind, author, text, ref, at FROM plan_intent WHERE task_id = $1 ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []plans.IntentEntry
	for rows.Next() {
		var e plans.IntentEntry
		if err := rows.Scan(&e.Seq, &e.Kind, &e.Author, &e.Text, &e.Ref, &e.At); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// OpenPlanQuestions is how many of revision's questions wait: a
// confirmation until its decision, every other question until its answer.
func (s *planningStore) OpenPlanQuestions(ctx context.Context, id string, revision int) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM plan_questions WHERE task_id = $1 AND revision = $2
		AND ((kind = 'confirmation' AND decision IS NULL) OR (COALESCE(kind, 'question') <> 'confirmation' AND answer IS NULL))`, id, revision).Scan(&n)
	return n, err
}

func (s *planningStore) CreatePlanCard(ctx context.Context, t kernel.Task) (kernel.Task, error) {
	if err := s.InsertTask(ctx, t, `ON CONFLICT (parent_task, plan_key) WHERE source = 'plan' DO NOTHING`); err != nil {
		return kernel.Task{}, err
	}
	got, ok, err := s.oneTask(ctx, `parent_task = $1 AND source = $2 AND plan_key = $3`, t.Parent, kernel.SourcePlan, t.PlanKey)
	if err == nil && !ok {
		err = fmt.Errorf("card %s of plan %s not found after its insert", t.PlanKey, t.Parent)
	}
	return got, err
}

func (s *planningStore) SetTaskIssue(ctx context.Context, id string, issue int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET issue_number = $2 WHERE id = $1`, id, issue)
	return OneRow(res, err, "task "+id)
}

// takeOverEdges gives card to, inside tx, card from's place at its base and every
// dependency of it, and points every card that waits on from at to, a hold
// whose release card from is too.
func takeOverEdges(ctx context.Context, tx *sql.Tx, from, to string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET base = f.base, integration = f.integration FROM tasks f WHERE tasks.id = $2 AND f.id = $1`, from, to); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_deps (task_id, depends_on) SELECT $2, depends_on FROM task_deps WHERE task_id = $1`,
		from, to); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE task_deps SET depends_on = $2 WHERE depends_on = $1`, from, to); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET hold_release = $2 WHERE hold_release = $1`, from, to)
	return err
}

// ErrAnswered refuses a second answer to a plan's question.
var ErrAnswered = errors.New("the question is answered already")
