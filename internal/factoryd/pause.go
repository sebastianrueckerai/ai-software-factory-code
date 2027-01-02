package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// PartPause is the pause of every project for the move of a part that can
// change stored data or is of the base layer: while it holds, no session, no CI
// job and no gate's runner pod starts, and no card merges its pull request. It
// holds while its card is open, or until EndPause.
type PartPause struct {
	CardID string
	Issue  int64
	// Part names what moves, in words.
	Part string
	// Repository is the card's: its CI jobs start, since the move waits for
	// main's checks.
	Repository string
	Since      time.Time
	// Free are the open cards of the project CanaryProject, which it does
	// not hold: they prove the move.
	Free []string
}

// The jobs of the cluster that move a part run in namespaces of their own, and
// each keeps its state in the ConfigMap JobStateMap there.
const (
	GuardNamespace      = "part-guard"
	NodeUpdateNamespace = "node-update"
	JobStateMap         = "state"
)

const canaryRepository = kernel.CanaryProject + "/" + kernel.CanaryProject

// Pauses reads, starts and ends the pause of a part's move.
type Pauses interface {
	// Pause is the pause that holds now, the zero value for none.
	Pause(ctx context.Context) (PartPause, error)
	// StartPause starts the pause for part's card cardID at at and is the
	// time it started, the first one's for a card that started it already.
	StartPause(ctx context.Context, cardID, part string, at time.Time) (time.Time, error)
	// EndPause ends the pause of card cardID, which its card's end does too.
	EndPause(ctx context.Context, cardID string) error
}

// wait is why card id waits for p, "" when p does not hold it.
func (p PartPause) wait(id string) string {
	if p.CardID == "" || slices.Contains(p.Free, id) {
		return ""
	}
	return fmt.Sprintf("%s%s, card #%d: no session, check or merge starts until it ends", sessionfacts.PartWaitReason, p.Part, p.Issue)
}

// holds reports whether p holds the CI jobs of repository: every one's but the
// canary's and the move's own.
func (p PartPause) holds(repository string) bool {
	return p.CardID != "" && repository != canaryRepository && repository != p.Repository
}

// waitJob is why a CI job of repository waits for p, "" when p does not hold
// it.
func (p PartPause) waitJob(repository string) string {
	if !p.holds(repository) {
		return ""
	}
	return p.wait("")
}

func (s *cardStore) Pause(ctx context.Context) (PartPause, error) {
	var p PartPause
	err := s.db.QueryRowContext(ctx, `SELECT p.card_id, t.issue_number, p.part, t.repository, p.since,
			ARRAY(SELECT id FROM tasks WHERE repository = $1 AND status <> ALL($2) ORDER BY id)
		FROM factory_pause p JOIN tasks t ON t.id = p.card_id WHERE p.ended IS NULL AND t.status <> ALL($2) ORDER BY p.since`, canaryRepository, cases.FinalStatuses).
		Scan(&p.CardID, &p.Issue, &p.Part, &p.Repository, &p.Since, pgtype.NewMap().SQLScanner(&p.Free))
	if errors.Is(err, sql.ErrNoRows) {
		return PartPause{}, nil
	}
	return p, err
}

func (s *cardStore) StartPause(ctx context.Context, cardID, part string, at time.Time) (time.Time, error) {
	var since time.Time
	err := s.db.QueryRowContext(ctx, `INSERT INTO factory_pause (card_id, part, since) VALUES ($1, $2, $3)
		ON CONFLICT (card_id) DO UPDATE SET part = EXCLUDED.part, ended = NULL RETURNING since`, cardID, part, at).Scan(&since)
	return since, err
}

func (s *cardStore) EndPause(ctx context.Context, cardID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE factory_pause SET ended = now() WHERE card_id = $1 AND ended IS NULL`, cardID)
	return err
}

// movesSQL are the times in which the factory changed the cluster, a row for each
// card of a part's move and of a roll: during, from the merge to the card's end,
// less the time its case about the revert waits for a human, maybe for days, and
// for a move with a pause the whole pause, which stands through that wait. The
// answer may merge the revert, which moves the part again. $1 is the first time
// that counts.
var movesSQL = fmt.Sprintf(`SELECT t.id, t.issue_number, t.source,
		CASE WHEN m.since IS NULL THEN '{}' ELSE tstzmultirange(tstzrange(m.since, GREATEST(m.since, COALESCE(t.finished_at, 'infinity')), '[]')) END
		- COALESCE((SELECT range_agg(tstzrange(c.opened_at, c.resolved_at)) FROM cases c WHERE c.task_id = t.id AND c.kind = '%s' AND c.opened_at >= m.since), '{}')
		+ COALESCE((SELECT tstzmultirange(tstzrange(p.since, GREATEST(p.since, COALESCE(p.ended, t.finished_at, 'infinity')), '[]')) FROM factory_pause p WHERE p.card_id = t.id), '{}') AS during
	FROM tasks t, LATERAL (SELECT min(COALESCE((e.detail->>'merged_at')::timestamptz, e.at)) AS since FROM events e
		WHERE e.task_id = t.id AND (e.kind = '%s' OR e.kind = '%s' AND starts_with(e.detail->>'step', '%s'))) m
	WHERE t.source IN ('%s', '%s') AND COALESCE(t.finished_at, 'infinity') >= $1`,
	casekinds.CaseRollRevert, kernel.EventPullRequestMerged, kernel.EventPartStep, kernel.PartMerged, kernel.SourcePart, kernel.SourceRoll)

// ClusterMoved reports whether, at some time from from to to, a part of the
// cluster moved or was put back, or the factory rolled (movesSQL).
func (s *cardStore) ClusterMoved(ctx context.Context, from, to time.Time) (moved bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM (`+movesSQL+`) m WHERE m.during && tstzrange($1::timestamptz, GREATEST($1::timestamptz, $2), '[]'))`, from, to).Scan(&moved) // #nosec G202 -- movesSQL is built from constants
	return moved, err
}

// PartMoving is a part's move in whose window an alert started: Issue is its
// card's, 0 for none, and Nodes and Data say which machinery works for it, the job
// node-update or part-guard, which also makes the backup of the base layer.
type PartMoving struct {
	Issue       int64
	Nodes, Data bool
}

// MovingPart is the part's move whose window holds at: while it moves
// (movesSQL), and alerts.RolloutSettle after that. Two windows can hold at, the
// end of one move and the start of the next: Nodes and Data are of either.
func (s *cardStore) MovingPart(ctx context.Context, at time.Time) (PartMoving, error) {
	var m PartMoving
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(min(m.issue_number), 0), COALESCE(bool_or((f.filed->>'Nodes')::boolean), false), COALESCE(bool_or((f.filed->>'Data')::boolean OR (f.filed->>'Base')::boolean), false)
		FROM (`+movesSQL+`) m LEFT JOIN LATERAL (SELECT e.detail->'filed' AS filed FROM events e WHERE e.task_id = m.id AND e.kind = $4 ORDER BY e.id DESC LIMIT 1) f ON true
		WHERE m.source = $3 AND m.during && tstzrange($1, $2, '(]')`, // #nosec G202 -- movesSQL is built from constants
		at.Add(-alerts.RolloutSettle), at, kernel.SourcePart, kernel.EventBumpFiled).Scan(&m.Issue, &m.Nodes, &m.Data)
	return m, err
}

// PauseHeld reports whether the pause of a part's move, which may have ended
// since, held back the CI jobs of repository at some time from from to to.
func (s *cardStore) PauseHeld(ctx context.Context, repository string, from, to time.Time) (held bool, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.card_id, t.repository FROM factory_pause p JOIN tasks t ON t.id = p.card_id
		WHERE p.since <= $2 AND COALESCE(p.ended, t.finished_at, 'infinity') >= $1`, from, to)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PartPause
		if err := rows.Scan(&p.CardID, &p.Repository); err != nil {
			return false, err
		}
		held = held || p.holds(repository)
	}
	return held, rows.Err()
}

// paused is why the pause of a part's move holds card id, "" for no pause or
// no placer.
func (r *Placer) paused(ctx context.Context, id string) (string, error) {
	if r == nil || r.Pauses == nil {
		return "", nil
	}
	p, err := r.Pauses.Pause(ctx)
	return p.wait(id), err
}

// pausedJob is paused for a CI job of repository.
func (r *Placer) pausedJob(ctx context.Context, repository string) (string, error) {
	if r == nil || r.Pauses == nil {
		return "", nil
	}
	p, err := r.Pauses.Pause(ctx)
	return p.waitJob(repository), err
}

// pausedIn is paused for the card whose pods run in namespace ns.
func (r *Placer) pausedIn(ctx context.Context, ns string) (string, error) {
	if r.Pauses == nil {
		return "", nil
	}
	p, err := r.Pauses.Pause(ctx)
	if slices.ContainsFunc(p.Free, func(id string) bool { return r.Namespace(id) == ns }) {
		return "", err
	}
	return p.wait(""), err
}

// Begin is for pod (namespace/name), a pod of the factory's own upkeep
// (UpstreamNamespacePrefix) that requests need: why the pause of a part's move
// holds it back, or the node with room for it and the release of its promise,
// which takes that room and makes the pod busy until a read holds it. The pod
// waits in no line. Where no node has the room, or the nodes cannot be read, node
// is "": the pod starts all the same and stays Pending until one has it. The move
// of a part starts no such pod itself.
func (r *Placer) Begin(ctx context.Context, pod string, need kube.PodNeed) (node string, release func(), why string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if why, err := r.paused(ctx, ""); err != nil || why != "" {
		return "", nil, why, err
	}
	if room, err := r.look(ctx); err == nil {
		if i := room.fit(need); i >= 0 {
			node = room.names[i]
		}
	}
	return node, r.releaseOf(pod, r.promise(pod, node, need)), "", nil
}

// Busy are the namespaces with a pod that a pause holds back (heldBack), on a
// node or on none yet, and those such a pod is promised room for. The read
// holds the lock that Take holds, so once a pause stands and none is busy, none
// starts.
func (r *Placer) Busy(ctx context.Context) ([]string, error) {
	room, err := r.Read(ctx)
	if err != nil {
		return nil, err
	}
	return room.busy, nil
}
