package factoryd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// NewReadToken is a fresh FACTORY_READ_TOKEN and the hash the row keeps.
func NewReadToken() (token, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on Linux
	}
	token = hex.EncodeToString(b)
	return token, kernel.HashToken(token)
}

// ResourceQuotaHard is the quota's ResourceQuota: CPU and memory bound
// requests and limits alike, storage the claims' requests.
func ResourceQuotaHard(q policy.Quota) map[string]any {
	return map[string]any{
		"requests.cpu": q.CPU, "limits.cpu": q.CPU,
		"requests.memory": q.Memory, "limits.memory": q.Memory,
		"requests.storage": q.Storage,
	}
}

// FactoryPRCardStore is what a pass that turns a pull request factoryd
// opened into a card needs from the store (roadmap 187): to file the row
// with the open pull request linked, to read the cards a pull request already
// has and whether one reached the gates, so it files again only what its
// own failure ended, and to record its close of the card it replaces.
// PGStore answers to it; a test may give a Registrar both this and
// ProjectStore in one Store.
type FactoryPRCardStore interface {
	CreateTask(ctx context.Context, t kernel.Task) error
	CreateHumanCard(ctx context.Context, t kernel.Task, ask HumanAsk) (kernel.Task, bool, error)
	// TasksByPR are the cards whose rows link pull request number on
	// repository, newest first; none means the pull request has none yet.
	TasksByPR(ctx context.Context, repository string, number int64) ([]kernel.Task, error)
	// ReachedReview reports whether task id ever moved to in-review: its
	// pull request reached the gates.
	ReachedReview(ctx context.Context, id string) (bool, error)
	InsertIntakeEvent(ctx context.Context, e IntakeEvent) (int64, error)
	IntakeEvents(ctx context.Context, taskID string) ([]IntakeEvent, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	// a project without agents gets a human card (FileFactoryPRTask)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
}

// ProjectStore is the projects: the configuration's files joined with
// the projects table.
type ProjectStore interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
	Project(ctx context.Context, name string) (kernel.Project, bool, error)
	// EnsureProjectRows inserts a row for each name that has none and
	// returns the names it inserted.
	EnsureProjectRows(ctx context.Context, names []string) ([]string, error)
	SetProjectTokens(ctx context.Context, name string, t ProjectTokens) error
	// ClaimReadToken stores hash as the read token's when none is stored
	// and reports whether it did: of two reconciles racing, only the one
	// that stored its hash sets the Actions secret.
	ClaimReadToken(ctx context.Context, name, hash string) (bool, error)
	ForgetReadToken(ctx context.Context, name, hash string) error
	// SetProjectReady sets ready_at unless it is set.
	SetProjectReady(ctx context.Context, name string) error
}

// RemovalStore's halves (roadmap 272): the cards a removal reads and the
// rows it deletes.

// ProjectTasks are every card of repository, open and ended, oldest
// first: remove-project refuses while one is open and names their tasks'
// LiteLLM keys.
func (s *projectsStore) ProjectTasks(ctx context.Context, repository string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+TaskColumns+` FROM tasks WHERE repository = $1 ORDER BY created_at, id`, repository)
}

// DeleteProject removes project's row, its minted tokens with it. Its
// tasks, events, ledger, audit and chat rows stay as history.
func (s *projectsStore) DeleteProject(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM projects WHERE name = $1`, name)
	return err
}

// RetireProjectRows keeps the rows of project name's registration as
// history under a key no registration holds: in every table, a
// repository or project column that holds name or repository gets the
// suffix @removed-<at>. A project registered again under the same name
// and repository then never meets the old registration's tasks, cases,
// asks or chat. cloud_resources is left out: its project column names a
// kind of resource. It says how many rows moved.
func (s *projectsStore) RetireProjectRows(ctx context.Context, name, repository string, at time.Time) (int64, error) {
	cols, err := queryAll(ctx, s.db, `SELECT c.table_name, c.column_name FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
		WHERE c.table_schema = current_schema() AND c.column_name IN ('repository', 'project') AND c.table_name <> 'cloud_resources'
		ORDER BY 1, 2`, nil, func(row rowScanner) (c [2]string, err error) {
		return c, row.Scan(&c[0], &c[1])
	})
	if err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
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
func (s *projectsStore) DeleteProjectMirrors(ctx context.Context, project string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM project_mirrors WHERE project = $1`, project)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteProjectImages deletes project's image_pins and image_builds rows
// and says how many went.
func (s *projectsStore) DeleteProjectImages(ctx context.Context, project string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `WITH pins AS (DELETE FROM image_pins WHERE project = $1 RETURNING 1),
		builds AS (DELETE FROM image_builds WHERE project = $1 RETURNING 1)
		SELECT (SELECT count(*) FROM pins) + (SELECT count(*) FROM builds)`, project).Scan(&n)
	return n, err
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

func (s *projectsStore) ClaimReadToken(ctx context.Context, name, hash string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET read_token_hash = $2, updated_at = now() WHERE name = $1 AND read_token_hash = ''`, name, hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *projectsStore) SetProjectReady(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET ready_at = now() WHERE name = $1 AND ready_at IS NULL`, name)
	return err
}

// ForgetReadToken clears the stored hash when it is still hash, so the
// next reconcile mints a fresh token.
func (s *projectsStore) ForgetReadToken(ctx context.Context, name, hash string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET read_token_hash = '' WHERE name = $1 AND read_token_hash = $2`, name, hash)
	return err
}

// ListenerYAML is what the infra commit for the project's hostnames adds
// to the edge gateway: one HTTPS listener per hostname
// admitting only its namespace, its Certificate, and the hostnames for
// the HTTP to HTTPS redirect route.
func ListenerYAML(p kernel.Project) string {
	var listeners, certs, hosts strings.Builder
	for _, e := range p.Environments {
		if e.Hostname == "" {
			continue
		}
		label, _, _ := strings.Cut(e.Hostname, ".")
		secret := strings.ReplaceAll(e.Hostname, ".", "-")
		fmt.Fprintf(&listeners, `    - name: https-%s
      protocol: HTTPS
      port: 443
      hostname: %s
      tls:
        mode: Terminate
        certificateRefs:
          - kind: Secret
            name: %s-tls
      allowedRoutes:
        namespaces:
          from: Selector
          selector:
            matchLabels: {kubernetes.io/metadata.name: %s}
`, label, e.Hostname, secret, e.Namespace)
		fmt.Fprintf(&certs, `---
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: %s
  namespace: forgejo
spec:
  secretName: %s-tls
  dnsNames: [%s]
  issuerRef:
    name: letsencrypt-production
    kind: ClusterIssuer
`, secret, secret, e.Hostname)
		fmt.Fprintf(&hosts, ", %s", e.Hostname)
	}
	if listeners.Len() == 0 {
		return ""
	}
	return "# k8s/platform/gateway-api/edge.yaml: append to edge-gateway's listeners\n" + listeners.String() +
		"# add to the git-redirect route's hostnames: " + strings.TrimPrefix(hosts.String(), ", ") + "\n" + certs.String()
}

// OwnProject is the project whose namespaces hold ns, factoryd's own
// namespace: the factory's own code, found by its file.
func OwnProject(ctx context.Context, store interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}, ns string) (kernel.Project, bool, error) {
	return FindProject(ctx, store, func(p kernel.Project) bool { return p.File && slices.Contains(p.Namespaces, ns) })
}
