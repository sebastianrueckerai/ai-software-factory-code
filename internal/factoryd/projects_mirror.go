package factoryd

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// SetMirrorState records the registrar's reading of project's mirror of
// direction.
func (s *mirrorStore) SetMirrorState(ctx context.Context, project, direction, state, lastError string, lastUpdate time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE project_mirrors SET state = $3, last_error = $4, last_update = $5, updated_at = now()
		WHERE project = $1 AND direction = $2`, project, direction, state, lastError, sql.NullTime{Time: lastUpdate, Valid: !lastUpdate.IsZero()})
	return err
}

// SetMirrorSynced records sha as the GitHub head project's export last
// brought back and result as what the last GitHubSync answered.
func (s *mirrorStore) SetMirrorSynced(ctx context.Context, project, sha, result string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE project_mirrors SET synced = $2, sync_result = $3, updated_at = now()
		WHERE project = $1 AND direction = 'export'`, project, sha, result)
	return err
}

// GitHubCards are repository's done cards with a pull request that
// finished since since and have no GitHub pull request yet or an open
// one, oldest first.
func (s *mirrorStore) GitHubCards(ctx context.Context, repository string, since time.Time) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+TaskColumns+` FROM tasks WHERE repository = $1 AND status = 'done' AND pr_number > 0
		AND finished_at >= $2 AND github_pr_state IN ('', 'open') ORDER BY finished_at, id`, repository, since)
}

// SetGitHubPR records task id's GitHub pull request and its state.
func (s *mirrorStore) SetGitHubPR(ctx context.Context, id string, number int64, url, state string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET github_pr = $2, github_pr_url = $3, github_pr_state = $4 WHERE id = $1`,
		id, number, url, state)
	return OneRow(res, err, "task "+id)
}

// WaitingImports are the import rows not imported of projects not in
// files, by project, without their tokens: filings not loaded yet, or
// projects whose file went before their import.
func (s *mirrorStore) WaitingImports(ctx context.Context, files []string) ([]Mirror, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT project, remote, state, pr FROM project_mirrors
		WHERE direction = 'import' AND state NOT LIKE 'imported%' AND project <> ALL($1::text[]) ORDER BY project`, files)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mirror
	for rows.Next() {
		m := Mirror{Direction: MirrorImport}
		if err := rows.Scan(&m.Project, &m.Remote, &m.State, &m.PR); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteImport deletes project's import row, with its token, while pull
// request pr still files it.
func (s *mirrorStore) DeleteImport(ctx context.Context, project string, pr int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM project_mirrors WHERE project = $1 AND direction = 'import' AND pr = $2`, project, pr)
	return OneRow(res, err, fmt.Sprintf("import row of %s filed by #%d", project, pr))
}

// MirrorStore is what the registrar reads and writes of the mirror rows
// (PGStore).
type MirrorStore interface {
	MirrorToken(ctx context.Context, project, direction string) (Mirror, bool, error)
	SetMirrorState(ctx context.Context, project, direction, state, lastError string, lastUpdate time.Time) error
	SetMirrorToken(ctx context.Context, project, direction, token string) error
	WaitingImports(ctx context.Context, files []string) ([]Mirror, error)
	DeleteImport(ctx context.Context, project string, pr int64) error
	SetMirrorSynced(ctx context.Context, project, sha, result string) error
	GitHubCards(ctx context.Context, repository string, since time.Time) ([]kernel.Task, error)
	SetGitHubPR(ctx context.Context, id string, number int64, url, state string) error
}

// mirrorStates records the state of every project's export: "synced
// <ago>" after a clean sync, "failed: <the error's first line>" after a
// failed one or with no push mirror on Forgejo, the row's own before the
// first sync. The token is taken out of Forgejo's error.
func (r *Registrar) mirrorStates(ctx context.Context) {
	if r.Mirrors == nil {
		return
	}
	ps, err := r.Store.Projects(ctx)
	if err != nil {
		log.Printf("projects: mirrors: %v", err)
		return
	}
	for _, p := range ps {
		m, ok, err := r.Mirrors.MirrorToken(ctx, p.Name, MirrorExport)
		ok = ok && m.Mode != ModePullRequests
		var pms []forge.PushMirror
		if ok && err == nil {
			pms, err = r.Forgejo.PushMirrors(ctx, p.Repo())
		}
		if !ok || err != nil {
			if err != nil {
				log.Printf("project %s: github export: %v", p.Name, err)
			}
			continue
		}
		state, lastErr, last := "failed: Forgejo holds no push mirror to "+m.Remote, "", time.Time{}
		if i := slices.IndexFunc(pms, func(pm forge.PushMirror) bool { return strings.EqualFold(pm.RemoteAddress, GitHubAddress(m.Remote)) }); i >= 0 {
			lastErr, last, state = strings.ReplaceAll(pms[i].LastError, m.Token, "[token]"), pms[i].LastUpdate, m.State
			first, _, _ := strings.Cut(lastErr, "\n")
			switch {
			case lastErr != "":
				state = "failed: " + textutil.Truncate(first, 120)
			case !last.IsZero():
				state = "synced " + textutil.Ago(time.Since(last))
			}
		}
		if err := r.Mirrors.SetMirrorState(ctx, p.Name, MirrorExport, state, lastErr, last); err != nil {
			log.Printf("project %s: github export: %v", p.Name, err)
		}
	}
}
