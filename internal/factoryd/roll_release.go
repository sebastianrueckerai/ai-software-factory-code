package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Release is the stored state of a project's production hold, its row of
// releases.
type Release struct {
	Repository string
	// AsksAt is when the project's CI last asked /release (zero: never);
	// HeldSince the hold's clock (zero: not held); AskedAt the hold's last
	// ask.
	AsksAt, HeldSince, AskedAt time.Time
	// ToldHeld is the newest commit a promote job was told held; DeployNow
	// the commit an approver's Deploy now released.
	ToldHeld, DeployNow string
}

// Hold is what holds a project's production now: the groups open on main,
// since the clock's start. DeployNow is the commit an approver's Deploy
// now released, DeployAt its press, zero when no window stands.
type Hold struct {
	Since     time.Time
	Groups    []Group
	DeployNow string
	DeployAt  time.Time
}

func (h Hold) Held() bool { return len(h.Groups) > 0 }

// Merged is how many of the group's children reached main, of total: every
// child but a closed one. A reverted child still counts as merged.
func (g Group) Merged() (merged, total int) {
	for status, n := range g.Children {
		if status != "closed" {
			total += n
		}
	}
	return g.Children["merged"] + g.Children["done"], total
}

// HoldReason names the plans that hold production.
func HoldReason(groups []Group) string {
	if len(groups) == 1 {
		return PlanWords(groups[0].Name, groups[0].Issue) + " is open on main"
	}
	plans := make([]string, len(groups))
	for i, g := range groups {
		plans[i] = strings.TrimPrefix(PlanWords(g.Name, g.Issue), "plan ")
	}
	return "plans " + textutil.AndList(plans) + " are open on main"
}

// fixSources are the sources of the cards that fix production: one merged
// while held asks a person at once.
var fixSources = []string{kernel.SourceAlert, kernel.SourceMainFix, kernel.SourceChainRepair}

const releaseColumns = `repository, asks_at, held_since, asked_at, told_held, deploy_now`

func scanRelease(scan func(dest ...any) error) (Release, error) {
	var r Release
	var asks, held, asked sql.NullTime
	err := scan(&r.Repository, &asks, &held, &asked, &r.ToldHeld, &r.DeployNow)
	r.AsksAt, r.HeldSince, r.AskedAt = asks.Time, held.Time, asked.Time
	return r, err
}

func (s *rollStore) Release(ctx context.Context, repository string) (Release, error) {
	r, err := scanRelease(s.db.QueryRowContext(ctx, `SELECT `+releaseColumns+` FROM releases WHERE repository = $1`, repository).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Release{Repository: repository}, nil
	}
	return r, err
}

func (s *rollStore) Releases(ctx context.Context) ([]Release, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+releaseColumns+` FROM releases ORDER BY repository`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Release
	for rows.Next() {
		r, err := scanRelease(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *rollStore) RecordReleaseAsk(ctx context.Context, repository, commit string, held bool, at time.Time) error {
	told := ""
	if held {
		told = commit
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO releases (repository, asks_at, told_held) VALUES ($1, $2, $3)
		ON CONFLICT (repository) DO UPDATE SET asks_at = EXCLUDED.asks_at,
			told_held = CASE WHEN $4 THEN EXCLUDED.told_held ELSE releases.told_held END`, repository, at, told, held)
	return err
}

func (s *rollStore) PutReleaseHold(ctx context.Context, repository string, since, asked, was, wasHeld time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO releases (repository, held_since, asked_at) VALUES ($1, $2, $3)
		ON CONFLICT (repository) DO UPDATE SET held_since = COALESCE(releases.held_since, EXCLUDED.held_since), asked_at = EXCLUDED.asked_at
		WHERE releases.asked_at IS NOT DISTINCT FROM $4 AND releases.held_since IS NOT DISTINCT FROM $5`,
		repository, nullTime(since), nullTime(asked), nullTime(was), nullTime(wasHeld))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *rollStore) SetDeployNow(ctx context.Context, repository, commit string, since time.Time, ended kernel.Event) error {
	return s.releaseWrite(ctx, ended, `INSERT INTO releases (repository, held_since, deploy_now) VALUES ($1, $3, $4)
		ON CONFLICT (repository) DO UPDATE SET deploy_now = EXCLUDED.deploy_now, held_since = EXCLUDED.held_since, asked_at = NULL
		WHERE `+heldAsRead, repository, since, commit)
}

func (s *rollStore) ClearDeployNow(ctx context.Context, repository, commit string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET deploy_now = '' WHERE repository = $1 AND deploy_now = $2`, repository, commit)
	return err
}

func (s *rollStore) EndReleaseHold(ctx context.Context, repository string, ended kernel.Event) error {
	return s.releaseWrite(ctx, ended, `UPDATE releases SET held_since = NULL, asked_at = NULL, deploy_now = ''
		WHERE repository = $1 AND `+heldAsRead, repository)
}

// heldAsRead is the releases write's guard: the row still holds the hold
// its fact ($2) ends, or no clock yet; a write with no fact is unguarded.
const heldAsRead = `($2::timestamptz IS NULL OR releases.held_since IS NULL OR releases.held_since = $2::timestamptz)`

// ErrHoldMoved refuses a release whose hold changed after it was read:
// another pass or press ended or restarted it. Read the hold again.
var ErrHoldMoved = errors.New("the production hold changed since it was read; read it again")

// releaseWrite runs the releases statement, its $2 the hold ended's fact
// names, and writes ended, the hold's production_released row, in one
// transaction: the state and the fact of its change land together or not
// at all, and a hold that moved since it was read refuses with
// ErrHoldMoved. A zero ended writes no row and guards nothing.
func (s *rollStore) releaseWrite(ctx context.Context, ended kernel.Event, query string, args ...any) error {
	var held any
	if ended.Kind != "" {
		held = ended.Detail["held_since"]
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, append([]any{args[0], held}, args[1:]...)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 && held != nil {
		return ErrHoldMoved
	}
	inserted := false
	if ended.Kind != "" {
		if ended, inserted, err = s.InsertEventTx(ctx, tx, ended); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if inserted {
		s.Publish(ended)
	}
	return nil
}

func (s *rollStore) ClearToldHeld(ctx context.Context, repository, commit string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET told_held = '' WHERE repository = $1 AND told_held = $2`, repository, commit)
	return err
}

func (s *rollStore) DeleteProjectRelease(ctx context.Context, repository string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM releases WHERE repository = $1`, repository)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *rollStore) FixesMergedSince(ctx context.Context, repository string, since time.Time) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+TaskColumns+` FROM tasks
		CROSS JOIN LATERAL (SELECT COALESCE(min(e.at), CASE WHEN tasks.merge_commit <> '' THEN tasks.finished_at END) AS merged_at
			FROM events e WHERE e.task_id = tasks.id AND e.kind = 'pull_request_merged') m
		WHERE repository = $1 AND source = ANY($2) AND m.merged_at > $3
		ORDER BY m.merged_at, id`, repository, fixSources, since)
}
