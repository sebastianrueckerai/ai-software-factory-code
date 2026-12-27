package upkeep

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

// SeenVersion is a version of a unit that the finder saw, as the update's
// commands read it (UPDATE_SEEN). Old says that the unit may move to it.
type SeenVersion struct {
	To   string `json:"to"`
	Pins string `json:"pins"`
	Old  bool   `json:"old,omitempty"`
}

// SeenVersions keeps when the update first saw each version of a unit.
type SeenVersions struct{ DB *sql.DB }

// Seen are the versions of project's units with pins, by unit, the newest
// first, as old as they are at at.
func (s SeenVersions) Seen(ctx context.Context, project string, at time.Time) (map[string][]SeenVersion, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT unit, version, pins, first_seen FROM update_seen WHERE project = $1 AND pins <> '' ORDER BY first_seen DESC, id`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]SeenVersion{}
	for rows.Next() {
		var unit string
		var v SeenVersion
		var first time.Time
		if err := rows.Scan(&unit, &v.To, &v.Pins, &first); err != nil {
			return nil, err
		}
		v.Old = oldEnough(first, at)
		out[unit] = append(out[unit], v)
	}
	return out, rows.Err()
}

// Listed records that the list named move m of a unit of project at at, from
// main's pins main, and is when the list named m's version first. Main's own
// version stands before the versions listed since, and those before it go: the
// unit never moves back to one.
func (s SeenVersions) Listed(ctx context.Context, project string, m Move, main string, at time.Time) (time.Time, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit
	see := func(version, pins string, at time.Time) (id string, first time.Time, err error) {
		sum := sha256.Sum256([]byte(cmp.Or(pins, m.Group+"\x00"+version)))
		id = hex.EncodeToString(sum[:])
		err = tx.QueryRowContext(ctx, `INSERT INTO update_seen (project, id, unit, version, pins, first_seen) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (project, id) DO UPDATE SET unit = EXCLUDED.unit, first_seen = LEAST(update_seen.first_seen, EXCLUDED.first_seen)
			RETURNING first_seen`, project, id, m.Group, version, pins, at).Scan(&first)
		return id, first, err
	}
	if main != "" {
		// a unit named by its tag has another name after each move
		if _, err := tx.ExecContext(ctx, `UPDATE update_seen SET unit = $3 WHERE project = $1 AND unit IN (SELECT unit FROM update_seen WHERE project = $1 AND pins = $2)`, project, main, m.Group); err != nil {
			return time.Time{}, err
		}
	}
	id, first, err := see(m.To, m.Pins, at)
	if err != nil {
		return time.Time{}, err
	}
	if main != "" {
		_, since, err := see(m.From, main, at.Add(-time.Millisecond))
		if err != nil {
			return time.Time{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM update_seen WHERE project = $1 AND unit = $2 AND first_seen < $3 AND id <> $4`, project, m.Group, since, id); err != nil {
			return time.Time{}, err
		}
	}
	return first, tx.Commit()
}

func oldEnough(first, at time.Time) bool { return at.Sub(first) >= versionAge-runDrift }

// tooNew is why the update does not move to a version it saw first at first.
func tooNew(first time.Time) string {
	return fmt.Sprintf("a new version waits %d days, this one until %s", int(versionAge.Hours()/24), alerts.Stamp(first.Add(versionAge)))
}
