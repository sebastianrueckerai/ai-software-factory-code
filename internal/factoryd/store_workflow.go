package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// workflowStore is the workflow part's store: its SQL on the base's pool.
type workflowStore struct{ *storeBase }

// RoomWaiters lists every project's cards waiting queued for room on the
// nodes, the placer's Cards: a card that stands first in the line
// (firstForRoom) with the zero time as its QueueSince, then the longest
// waiting first (queue_since, then id).
func (s *workflowStore) RoomWaiters(ctx context.Context) ([]kernel.Task, error) {
	cards, err := s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+`
		FROM tasks WHERE `+boundCards+` AND status = 'queued' AND hold_at IS NULL AND queue_since IS NOT NULL
			AND starts_with(queue_reason, $1)
		ORDER BY source <> $2, queue_since, id`, sessionfacts.NodeWaitReason, kernel.SourceMainFix) // #nosec G202 -- boundCards is built from constants
	for i := range cards {
		if firstForRoom(cards[i]) {
			cards[i].QueueSince = &time.Time{}
		}
	}
	return cards, err
}

// firstForRoom reports whether card t stands first in the line for room: the
// repair card of a red main, since no card of its project merges before it.
func firstForRoom(t kernel.Task) bool { return t.Source == kernel.SourceMainFix }

// EnterQueue puts taskID at the end of project's merge queue for the branch it
// merges into unless it is in it, and answers its place. A card that ends or
// ended takes none: ErrNotFound.
func (s *workflowStore) EnterQueue(ctx context.Context, project, taskID string) (QueueSpot, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO merge_queue (project, task_id, base) SELECT $1, id, CASE WHEN integration THEN 'main' ELSE base END FROM tasks WHERE id = $2 AND status NOT IN ('closing', 'done', 'failed', 'closed') ON CONFLICT (task_id) DO NOTHING`, project, taskID)
	if err != nil {
		return QueueSpot{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return QueueSpot{}, err
	}
	spot := QueueSpot{New: n == 1}
	err = s.db.QueryRowContext(ctx, `SELECT me.entered_at, (SELECT count(*) FROM merge_queue o WHERE (o.project, o.base) = (me.project, me.base)
		AND (o.entered_at, o.task_id) < (me.entered_at, me.task_id)) FROM merge_queue me JOIN tasks t ON t.id = me.task_id
		WHERE me.task_id = $1 AND t.status NOT IN ('closing', 'done', 'failed', 'closed')`, taskID).Scan(&spot.EnteredAt, &spot.Ahead)
	if errors.Is(err, sql.ErrNoRows) {
		err = kernel.ErrNotFound
	}
	return spot, err
}

// QueueHead is the task holding the turn of project's queue for branch base.
func (s *workflowStore) QueueHead(ctx context.Context, project, base string) (string, bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT task_id FROM merge_queue WHERE project = $1 AND base = $2 ORDER BY entered_at, task_id LIMIT 1`, project, base).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

// MergeQueuePlaces answers the place of every task in any project's merge
// queue, as EnterQueue gives the turn: ordered as QueueHead orders them,
// except that a paused queue, always main's, puts its pause's own cards first
// and holds every other task behind them.
func (s *workflowStore) MergeQueuePlaces(ctx context.Context) (map[string]activityio.QueuePlace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.task_id, r.ahead, r.head, COALESCE(h.issue_number, 0) FROM (
		SELECT q.task_id,
			CASE WHEN q.is_pause THEN 0
			     ELSE row_number() OVER (PARTITION BY q.project, q.base, q.is_pause ORDER BY q.entered_at, q.task_id) - 1 + q.paused::int END AS ahead,
			CASE WHEN q.paused THEN q.pause_head ELSE first_value(q.task_id) OVER (PARTITION BY q.project, q.base ORDER BY q.entered_at, q.task_id) END AS head
		FROM (SELECT mq.project, mq.base, mq.task_id, mq.entered_at, p.project IS NOT NULL AS paused,
			COALESCE(mq.task_id IN (p.fix_task, p.revert_task), false) AS is_pause,
			CASE WHEN EXISTS (SELECT 1 FROM merge_queue f WHERE f.task_id = p.fix_task) THEN p.fix_task
			     WHEN EXISTS (SELECT 1 FROM merge_queue f WHERE f.task_id = p.revert_task) THEN p.revert_task
			     WHEN p.fix_task <> '' THEN p.fix_task ELSE COALESCE(p.revert_task, '') END AS pause_head
			FROM merge_queue mq LEFT JOIN queue_pauses p ON p.project = mq.project AND mq.base = 'main') q) r
		LEFT JOIN tasks h ON h.id = r.head`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]activityio.QueuePlace{}
	for rows.Next() {
		var id string
		var p activityio.QueuePlace
		if err := rows.Scan(&id, &p.Ahead, &p.HeadTask, &p.HeadIssue); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

// LeaveQueue takes taskID out of its project's merge queue for branch base;
// left: it was in one.
func (s *workflowStore) LeaveQueue(ctx context.Context, taskID string) (project, base string, left bool, err error) {
	err = s.db.QueryRowContext(ctx, `DELETE FROM merge_queue WHERE task_id = $1 RETURNING project, base`, taskID).Scan(&project, &base)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return project, base, err == nil, err
}

// WaitingQueueHeads are the heads of every merge queue still in gate
// merge-queue: their turn came and no signal has woken them yet.
func (s *workflowStore) WaitingQueueHeads(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT h.task_id FROM (SELECT DISTINCT ON (project, base) task_id FROM merge_queue
		ORDER BY project, base, entered_at, task_id) h JOIN tasks t ON t.id = h.task_id WHERE t.gate = $1 ORDER BY h.task_id`, gateresults.GateMergeQueue)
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

// ImagePark is task's latest park on an image.
func (s *workflowStore) ImagePark(ctx context.Context, task string) (activityio.ImagePark, bool, error) {
	parks, err := s.imageParks(ctx, `SELECT `+imageParkColumns+`WHERE p.task = $1`, task)
	if err != nil || len(parks) == 0 {
		return activityio.ImagePark{}, false, err
	}
	return parks[0], true, nil
}

// OpenImageParks are the parks that wait of cards that have not ended,
// the oldest first.
func (s *workflowStore) OpenImageParks(ctx context.Context) ([]activityio.ImagePark, error) {
	return s.imageParks(ctx, `SELECT `+imageParkColumns+openParks+`ORDER BY p.created_at, p.task`, cases.FinalStatuses)
}

// ProjectImageParks are OpenImageParks of project's cards.
func (s *workflowStore) ProjectImageParks(ctx context.Context, project string) ([]activityio.ImagePark, error) {
	return s.imageParks(ctx, `SELECT `+imageParkColumns+openParks+`AND p.project = $2 ORDER BY p.created_at, p.task`, cases.FinalStatuses, project)
}

func (s *workflowStore) imageParks(ctx context.Context, query string, args ...any) ([]activityio.ImagePark, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activityio.ImagePark
	for rows.Next() {
		var p activityio.ImagePark
		if err := rows.Scan(&p.Task, &p.Project, &p.Target, &p.Tool, &p.Need, &p.ToolTask, &p.ToolIssue, &p.Refused, &p.RefusedKind, &p.CreatedAt, &p.WokenAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ParkImage records park p as its task's latest, parked now: waiting
// (waits), else woken at once, as a refusal is.
func (s *workflowStore) ParkImage(ctx context.Context, p activityio.ImagePark, waits bool) (activityio.ImagePark, error) {
	err := s.db.QueryRowContext(ctx, `INSERT INTO image_parks (task, project, target, tool, need, tool_task, refused, refused_kind, created_at, woken_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $9, now(), CASE WHEN $8 THEN NULL ELSE now() END)
		ON CONFLICT (task) DO UPDATE SET project = EXCLUDED.project, target = EXCLUDED.target, tool = EXCLUDED.tool, need = EXCLUDED.need,
			tool_task = EXCLUDED.tool_task, refused = EXCLUDED.refused, refused_kind = EXCLUDED.refused_kind, created_at = EXCLUDED.created_at, woken_at = EXCLUDED.woken_at
		RETURNING created_at, woken_at`, p.Task, p.Project, p.Target, p.Tool, p.Need, p.ToolTask, p.Refused, waits, p.RefusedKind).Scan(&p.CreatedAt, &p.WokenAt)
	return p, err
}

// WakeImagePark wakes task's park of created, with refused as why no image
// comes and kind as its kind; a later park, or one woken already, stays as
// it is.
func (s *workflowStore) WakeImagePark(ctx context.Context, task string, created time.Time, refused string, kind activityio.ParkRefusalKind) error {
	_, err := s.db.ExecContext(ctx, `UPDATE image_parks SET woken_at = now(), refused = $3, refused_kind = $4 WHERE task = $1 AND created_at = $2 AND woken_at IS NULL`,
		task, created, refused, kind)
	return err
}

// OpenToolCard is the card of repository that adds a tool to image target
// and has not ended or merged: the tool card, or the card that continues
// it (a retry's replacement, a successor, a hand-over), which carries its
// image.
func (s *workflowStore) OpenToolCard(ctx context.Context, repository, target string) (kernel.Task, bool, error) {
	tasks, err := s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1
		AND tool_image = $2 AND status <> ALL($3) AND status <> 'merged'
		ORDER BY created_at DESC LIMIT 1`, repository, target, cases.FinalStatuses)
	if err != nil || len(tasks) == 0 {
		return kernel.Task{}, false, err
	}
	return tasks[0], true, nil
}

// ImageReadAt is when a pass last read key as the desired key of project's
// image, zero when none did.
func (s *workflowStore) ImageReadAt(ctx context.Context, project, image, key string) (time.Time, error) {
	var at sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT read_at FROM image_builds WHERE project = $1 AND image = $2 AND key = $3`, project, image, key).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return at.Time, err
}

// SetTaskImageName sets the project image task id runs on, by name.
func (s *workflowStore) SetTaskImageName(ctx context.Context, id, image string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET image = $2 WHERE id = $1`, id, image)
	return OneRow(res, err, "task "+id)
}

// imageParkColumns reads an image_parks row p with its tool card's issue.
const imageParkColumns = `p.task, p.project, p.target, p.tool, p.need, p.tool_task, COALESCE(t.issue_number, 0), p.refused, p.refused_kind, p.created_at, p.woken_at
	FROM image_parks p LEFT JOIN tasks t ON t.id = p.tool_task `

// openParks selects the parks that wait of cards that have not ended.
const openParks = `JOIN tasks a ON a.id = p.task WHERE p.woken_at IS NULL AND a.status <> ALL($1) AND a.status <> 'merged' `

// RetireKeySpend keeps spend, the spend of keys by task id, with each
// task the store holds, and runs del, which deletes those keys, in the
// same transaction: the spend counts once, on the keys or kept, and both
// settlements read it.
func (s *workflowStore) RetireKeySpend(ctx context.Context, spend map[string]float64, del func() error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	for _, id := range slices.Sorted(maps.Keys(spend)) {
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET retired_spend_eur = retired_spend_eur + $2 WHERE id = $1`, id, spend[id]); err != nil {
			return err
		}
	}
	if err := del(); err != nil {
		return err
	}
	return tx.Commit()
}
