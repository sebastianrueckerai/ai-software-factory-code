package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// StageBranch is the branch that the cards of a plan's running stage merge
// into. MainAt is when main last came into it, nil while the branch does not
// exist yet.
type StageBranch struct {
	Branch, Repository, Plan string
	MainAt                   *time.Time
}

// stageBranches is the store of the plans' stage branches: a plan has at most
// one whose stage runs.
type stageBranches interface {
	// OpenStageBranch is plan's stage branch, a new one named branch when it has none.
	OpenStageBranch(ctx context.Context, repository, plan, branch string) (string, error)
	// StageBranch is the branch of plan's running stage; false for none.
	StageBranch(ctx context.Context, plan string) (StageBranch, bool, error)
	// SetStageMain records that branch holds main as it was at at.
	SetStageMain(ctx context.Context, branch string, at time.Time) error
	// LacksMain tells whether a card that card id depends on brought its work
	// to main after at.
	LacksMain(ctx context.Context, id string, at time.Time) (bool, error)
	// LandStage ends branch, which main holds from merge commit on: each card
	// of the stage has main as its base, and those whose work the branch held
	// that commit as the one that brought it.
	LandStage(ctx context.Context, branch, commit string) error
	// LiveStageBranches are the branches of the stages that run.
	LiveStageBranches(ctx context.Context) ([]StageBranch, error)
	// EndStageBranch ends branch without a merge into main.
	EndStageBranch(ctx context.Context, branch string) error
	// UnmakeStageBranch records that branch, whose stage runs on, does not
	// exist: the stage's next start makes it again.
	UnmakeStageBranch(ctx context.Context, branch string) error
	// EndedStageBranches are the ended branches the repository may still hold,
	// and DroppedStageBranch says that it holds branch no more.
	EndedStageBranches(ctx context.Context) ([]StageBranch, error)
	DroppedStageBranch(ctx context.Context, branch string) error
}

func (s *storeBase) OpenStageBranch(ctx context.Context, repository, plan, branch string) (string, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO stage_branches (branch, repository, plan) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, branch, repository, plan); err != nil {
		return "", err
	}
	b, _, err := s.StageBranch(ctx, plan)
	return b.Branch, err
}

func (s *storeBase) StageBranch(ctx context.Context, plan string) (StageBranch, bool, error) {
	b := StageBranch{Plan: plan}
	err := s.db.QueryRowContext(ctx, `SELECT branch, repository, main_at FROM stage_branches WHERE plan = $1 AND ended_at IS NULL`, plan).Scan(&b.Branch, &b.Repository, &b.MainAt)
	if errors.Is(err, sql.ErrNoRows) {
		return StageBranch{}, false, nil
	}
	return b, err == nil, err
}

func (s *storeBase) LiveStageBranches(ctx context.Context) ([]StageBranch, error) {
	return s.stageBranchRows(ctx, `ended_at IS NULL`)
}

func (s *storeBase) UnmakeStageBranch(ctx context.Context, branch string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stage_branches SET main_at = NULL WHERE branch = $1`, branch)
	return err
}

func (s *storeBase) SetStageMain(ctx context.Context, branch string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stage_branches SET main_at = $2 WHERE branch = $1`, branch, at)
	return err
}

func (s *storeBase) LacksMain(ctx context.Context, id string, at time.Time) (bool, error) {
	var lacks bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM task_deps d JOIN tasks x ON x.id = d.depends_on
		WHERE d.task_id = $1 AND x.base = 'main' AND x.status IN ('merged', 'done') AND x.finished_at > $2)`, id, at).Scan(&lacks)
	return lacks, err
}

func (s *storeBase) LandStage(ctx context.Context, branch, commit string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET base = 'main', merge_commit = CASE WHEN (status = 'merged' OR merge_commit <> '') AND reverted_at IS NULL THEN $2 ELSE merge_commit END,
		finished_at = CASE WHEN status = 'merged' THEN now() ELSE finished_at END WHERE base = $1`, branch, commit); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE stage_branches SET ended_at = now() WHERE branch = $1 AND ended_at IS NULL`, branch); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *storeBase) EndStageBranch(ctx context.Context, branch string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stage_branches SET ended_at = now() WHERE branch = $1 AND ended_at IS NULL`, branch)
	return err
}

func (s *storeBase) EndedStageBranches(ctx context.Context) ([]StageBranch, error) {
	return s.stageBranchRows(ctx, `ended_at IS NOT NULL AND deleted_at IS NULL`)
}

// stageBranchRows are the stage branches that match where, a constant.
func (s *storeBase) stageBranchRows(ctx context.Context, where string) ([]StageBranch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT branch, repository, plan, main_at FROM stage_branches WHERE `+where+` ORDER BY branch`) // #nosec G202 -- where is a constant
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StageBranch
	for rows.Next() {
		var b StageBranch
		if err := rows.Scan(&b.Branch, &b.Repository, &b.Plan, &b.MainAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *storeBase) DroppedStageBranch(ctx context.Context, branch string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stage_branches SET deleted_at = now() WHERE branch = $1`, branch)
	return err
}
