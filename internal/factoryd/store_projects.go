package factoryd

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// projectsStore reads the projects, their rows joined with the
// configuration's files, and ends a project's work: its SQL on the base's
// pool.
type projectsStore struct{ *storeBase }

// projectsOf joins the rows with version v's project files: a file's
// settings over its row's tokens (a file without a row has none yet), and
// a row without a file marked so, by name.
func projectsOf(rows []kernel.Project, v policy.Version) []kernel.Project {
	byName := map[string]kernel.Project{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	for name, c := range v.Projects {
		p := byName[name]
		p.Name, p.Repository, p.MergeRule, p.Objects, p.Agents = name, c.Repository, c.MergeRule, c.Objects, c.Agents
		p.Notify, p.Namespaces, p.Environments, p.Secrets, p.Egress = c.Notify, c.Namespaces, c.Environments, c.Secrets, c.Egress
		p.Quota, p.Envelope, p.Budget, p.File = v.Document.QuotaOf(c), v.Document.EnvelopeOf(c), c.Budget, true
		p.Process, p.Tracks = c.Process, v.Processes[c.Process].Tracks
		if c.Tokens != nil {
			p.Tokens = *c.Tokens
		}
		p.Template, p.TemplateFiles, p.Images = c.Template, v.Templates[c.Template], c.Images
		p.Companions, p.CacheGiB, p.CI = c.Companions, c.CacheCap(), c.CI
		byName[name] = p
	}
	out := slices.Collect(maps.Values(byName))
	slices.SortFunc(out, func(a, b kernel.Project) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// ProjectWork is what the factory still does for a project whose cards
// are final: its running chat tasks, its live cases and its plans without
// a plan_closed row, which the daemon's passes keep visiting.
type ProjectWork struct {
	Chats []string
	Cases []cases.Case
	Plans []string
}

// EndProjectWork ends repository's work in one transaction: it closes the
// chat tasks, withdraws the live cases and writes each open plan's
// plan_closed row, all for reason. dry lists the same and rolls back.
func (s *projectsStore) EndProjectWork(ctx context.Context, repository, reason string, dry bool) (ProjectWork, error) {
	var w ProjectWork
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return w, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	if err := tx.QueryRowContext(ctx, `WITH c AS (UPDATE tasks SET status = 'closed', finished_at = now(), closing_reason = $3
		WHERE repository = $1 AND kind = $2 AND status = 'running' RETURNING id)
		SELECT COALESCE(array_agg(id ORDER BY id), '{}') FROM c`, repository, kernel.KindChat, reason).Scan(pgtype.NewMap().SQLScanner(&w.Chats)); err != nil {
		return w, err
	}
	if w.Cases, err = s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE repository = $1 AND `+cases.CaseLive+` ORDER BY id`, repository); err != nil {
		return w, err
	}
	for _, c := range w.Cases {
		if err := withdrawCase(ctx, tx, c.ID, reason); err != nil {
			return w, err
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(array_agg(t.id ORDER BY t.id), '{}') FROM tasks t
		WHERE t.repository = $1 AND EXISTS (SELECT 1 FROM plan_revisions WHERE task_id = t.id)
		AND NOT EXISTS (SELECT 1 FROM events WHERE task_id = t.id AND kind = $2)`, repository, kernel.EventPlanClosed).Scan(pgtype.NewMap().SQLScanner(&w.Plans)); err != nil {
		return w, err
	}
	var closed []kernel.Event
	for _, id := range w.Plans {
		e, _, err := s.InsertEventTx(ctx, tx, kernel.Event{Repository: repository, TaskID: id, Kind: kernel.EventPlanClosed,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"criteria": 0, "reason": reason}})
		if err != nil {
			return w, err
		}
		closed = append(closed, e)
	}
	if dry {
		return w, nil
	}
	if err := tx.Commit(); err != nil {
		return w, err
	}
	for _, e := range closed {
		s.Publish(e)
	}
	return w, nil
}

const projectColumns = `name, read_token_hash, hook_secret_hash, host_key_hash, staging_hash, pull_token, git_token, merge_token, gate_token, chat_token, created_at, updated_at, ready_at`

// Projects are the current configuration's projects with their rows, and
// the rows no file names.
func (s *projectsStore) Projects(ctx context.Context) ([]kernel.Project, error) {
	v, _, err := policy.Current(ctx, s.db)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectColumns+` FROM projects`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ps []kernel.Project
	for rows.Next() {
		var p kernel.Project
		var ready sql.NullTime
		if err := rows.Scan(&p.Name, &p.ReadTokenHash, &p.HookSecretHash, &p.HostKeyHash, &p.StagingHash, &p.PullToken, &p.GitToken, &p.MergeToken, &p.GateToken, &p.ChatToken,
			&p.CreatedAt, &p.UpdatedAt, &ready); err != nil {
			return nil, err
		}
		p.ReadyAt = ready.Time
		ps = append(ps, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return projectsOf(ps, v), nil
}

func (s *projectsStore) Project(ctx context.Context, name string) (kernel.Project, bool, error) {
	return FindProject(ctx, s, func(p kernel.Project) bool { return p.Name == name })
}

// ProjectByRepository is the project whose file names repository.
func (s *projectsStore) ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error) {
	return FindProject(ctx, s, func(p kernel.Project) bool { return p.File && p.Repository == repository })
}

// FindProject is the first of s's projects match accepts, false when none
// does.
func FindProject(ctx context.Context, s interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}, match func(kernel.Project) bool) (kernel.Project, bool, error) {
	ps, err := s.Projects(ctx)
	if err != nil {
		return kernel.Project{}, false, err
	}
	if i := slices.IndexFunc(ps, match); i >= 0 {
		return ps[i], true, nil
	}
	return kernel.Project{}, false, nil
}

// ProjectTasks are every card of repository, open and ended, oldest
// first: remove-project refuses while one is open and names their tasks'
// LiteLLM keys.
func (s *projectsStore) ProjectTasks(ctx context.Context, repository string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1 ORDER BY created_at, id`, repository)
}

// ProjectTokens: an empty field leaves the stored one.
type ProjectTokens struct {
	ReadTokenHash, HookSecretHash, HostKeyHash, StagingHash, PullToken, GitToken, MergeToken, GateToken, ChatToken string
}

func (s *projectsStore) EnsureProjectRows(ctx context.Context, names []string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `INSERT INTO projects (name) SELECT unnest($1::text[]) ON CONFLICT DO NOTHING RETURNING name`, kernel.NonNil(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var created []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		created = append(created, n)
	}
	slices.Sort(created)
	return created, rows.Err()
}

func (s *projectsStore) SetProjectTokens(ctx context.Context, name string, t ProjectTokens) error {
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET read_token_hash = COALESCE(NULLIF($2, ''), read_token_hash),
		hook_secret_hash = COALESCE(NULLIF($3, ''), hook_secret_hash), pull_token = COALESCE(NULLIF($4, ''), pull_token),
		git_token = COALESCE(NULLIF($5, ''), git_token), merge_token = COALESCE(NULLIF($6, ''), merge_token),
		host_key_hash = COALESCE(NULLIF($7, ''), host_key_hash), staging_hash = COALESCE(NULLIF($8, ''), staging_hash),
		gate_token = COALESCE(NULLIF($9, ''), gate_token), chat_token = COALESCE(NULLIF($10, ''), chat_token), updated_at = now()
		WHERE name = $1`, name, t.ReadTokenHash, t.HookSecretHash, t.PullToken, t.GitToken, t.MergeToken, t.HostKeyHash, t.StagingHash, t.GateToken, t.ChatToken)
	return OneRow(res, err, "project "+name)
}
