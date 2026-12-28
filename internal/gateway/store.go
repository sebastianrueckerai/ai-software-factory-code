package gateway

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
)

type Task struct {
	ID        string
	BudgetEUR float64
	SpentEUR  float64
	Status    string
	// Classes are the task's capability classes (tasks.required_capabilities).
	Classes []string
	// Repository is the task's owner/name: the project of its resource
	// envelope.
	Repository string
	// Source is the card's source (tasks.source).
	Source string
	// ToolImage is the image a tool card adds its tool to (tasks.tool_image),
	// "" for a card that is no tool card nor continues one.
	ToolImage string
	// ModelAlias is the alias of the task's current session
	// (tasks.model_alias), set before its pod starts: the one alias its
	// agent may call.
	ModelAlias string
}

// TaskCosts is a task's own truth over its model calls: how many it made
// (its audit rows with no tool) and the tokens they reported.
type TaskCosts struct {
	Calls        int
	PromptTokens int
	CachedTokens int
	OutputTokens int
}

// The audit decisions that give a session a skill's text: the manual tool's
// read of the skill, and the hand-out at the first call of a tool the skill
// gates. Both rows hold the skill's name as their reason.
const (
	DecisionSkillRead   = "skill_read"
	DecisionSkillHanded = "skill_handed"
)

type AuditRow struct {
	TaskID string
	// Session and Step are the agent session of a tool call and the step
	// it runs, "" for every other row.
	Session string
	Step    string
	// Kind is the factoryd purpose of the call (policy.Purposes), factoryd
	// for a factoryd call refused before its purpose is known, "" for an
	// agent's: stored as agent.
	Kind string
	// Thread is the chat thread a factoryd call served (roadmap 239), ""
	// for every other call.
	Thread     string
	Decision   string
	Reason     string
	ModelAlias string
	// Tool is the tool of an MCP tool call ("" for a model call).
	Tool     string
	SpendEUR *float64
	// PolicyVersion is the policy version the decision was made under; nil
	// only when no version could be read.
	PolicyVersion *int64
	// OutputLimit and HoldEUR are an admitted call's clamped output limit
	// and the worst case held for it.
	OutputLimit *int
	HoldEUR     *float64
	// OverHold is the booking's COST OVER HOLD flag (policy.OverHold), ""
	// within the hold or without a booking.
	OverHold string
	// Deployment is the LiteLLM deployment that answered a model call, as
	// LiteLLM names it (provider/model); "" when LiteLLM named none.
	Deployment string
	// The call's own truth (roadmap 198 item 1): the tokens the provider
	// reported, 0 on a call that never reported them; the modeled
	// pay-as-you-go cost LiteLLM computed from them, nil when none was
	// reported (under the GLM Coding Plan no money is billed: tokens are
	// the stored fact, every EUR figure a modeled equivalent); how long
	// the call ran from its admit to its booking; and the upstream HTTP
	// status, "" when the call never went upstream.
	PromptTokens, CachedTokens, OutputTokens int
	CallCostEUR                              *float64
	DurationMS                               int
	Status                                   string
}

func (row AuditRow) kind() string { return cmp.Or(row.Kind, AuditKindAgent) }

// AuditKindAgent is the audit kind of an agent's call.
const AuditKindAgent = "agent"

// EventRow is one row on the events table the gateway shares with
// factoryd (schema's factoryd/20261010230000_events.sql): factoryd's
// freeze card and the retry switch read the class_frozen and
// class_resumed rows by repository and task.
type EventRow struct {
	// Repository and TaskID are the task's owner/name and id; the events
	// table holds repository NOT NULL, so a task without one writes "".
	Repository string
	TaskID     string
	// Kind is "class_frozen" on an arm and "class_resumed" on an end.
	Kind string
	// Detail carries the class, the reset and the provider's words.
	Detail map[string]any
}

// Store is the task and audit state every gateway decision reads and writes.
// The production implementation is Postgres; tests use an in-memory fake.
type Store interface {
	Task(ctx context.Context, id string) (Task, bool, error)
	// TaskCosts reads id's model-call totals: the count of its audit
	// rows with tool = '' and the sums of their token columns; ok is
	// false when no task row holds id.
	TaskCosts(ctx context.Context, id string) (TaskCosts, bool, error)
	InsertAudit(ctx context.Context, row AuditRow) error
	// HasAudit is true once session of task holds an audit row with
	// reason and one of decisions.
	HasAudit(ctx context.Context, task, session, reason string, decisions ...string) (bool, error)
	// InsertEvent writes one row on the events table factoryd reads;
	// best-effort on the caller's side.
	InsertEvent(ctx context.Context, row EventRow) error
	// FreezeStands reports whether class's newest freeze row is a
	// class_frozen, with its reset and words: a freeze no class_resumed
	// ended.
	FreezeStands(ctx context.Context, class string) (reset, words string, stands bool, err error)
	CurrentPolicy(ctx context.Context) (policy.Version, bool, error)
	// TakeHold admits a call into the free task and day headroom (see
	// policy.TakeHold); a *policy.Refusal when it does not fit.
	TakeHold(ctx context.Context, r policy.HoldRequest, at time.Time) (policy.Hold, error)
	// ReleaseHold books the call's cost (nil = the hold) onto the task and
	// the ledger, with the call's usage, and returns the task's spend.
	ReleaseHold(ctx context.Context, h policy.Hold, cost *float64, u policy.Usage) (policy.Booking, error)
}

// PGStore is the Postgres task store, pgx/v5 in stdlib mode.
type PGStore struct {
	db *sql.DB
}

// OpenStore opens the task store and applies pending migrations on boot.
// An empty databaseURL makes pgx assemble the connection from the PG* vars.
func OpenStore(ctx context.Context, databaseURL string) (*PGStore, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, err
	}
	s := &PGStore{db: db}
	if err := schema.Migrate(ctx, db); err != nil {
		db.Close() // #nosec G104 -- already returning the migrate error; the close error would only mask it
		return nil, err
	}
	return s, nil
}

func (s *PGStore) Task(ctx context.Context, id string) (Task, bool, error) {
	var t Task
	var classes []byte
	err := s.db.QueryRowContext(ctx,
		`SELECT id, budget_eur::float8, spent_eur::float8, status, required_capabilities, repository, source, COALESCE(tool_image, ''), model_alias FROM tasks WHERE id = $1`, id,
	).Scan(&t.ID, &t.BudgetEUR, &t.SpentEUR, &t.Status, &classes, &t.Repository, &t.Source, &t.ToolImage, &t.ModelAlias)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, err
	}
	if err := json.Unmarshal(classes, &t.Classes); err != nil {
		return Task{}, false, fmt.Errorf("task %s required_capabilities: %w", id, err)
	}
	return t, true, nil
}

// TaskCosts aggregates id's model calls: its audit rows with no tool and
// the sums of their token columns, 0 for a task that called nothing.
func (s *PGStore) TaskCosts(ctx context.Context, id string) (TaskCosts, bool, error) {
	var tc TaskCosts
	err := s.db.QueryRowContext(ctx,
		`SELECT count(a.id), COALESCE(sum(a.prompt_tokens), 0), COALESCE(sum(a.cached_tokens), 0), COALESCE(sum(a.output_tokens), 0)
		 FROM tasks t LEFT JOIN audit a ON a.task_id = t.id AND a.tool = '' WHERE t.id = $1`, id,
	).Scan(&tc.Calls, &tc.PromptTokens, &tc.CachedTokens, &tc.OutputTokens)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskCosts{}, false, nil
	}
	if err != nil {
		return TaskCosts{}, false, err
	}
	return tc, true, nil
}

// InsertAudit writes row with its task's issue author
// (policy.AuditAuthorSQL).
func (s *PGStore) InsertAudit(ctx context.Context, row AuditRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO audit (task_id, decision, reason, model_alias, tool, spend_eur, policy_version_id, output_limit, hold_eur, over_hold, kind, deployment,
		 prompt_tokens, cached_tokens, output_tokens, call_cost_eur, duration_ms, status, thread, session, step, author)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, `+policy.AuditAuthorSQL("$1")+`)`, // #nosec G202 -- the author clause is policy's constant SQL around the task's placeholder
		row.TaskID, row.Decision, row.Reason, row.ModelAlias, row.Tool, row.SpendEUR, row.PolicyVersion, row.OutputLimit, row.HoldEUR, row.OverHold, row.kind(), row.Deployment,
		row.PromptTokens, row.CachedTokens, row.OutputTokens, row.CallCostEUR, row.DurationMS, row.Status, row.Thread, row.Session, row.Step)
	return err
}

func (s *PGStore) HasAudit(ctx context.Context, task, session, reason string, decisions ...string) (bool, error) {
	var has bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM audit WHERE task_id = $1 AND session = $2 AND reason = $3 AND decision = ANY($4))`,
		task, session, reason, decisions).Scan(&has)
	return has, err
}

// InsertEvent writes row on the shared events table factoryd reads.
func (s *PGStore) InsertEvent(ctx context.Context, row EventRow) error {
	detail, err := json.Marshal(row.Detail)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO events (repository, task_id, kind, actor, via, detail) VALUES ($1, $2, $3, 'gateway', 'gateway', $4)`,
		row.Repository, row.TaskID, row.Kind, detail)
	return err
}

// FreezeStands reads the newest class_frozen or class_resumed row of class.
func (s *PGStore) FreezeStands(ctx context.Context, class string) (reset, words string, stands bool, err error) {
	var kind string
	err = s.db.QueryRowContext(ctx, `SELECT kind, COALESCE(detail->>'reset', ''), COALESCE(detail->>'words', '') FROM events
		WHERE kind IN ('class_frozen', 'class_resumed') AND detail->>'class' = $1 ORDER BY id DESC LIMIT 1`, class).Scan(&kind, &reset, &words)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return reset, words, kind == "class_frozen", err
}

func (s *PGStore) CurrentPolicy(ctx context.Context) (policy.Version, bool, error) {
	return policy.Current(ctx, s.db)
}

// StoreAway says err is the database being away, as while it restarts or
// moves to another node: no connection, one that broke, or a server that
// shuts down, starts or takes no writes any more.
func StoreAway(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		class := pe.Code[:min(2, len(pe.Code))]
		// 08: connection; 53300: too many connections; 57P: shut down,
		// crashed or starting; 25006: a primary that became a standby
		return class == "08" || pe.Code == "53300" || strings.HasPrefix(pe.Code, "57P") || pe.Code == "25006"
	}
	var op *net.OpError
	return errors.As(err, &op) || errors.As(err, new(*pgconn.ConnectError)) || errors.Is(err, driver.ErrBadConn) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func (s *PGStore) TakeHold(ctx context.Context, r policy.HoldRequest, at time.Time) (policy.Hold, error) {
	return policy.TakeHold(ctx, s.db, r, at)
}

func (s *PGStore) ReleaseHold(ctx context.Context, h policy.Hold, cost *float64, u policy.Usage) (policy.Booking, error) {
	return policy.ReleaseHold(ctx, s.db, h, cost, u)
}

// DB is the store's pool, shared with the cloud registry on the same
// database.
func (s *PGStore) DB() *sql.DB { return s.db }
