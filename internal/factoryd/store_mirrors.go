package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sealed"
)

const (
	// MirrorExport is a project's push mirror to GitHub, kept by Forgejo.
	MirrorExport = "export"
	// MirrorImport is a new project's GitHub repository, which
	// registration copies into its Forgejo repository once; its token,
	// empty for a public one, is forgotten after the copy. Its state is
	// pending, copying since the copy's start, then imported or failed;
	// its last update the copy's start, then an import's end. It lives
	// until registration consumes it or the infra pull request that files
	// its project, its PR, closes unmerged.
	MirrorImport = "import"
	// ModeMirror is an export Forgejo keeps as a push mirror of every
	// branch and tag; ModePullRequests one that takes each card merged
	// since to GitHub as a pull request (githubPass).
	ModeMirror       = "mirror"
	ModePullRequests = "pull_requests"
)

// mirrorStore holds the projects' GitHub mirror rows: its SQL on the
// base's pool.
type mirrorStore struct{ *storeBase }

// Mirror is a project's project_mirrors row: Remote is the GitHub
// repository, owner/name; State the registrar's reading of its last sync.
// Token is set only by MirrorToken, the registrar's and the chat export's
// read; at rest it is sealed (sealMirrorToken), never the token itself.
// Mode is an export's; Since when the row was put with its remote and
// mode; Synced the GitHub default branch's head the last GitHubSync
// brought back, SyncResult what the last one answered. PR is an import's
// infra pull request, 0 before it opens.
type Mirror struct {
	Project, Direction, Remote, Username, Token, State, LastError, Mode, Synced, SyncResult string
	LastUpdate, Since                                                                       time.Time
	PR                                                                                      int64
}

// mirrorTokenKeyLabel derives the mirror token key from the seal key
// (SetSealKey): its own fixed label, so the key differs from every other
// use of the console session key, the console's OAuth tokens' included.
const mirrorTokenKeyLabel = "project-mirror-tokens-v1"

// errMirrorToken: the stored mirror token does not open.
var errMirrorToken = errors.New("the stored mirror token does not decrypt")

// errNoSealKey: the store cannot seal or open a mirror token.
var errNoSealKey = errors.New("the mirror seal key is not set (CONSOLE_SESSION_KEY)")

// sealMirrorToken seals project's mirror token for the row: AES-256-GCM
// under the seal key with mirrorTokenKeyLabel, a fresh nonce and the
// project's name as additional data, so the stored value is not the token
// and one project's does not open as another's; "" seals to "" (an
// import's public source). Without a seal key no token is stored at all.
func (s *mirrorStore) sealMirrorToken(project, token string) (string, error) {
	if token == "" {
		return "", nil
	}
	key := s.sealKeyBytes()
	if len(key) == 0 {
		return "", fmt.Errorf("project %s: a mirror token cannot be stored: %w", project, errNoSealKey)
	}
	return sealed.Seal(key, mirrorTokenKeyLabel, token, project)
}

// openMirrorToken opens a stored mirror token of project; a value that
// does not open is an error naming the project, never a plain-text
// fallback.
func (s *mirrorStore) openMirrorToken(project, stored string) (string, error) {
	if stored == "" {
		return "", nil
	}
	key := s.sealKeyBytes()
	if len(key) == 0 {
		return "", fmt.Errorf("project %s: the mirror token cannot be read: %w", project, errNoSealKey)
	}
	tok, err := sealed.Open(key, mirrorTokenKeyLabel, stored, project)
	if err != nil {
		return "", fmt.Errorf("project %s: %w", project, errMirrorToken)
	}
	return tok, nil
}

// PutMirror stores m as its project's mirror of its direction, a new
// token (sealed at rest, sealMirrorToken), mode (default ModeMirror) and
// pull request with no sync yet; a row of the same remote and mode keeps
// its since and its last GitHubSync.
func (s *mirrorStore) PutMirror(ctx context.Context, m Mirror) error {
	token, err := s.sealMirrorToken(m.Project, m.Token)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO project_mirrors (project, direction, remote, username, token, state, mode, pr)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (project, direction) DO UPDATE SET remote = $3, username = $4, token = $5, state = $6, mode = $7, pr = $8,
			last_error = '', last_update = NULL, updated_at = now(),
			since = CASE WHEN project_mirrors.remote = $3 AND project_mirrors.mode = $7 THEN project_mirrors.since ELSE now() END,
			synced = CASE WHEN project_mirrors.remote = $3 AND project_mirrors.mode = $7 THEN project_mirrors.synced ELSE '' END,
			sync_result = CASE WHEN project_mirrors.remote = $3 AND project_mirrors.mode = $7 THEN project_mirrors.sync_result ELSE '' END`,
		m.Project, m.Direction, m.Remote, m.Username, token, m.State, cmp.Or(m.Mode, ModeMirror), m.PR)
	return err
}

// Mirror is project's mirror of direction without its token.
func (s *mirrorStore) Mirror(ctx context.Context, project, direction string) (Mirror, bool, error) {
	return s.mirror(ctx, project, direction, `''`)
}

// MirrorToken is project's mirror of direction with its token, opened
// from its sealed rest (openMirrorToken): the registrar's read and the
// chat export's, which pushes with the token the projects page's form
// stored; never a page's or a tool answer's.
func (s *mirrorStore) MirrorToken(ctx context.Context, project, direction string) (Mirror, bool, error) {
	m, ok, err := s.mirror(ctx, project, direction, `token`)
	if err == nil && ok {
		m.Token, err = s.openMirrorToken(project, m.Token)
	}
	return m, ok, err
}

func (s *mirrorStore) mirror(ctx context.Context, project, direction, token string) (Mirror, bool, error) {
	m := Mirror{Project: project, Direction: direction}
	var last sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT remote, username, `+token+`, state, last_error, last_update, mode, synced, sync_result, since, pr
		FROM project_mirrors WHERE project = $1 AND direction = $2`, project, direction).
		Scan(&m.Remote, &m.Username, &m.Token, &m.State, &m.LastError, &last, &m.Mode, &m.Synced, &m.SyncResult, &m.Since, &m.PR) // #nosec G202 -- token is the caller's column name, '' or token
	if errors.Is(err, sql.ErrNoRows) {
		return Mirror{}, false, nil
	}
	m.LastUpdate = last.Time
	return m, err == nil, err
}

// SetMirrorToken replaces the token of project's mirror of direction,
// sealed at rest; the empty token clears it.
func (s *mirrorStore) SetMirrorToken(ctx context.Context, project, direction, token string) error {
	sealedTok, err := s.sealMirrorToken(project, token)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE project_mirrors SET token = $3, updated_at = now() WHERE project = $1 AND direction = $2`,
		project, direction, sealedTok)
	return err
}

// SetImportPR records pr as the infra pull request that files project's
// import row.
func (s *mirrorStore) SetImportPR(ctx context.Context, project string, pr int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE project_mirrors SET pr = $2, updated_at = now() WHERE project = $1 AND direction = 'import'`,
		project, pr)
	return OneRow(res, err, "import row of "+project)
}

// ClearGitHubFailures empties the failed state of repository's cards
// without a GitHub pull request: each export put gives them one more try.
func (s *mirrorStore) ClearGitHubFailures(ctx context.Context, repository string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET github_pr_state = '' WHERE repository = $1 AND github_pr = 0 AND github_pr_state LIKE 'failed:%'`,
		repository)
	return err
}

// DeleteMirror forgets project's mirror of direction.
func (s *mirrorStore) DeleteMirror(ctx context.Context, project, direction string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM project_mirrors WHERE project = $1 AND direction = $2`, project, direction)
	return err
}

// GitHubAddress is the push mirror address of GitHub repository remote,
// owner/name.
func GitHubAddress(remote string) string { return "https://github.com/" + remote + ".git" }
