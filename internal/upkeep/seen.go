package upkeep

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// versionAge is how long the update knows a version before it moves to it: a
// maker often withdraws a bad or a stolen release within days.
const versionAge = 3 * 24 * time.Hour

// runDrift is how much earlier than the run of three nights ago a nightly run
// may read the list, so that a version waits three nights and not four.
const runDrift = time.Hour

// SeenVersions keeps when the update first saw each version of a unit.
type SeenVersions struct{ DB *sql.DB }

// FirstSeen records that version of project's unit was listed at at, and is
// when it was listed first.
func (s SeenVersions) FirstSeen(ctx context.Context, project, unit, version string, at time.Time) (time.Time, error) {
	var first time.Time
	err := s.DB.QueryRowContext(ctx, `INSERT INTO update_seen (project, unit, version, first_seen) VALUES ($1, $2, $3, $4)
		ON CONFLICT (project, unit, version) DO UPDATE SET first_seen = LEAST(update_seen.first_seen, EXCLUDED.first_seen)
		RETURNING first_seen`, project, unit, version, at).Scan(&first)
	return first, err
}

// young is why the version of move m on project is too new to move to, "" when
// it is old enough.
func (r *Jobs) young(ctx context.Context, project string, m Move) (string, error) {
	now := time.Now()
	first, err := r.Seen.FirstSeen(ctx, project, m.Group, m.To, now)
	if err != nil {
		return "", fmt.Errorf("when the update first saw %s: %w", moveText(m), err)
	}
	if now.Sub(first) >= versionAge-runDrift {
		return "", nil
	}
	return fmt.Sprintf("a new version waits %d days, this one until %s", int(versionAge.Hours()/24), alerts.Stamp(first.Add(versionAge))), nil
}
