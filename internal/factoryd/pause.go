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
// change stored data or restarts the nodes: while it holds, no session, no CI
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

const canaryRepository = kernel.CanaryProject + "/" + kernel.CanaryProject

// Pauses reads, starts and ends the pause of a part's move.
type Pauses interface {
	// Pause is the pause that holds now, the zero value for none.
	Pause(ctx context.Context) (PartPause, error)
	// StartPause starts the pause for part's card cardID at at and is the
	// time it started, the first one's for a card that started it already.
	StartPause(ctx context.Context, cardID, part string, at time.Time) (time.Time, error)
	// EndPause ends the pause of card cardID while the card stays open.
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
		FROM factory_pause p JOIN tasks t ON t.id = p.card_id WHERE t.status <> ALL($2)`, canaryRepository, cases.FinalStatuses).
		Scan(&p.CardID, &p.Issue, &p.Part, &p.Repository, &p.Since, pgtype.NewMap().SQLScanner(&p.Free))
	if errors.Is(err, sql.ErrNoRows) {
		return PartPause{}, nil
	}
	return p, err
}

func (s *cardStore) StartPause(ctx context.Context, cardID, part string, at time.Time) (time.Time, error) {
	var since time.Time
	err := s.db.QueryRowContext(ctx, `INSERT INTO factory_pause (card_id, part, since) VALUES ($1, $2, $3)
		ON CONFLICT (one) DO UPDATE SET card_id = EXCLUDED.card_id, part = EXCLUDED.part,
			since = CASE WHEN factory_pause.card_id = EXCLUDED.card_id THEN factory_pause.since ELSE EXCLUDED.since END
		RETURNING since`, cardID, part, at).Scan(&since)
	return since, err
}

func (s *cardStore) EndPause(ctx context.Context, cardID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM factory_pause WHERE card_id = $1`, cardID)
	return err
}

// ClusterMoved reports whether, at some time from from to to, a part of the
// cluster moved or was put back, or the factory rolled: from the merge of the
// move's card until the card ends, less the time its case about the revert
// (casekinds.CaseRollRevert) waits for a human, maybe for days. The answer may
// merge the revert, which moves the part again. The pause of a part's move
// counts from its start, to the same end.
func (s *cardStore) ClusterMoved(ctx context.Context, from, to time.Time) (moved bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM (
			SELECT t.id, min(COALESCE((e.detail->>'merged_at')::timestamptz, e.at)) AS since, t.finished_at FROM tasks t JOIN events e ON e.task_id = t.id
			WHERE t.source IN ($3, $4) AND COALESCE(t.finished_at, 'infinity') >= $1
			AND (e.kind = $5 OR e.kind = $6 AND starts_with(e.detail->>'step', $7)) GROUP BY t.id
			UNION ALL SELECT t.id, p.since, t.finished_at FROM factory_pause p JOIN tasks t ON t.id = p.card_id) m
		WHERE NOT isempty(tstzmultirange(tstzrange(m.since, CASE WHEN m.finished_at < m.since THEN m.since ELSE m.finished_at END, '[]')
				* tstzrange($1, GREATEST($1, $2), '[]'))
			- COALESCE((SELECT range_agg(tstzrange(c.opened_at, c.resolved_at)) FROM cases c
				WHERE c.task_id = m.id AND c.kind = $8 AND c.opened_at >= m.since), '{}')))`,
		from, to, kernel.SourcePart, kernel.SourceRoll, kernel.EventPullRequestMerged, kernel.EventPartStep, kernel.PartMerged, casekinds.CaseRollRevert).Scan(&moved)
	return moved, err
}

// MovingPart is the issue of the card of a part's move whose window holds at, 0
// for none: from the start of its pause, and from its merge, until
// alerts.RolloutSettle after the card ended. A card whose return failed waits
// for a human, maybe for days: once its pause ended, the window ends with it.
func (s *cardStore) MovingPart(ctx context.Context, at time.Time) (int64, error) {
	var issue int64
	err := s.db.QueryRowContext(ctx, `SELECT t.issue_number FROM tasks t LEFT JOIN factory_pause p ON p.card_id = t.id
		WHERE t.source = $3 AND COALESCE(t.finished_at, 'infinity') > $2 AND (p.since <= $1
			OR EXISTS (SELECT FROM events e WHERE e.task_id = t.id AND e.kind = $4 AND (e.detail->>'merged_at')::timestamptz <= $1)
			AND NOT EXISTS (SELECT FROM cases c WHERE c.task_id = t.id AND c.kind = $5 AND c.opened_at <= $2 AND COALESCE(c.resolved_at, 'infinity') > $1))
		ORDER BY t.issue_number LIMIT 1`,
		at, at.Add(-alerts.RolloutSettle), kernel.SourcePart, kernel.EventPartStep, casekinds.CaseRollRevert).Scan(&issue)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return issue, err
}

// PauseHeld reports whether the pause of a part's move held back the CI jobs of
// repository at some time from from to to. It holds until the move's card ends,
// also while that card waits for a human.
func (s *cardStore) PauseHeld(ctx context.Context, repository string, from, to time.Time) (bool, error) {
	var p PartPause
	err := s.db.QueryRowContext(ctx, `SELECT p.card_id, t.repository FROM factory_pause p JOIN tasks t ON t.id = p.card_id
		WHERE p.since <= $2 AND COALESCE(t.finished_at, 'infinity') >= $1`, from, to).Scan(&p.CardID, &p.Repository)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return p.holds(repository), nil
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

// Begin is for pod (namespace/name), a pod of the factory's own upkeep, which
// takes no room (UpstreamNamespacePrefix): why the pause of a part's move holds
// it back, or the release of its promise, which makes it busy until a read holds
// it. The move of a part starts no such pod itself.
func (r *Placer) Begin(ctx context.Context, pod string) (release func(), why string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if why, err := r.paused(ctx, ""); err != nil || why != "" {
		return nil, why, err
	}
	return r.releaseOf(pod, r.promise(pod, "", kube.PodNeed{})), "", nil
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
