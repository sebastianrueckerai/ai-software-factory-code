package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// KindChat is the kind of a project's chat task: the standing task the
// project agent's model calls book under, its one capability
// policy.ClassChat. It runs no workflow and is no card: the board, the
// heal pass and the card actions leave it out.
const KindChat = "chat"

// ChatTaskID is project name's chat task in the UTC month of at: a new
// task each month, so its budget is the month's. In the month the
// project's registration began (registered), the id also names that
// start, so a project removed and registered again within one month gets
// a chat of its own.
func ChatTaskID(name string, registered, at time.Time) string {
	at = at.UTC()
	id := "t-chat-" + name + "-"
	if registered.After(time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)) {
		id += registered.UTC().Format("02T150405-")
	}
	return id + at.Format("2006-01")
}

// EnsureChatTask is project name's chat task for the month of at, filed
// running with budget the first time: a later call that month raises the
// task's budget to budget when the policy's rose, and never lowers it, so
// a fund above the policy stays. An earlier month's task still running
// closes (finished now) as its month ended, so the settlement pass
// settles it and the gateway takes no more of its calls. The projects
// row's created_at is the registration's start.
func (s *storeBase) EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (kernel.Task, error) {
	var registered time.Time
	if err := s.db.QueryRowContext(ctx, `SELECT created_at FROM projects WHERE name = $1`, name).Scan(&registered); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return kernel.Task{}, err
	}
	t := kernel.Task{ID: ChatTaskID(name, registered, at), Kind: KindChat, Status: "running", BudgetEUR: budget, Repository: repository,
		RequiredCapabilities: []string{policy.ClassChat},
		Objective:            "the project agent's chat of " + name + " in " + at.UTC().Format("2006-01"), Source: kernel.SourceChat}
	if err := s.InsertTask(ctx, t, `ON CONFLICT (id) DO UPDATE SET budget_eur = EXCLUDED.budget_eur WHERE tasks.budget_eur < EXCLUDED.budget_eur`); err != nil {
		return kernel.Task{}, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET status = 'closed', finished_at = now(), closing_reason = 'its month ended'
		WHERE kind = $1 AND repository = $2 AND id <> $3 AND status = 'running'`, KindChat, repository, t.ID); err != nil {
		return kernel.Task{}, err
	}
	got, ok, err := s.Task(ctx, t.ID)
	if err == nil && !ok {
		err = fmt.Errorf("chat task %s not found after its insert", t.ID)
	}
	return got, err
}

// CurrentConversationSQL is the current conversation of login $2 on
// repository $1: the thread they opened last; with none, one past their
// highest (1 before their first).
const CurrentConversationSQL = `coalesce(
	(SELECT conversation FROM chat_conversations WHERE repository = $1 AND login = $2 AND current),
	(SELECT max(conversation) + 1 FROM chat_conversations WHERE repository = $1 AND login = $2), 1)`

// ProjectSpend is a project's ledger spend in one UTC month: EUR is the
// project cap's count, from the project's newest reset in the month
// (Reset, nil without one), ChatEUR the part of it its chat tasks
// booked, and AllEUR the month's whole. Hit says the gateway refused a
// call at the project's month cap since its count started.
type ProjectSpend struct {
	EUR, ChatEUR, AllEUR float64
	Hit                  bool
	Reset                *policy.CapReset
}

// ProjectMonthSpend is repository's spend over the ledger in the UTC month
// of at, as the gateway's project headroom counts it.
func (s *storeBase) ProjectMonthSpend(ctx context.Context, repository string, at time.Time) (ProjectSpend, error) {
	var p ProjectSpend
	r := policy.CapReset{Cap: policy.CapProject, Repository: repository}
	counted := policy.CountedSQL(policy.CapProject, "$1", "$2::timestamptz", "t.finished_at")
	err := s.db.QueryRowContext(ctx, `SELECT s.eur, s.chat, s.whole,
		EXISTS (SELECT 1 FROM audit a JOIN tasks r ON r.id = a.task_id
			WHERE a.decision = $4 AND r.repository = $1 AND a.ts >= `+policy.CapCountStartSQL(policy.CapProject, "$1", "$2::timestamptz")+`),
		COALESCE(n.id, 0), COALESCE(n.at, 'epoch'), COALESCE(n.login, ''), COALESCE(n.before_eur, 0)
		FROM (SELECT COALESCE(sum(l.eur) FILTER (WHERE `+counted+`), 0)::float8 AS eur,
				COALESCE(sum(l.eur) FILTER (WHERE t.kind = $3 AND `+counted+`), 0)::float8 AS chat,
				COALESCE(sum(l.eur), 0)::float8 AS whole
			FROM ledger l JOIN tasks t ON t.id = l.task_id
			WHERE t.repository = $1 AND l.day >= date_trunc('month', $2::timestamptz AT TIME ZONE 'UTC')::date
			AND l.day < (date_trunc('month', $2::timestamptz AT TIME ZONE 'UTC') + interval '1 month')::date) s
		LEFT JOIN LATERAL (`+policy.NewestResetSQL(policy.CapProject, "$1", "$2::timestamptz")+`) n ON true`,
		repository, at, KindChat, policy.RefusedProjectCap).Scan(&p.EUR, &p.ChatEUR, &p.AllEUR, &p.Hit, &r.ID, &r.At, &r.Login, &r.BeforeEUR)
	if err != nil {
		return ProjectSpend{}, err
	}
	if r.ID != 0 {
		p.Reset = &r
	}
	return p, nil
}

// TaskSpendSince is task id's ledger spend booked at or after since.
func (s *storeBase) TaskSpendSince(ctx context.Context, id string, since time.Time) (float64, error) {
	var eur float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(sum(eur), 0)::float8 FROM ledger WHERE task_id = $1 AND created_at >= $2`,
		id, since).Scan(&eur)
	return eur, err
}
