package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// StageBranch is the branch that the cards of a plan's running stage merge
// into. MainAt is when main last came into it, nil while the branch does not
// exist yet. Made are the commits that the factory itself made on it: its merges
// of main and its reverts, which bring nothing that no gate read.
type StageBranch struct {
	Branch, Repository, Plan string
	MainAt                   *time.Time
	Made                     []string
	// Dropping: a replan takes the branch away once no card works on it (dropStage).
	Dropping bool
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
	// DropStageBranch marks the branch of plan's running stage Dropping when it exists.
	DropStageBranch(ctx context.Context, plan string) error
	// AddStageCommits adds commits to branch's Made.
	AddStageCommits(ctx context.Context, branch string, commits ...string) error
	// MergedSince are the merge commits by which the cards that card id depends
	// on brought their work to main after at.
	MergedSince(ctx context.Context, id string, at time.Time) ([]string, error)
	// LandStage ends branch, which main holds from merge commit on: each card
	// of the stage has main as its base, and those whose work the branch held
	// that commit as the one that brought it. With landed, commit brought the work
	// of those cards alone, and the stage runs on with the others.
	LandStage(ctx context.Context, branch, commit string, landed []string) error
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
	b, made := StageBranch{Plan: plan}, ""
	err := s.db.QueryRowContext(ctx, `SELECT branch, repository, main_at, made, dropping FROM stage_branches WHERE plan = $1 AND ended_at IS NULL`, plan).Scan(&b.Branch, &b.Repository, &b.MainAt, &made, &b.Dropping)
	b.Made = strings.Fields(made)
	if errors.Is(err, sql.ErrNoRows) {
		return StageBranch{}, false, nil
	}
	return b, err == nil, err
}

func (s *storeBase) LiveStageBranches(ctx context.Context) ([]StageBranch, error) {
	return s.stageBranchRows(ctx, `ended_at IS NULL`)
}

func (s *storeBase) UnmakeStageBranch(ctx context.Context, branch string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stage_branches SET main_at = NULL, dropping = false WHERE branch = $1`, branch)
	return err
}

func (s *storeBase) SetStageMain(ctx context.Context, branch string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stage_branches SET main_at = $2 WHERE branch = $1`, branch, at)
	return err
}

func (s *storeBase) DropStageBranch(ctx context.Context, plan string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stage_branches SET dropping = true WHERE plan = $1 AND ended_at IS NULL AND main_at IS NOT NULL`, plan)
	return err
}

func (s *storeBase) AddStageCommits(ctx context.Context, branch string, commits ...string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stage_branches SET made = made || ' ' || $2 WHERE branch = $1`, branch, strings.Join(commits, " "))
	return err
}

func (s *storeBase) MergedSince(ctx context.Context, id string, at time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT x.merge_commit FROM task_deps d JOIN tasks x ON x.id = d.depends_on
		WHERE d.task_id = $1 AND x.base = 'main' AND x.status IN ('merged', 'done') AND x.finished_at > $2 AND x.merge_commit <> '' ORDER BY 1`, id, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out = append(out, sha)
	}
	return out, rows.Err()
}

func (s *storeBase) LandStage(ctx context.Context, branch, commit string, landed []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET base = 'main', merge_commit = CASE WHEN (status = 'merged' OR merge_commit <> '') AND reverted_at IS NULL THEN $2 ELSE merge_commit END,
		finished_at = CASE WHEN status = 'merged' THEN now() ELSE finished_at END WHERE base = $1 AND ($3::text[] IS NULL OR id = ANY($3))`, branch, commit, landed); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE stage_branches SET ended_at = now() WHERE branch = $1 AND ended_at IS NULL AND $2::text[] IS NULL`, branch, landed); err != nil {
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
