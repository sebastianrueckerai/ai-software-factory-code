package projects

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// Store is the projects part's store: the engine's store and the part's
// own SQL on its pool.
type Store struct{ *factoryd.PGStore }

// SetMirrorState records the registrar's reading of project's mirror of
// direction.
func (s *Store) SetMirrorState(ctx context.Context, project, direction, state, lastError string, lastUpdate time.Time) error {
	_, err := s.DB().ExecContext(ctx, `UPDATE project_mirrors SET state = $3, last_error = $4, last_update = $5, updated_at = now()
		WHERE project = $1 AND direction = $2`, project, direction, state, lastError, sql.NullTime{Time: lastUpdate, Valid: !lastUpdate.IsZero()})
	return err
}

// SetMirrorSynced records sha as the GitHub head project's export last
// brought back and result as what the last GitHubSync answered.
func (s *Store) SetMirrorSynced(ctx context.Context, project, sha, result string) error {
	_, err := s.DB().ExecContext(ctx, `UPDATE project_mirrors SET synced = $2, sync_result = $3, updated_at = now()
		WHERE project = $1 AND direction = 'export'`, project, sha, result)
	return err
}

// GitHubCards are repository's done cards with a pull request that
// finished since since and have no GitHub pull request yet or an open
// one, oldest first.
func (s *Store) GitHubCards(ctx context.Context, repository string, since time.Time) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1 AND status = 'done' AND pr_number > 0
		AND finished_at >= $2 AND github_pr_state IN ('', 'open') ORDER BY finished_at, id`, repository, since)
}

// SetGitHubPR records task id's GitHub pull request and its state.
func (s *Store) SetGitHubPR(ctx context.Context, id string, number int64, url, state string) error {
	res, err := s.DB().ExecContext(ctx, `UPDATE tasks SET github_pr = $2, github_pr_url = $3, github_pr_state = $4 WHERE id = $1`,
		id, number, url, state)
	return factoryd.OneRow(res, err, "task "+id)
}

// WaitingImports are the import rows not imported of projects not in
// files, by project, without their tokens: filings not loaded yet, or
// projects whose file went before their import.
func (s *Store) WaitingImports(ctx context.Context, files []string) ([]factoryd.Mirror, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT project, remote, state, pr FROM project_mirrors
		WHERE direction = 'import' AND state NOT LIKE 'imported%' AND project <> ALL($1::text[]) ORDER BY project`, files)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []factoryd.Mirror
	for rows.Next() {
		m := factoryd.Mirror{Direction: factoryd.MirrorImport}
		if err := rows.Scan(&m.Project, &m.Remote, &m.State, &m.PR); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteImport deletes project's import row, with its token, while pull
// request pr still files it.
func (s *Store) DeleteImport(ctx context.Context, project string, pr int64) error {
	res, err := s.DB().ExecContext(ctx, `DELETE FROM project_mirrors WHERE project = $1 AND direction = 'import' AND pr = $2`, project, pr)
	return factoryd.OneRow(res, err, fmt.Sprintf("import row of %s filed by #%d", project, pr))
}

// OpenCardsByTrack reads every open agent card with its track; its
// project is the one whose file in force names its repository, a card of
// no project is left out, and a card with no process of its own follows
// its project's in force.
func (s *Store) OpenCardsByTrack(ctx context.Context) ([]OpenCard, error) {
	ps, err := s.Projects(ctx)
	if err != nil {
		return nil, err
	}
	project := map[string]kernel.Project{}
	for _, p := range ps {
		if p.File {
			project[p.Repository] = p
		}
	}
	rows, err := s.DB().QueryContext(ctx, `SELECT repository, track, COALESCE(process, ''), issue_number FROM tasks
		WHERE kind = 'agent' AND status NOT IN ('done', 'failed', 'closed') ORDER BY issue_number`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cards []OpenCard
	for rows.Next() {
		var repository string
		var c OpenCard
		if err := rows.Scan(&repository, &c.Track, &c.Process, &c.Issue); err != nil {
			return nil, err
		}
		p, ok := project[repository]
		if !ok {
			continue
		}
		c.Project, c.Process = p.Name, cmp.Or(c.Process, p.Process)
		cards = append(cards, c)
	}
	return cards, rows.Err()
}

// SweepHolds books the holds whose caller never released them, at their
// full amount (policy.SweepHolds).
func (s *Store) SweepHolds(ctx context.Context) (int, error) {
	return policy.SweepHolds(ctx, s.DB())
}

// DeleteProject removes project's row, its minted tokens with it. Its
// tasks, events, ledger, audit and chat rows stay as history.
func (s *Store) DeleteProject(ctx context.Context, name string) error {
	_, err := s.DB().ExecContext(ctx, `DELETE FROM projects WHERE name = $1`, name)
	return err
}

// projectColumns lists each table's repository or project column, as
// table and column.
func (s *Store) projectColumns(ctx context.Context) ([][2]string, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT c.table_name, c.column_name FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
		WHERE c.table_schema = current_schema() AND c.column_name IN ('repository', 'project') AND c.table_name <> 'cloud_resources'
		ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols [][2]string
	for rows.Next() {
		var c [2]string
		if err := rows.Scan(&c[0], &c[1]); err != nil {
			return nil, err
		}
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

// RetireProjectRows keeps the rows of project name's registration as
// history under a key no registration holds: in every table, a
// repository or project column that holds name or repository gets the
// suffix @removed-<at>. A project registered again under the same name
// and repository then never meets the old registration's tasks, cases,
// asks or chat. cloud_resources is left out: its project column names a
// kind of resource. It says how many rows moved.
func (s *Store) RetireProjectRows(ctx context.Context, name, repository string, at time.Time) (int64, error) {
	cols, err := s.projectColumns(ctx)
	if err != nil {
		return 0, err
	}
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	suffix := "@removed-" + at.UTC().Format("20060102T150405Z")
	var n int64
	for _, c := range cols {
		table, col := pgx.Identifier{c[0]}.Sanitize(), pgx.Identifier{c[1]}.Sanitize()
		// #nosec G202 -- table and column are information_schema's names, quoted by pgx
		res, err := tx.ExecContext(ctx, `UPDATE `+table+` SET `+col+` = `+col+` || $3 WHERE `+col+` IN ($1, $2)`, name, repository, suffix)
		if err != nil {
			return 0, fmt.Errorf("%s.%s: %w", c[0], c[1], err)
		}
		k, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		n += k
	}
	return n, tx.Commit()
}

// DeleteProjectMirrors removes project's project_mirrors rows, their
// sealed tokens with them, and says how many went (0: none were left).
func (s *Store) DeleteProjectMirrors(ctx context.Context, project string) (int64, error) {
	res, err := s.DB().ExecContext(ctx, `DELETE FROM project_mirrors WHERE project = $1`, project)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteProjectImages deletes project's image_pins and image_builds rows
// and says how many went.
func (s *Store) DeleteProjectImages(ctx context.Context, project string) (int64, error) {
	var n int64
	err := s.DB().QueryRowContext(ctx, `WITH pins AS (DELETE FROM image_pins WHERE project = $1 RETURNING 1),
		builds AS (DELETE FROM image_builds WHERE project = $1 RETURNING 1)
		SELECT (SELECT count(*) FROM pins) + (SELECT count(*) FROM builds)`, project).Scan(&n)
	return n, err
}

func (s *Store) ClaimReadToken(ctx context.Context, name, hash string) (bool, error) {
	res, err := s.DB().ExecContext(ctx, `UPDATE projects SET read_token_hash = $2, updated_at = now() WHERE name = $1 AND read_token_hash = ''`, name, hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) SetProjectReady(ctx context.Context, name string) error {
	_, err := s.DB().ExecContext(ctx, `UPDATE projects SET ready_at = now() WHERE name = $1 AND ready_at IS NULL`, name)
	return err
}

// ForgetReadToken clears the stored hash when it is still hash, so the
// next reconcile mints a fresh token.
func (s *Store) ForgetReadToken(ctx context.Context, name, hash string) error {
	_, err := s.DB().ExecContext(ctx, `UPDATE projects SET read_token_hash = '' WHERE name = $1 AND read_token_hash = $2`, name, hash)
	return err
}

// TaskByPR is the newest card whose row links pull request number on
// repository, no row ok false. The registrar's fileSyncCard, telling
// whether a sync pull request already has its card, is its sole caller;
// it takes TasksByPR's first, for several cards can hold one pull request.
func (s *Store) TaskByPR(ctx context.Context, repository string, pr int64) (kernel.Task, bool, error) {
	cards, err := s.TasksByPR(ctx, repository, pr)
	if err != nil || len(cards) == 0 {
		return kernel.Task{}, false, err
	}
	return cards[0], true, nil
}

// ClosedByPerson reads the actor of the card's newest answer event
// (factoryd.AnswerKinds): a login, or one of the factory's own deciders.
func (s *Store) ClosedByPerson(ctx context.Context, id string) (bool, error) {
	var actor string
	err := s.DB().QueryRowContext(ctx, `SELECT actor FROM events WHERE task_id = $1 AND kind = ANY($2) ORDER BY at DESC, id DESC LIMIT 1`,
		id, factoryd.AnswerKinds).Scan(&actor)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return gateresults.IsPerson(actor), err
}

func (s *Store) DeleteProjectRelease(ctx context.Context, repository string) (int64, error) {
	res, err := s.DB().ExecContext(ctx, `DELETE FROM releases WHERE repository = $1`, repository)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
