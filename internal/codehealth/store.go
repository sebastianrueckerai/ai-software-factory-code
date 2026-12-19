package codehealth

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Store is the code-health part's store: its SQL on the factory's pool.
type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// LastCommit is the commit with the newest committed_at stored for the
// repository, or "".
func (s *Store) LastCommit(ctx context.Context, repository string) (string, error) {
	var c string
	err := s.db.QueryRowContext(ctx,
		`SELECT commit FROM code_changes WHERE repository = $1 ORDER BY committed_at DESC, commit LIMIT 1`, repository).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return c, err
}

// LastMeasured is the commit of the newest measurement stored for the
// repository, or "".
func (s *Store) LastMeasured(ctx context.Context, repository string) (string, error) {
	var c string
	err := s.db.QueryRowContext(ctx,
		`SELECT commit FROM code_numbers WHERE repository = $1 ORDER BY measured_at DESC, commit LIMIT 1`, repository).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return c, err
}

// AddChanges stores the changes in one transaction, keeps the rows already
// there and returns how many it inserted.
func (s *Store) AddChanges(ctx context.Context, repository string, changes []Change) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, c := range changes {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO code_changes (repository, commit, committed_at, path, previous_path, added, deleted)
			 VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7) ON CONFLICT DO NOTHING`,
			repository, c.Commit, c.CommittedAt, c.Path, c.PreviousPath, c.Added, c.Deleted)
		if err != nil {
			return 0, err
		}
		k, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		n += int(k)
	}
	return n, tx.Commit()
}

// AddNumbers replaces the numbers of the commit.
func (s *Store) AddNumbers(ctx context.Context, repository, commit string, at time.Time, numbers []Number) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM code_numbers WHERE repository = $1 AND commit = $2`, repository, commit); err != nil {
		return err
	}
	for _, n := range numbers {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO code_numbers (repository, commit, measured_at, metric, path, value, unit, better)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			repository, commit, at, n.Metric, n.Path, n.Value, n.Unit, n.Better); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SeeFinding moves last_seen of the finding's identity to at and reports
// whether the repository knew it.
func (s *Store) SeeFinding(ctx context.Context, repository, identity string, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE code_findings SET last_seen = $3 WHERE repository = $1 AND identity = $2`, repository, identity, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// AddFinding stores a new finding with the card that carries it.
func (s *Store) AddFinding(ctx context.Context, repository string, f Finding, at time.Time, taskID string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO code_findings (repository, identity, rule, file, first_seen, last_seen, task_id) VALUES ($1, $2, $3, $4, $5, $5, $6)`,
		repository, f.Identity, f.Rule, f.File, at, taskID)
	return err
}

// CorrectFindings deletes the findings of the repository that found, the
// results of one document, no longer holds, and returns how many. A
// document at the cap of 1,000 results may have left results out, so it
// deletes none.
func (s *Store) CorrectFindings(ctx context.Context, repository string, found []Finding) (int, error) {
	if len(found) >= maxFindings {
		return 0, nil
	}
	ids := make([]string, len(found))
	for i, f := range found {
		ids[i] = f.Identity
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM code_findings WHERE repository = $1 AND NOT identity = ANY($2)`, repository, ids)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
