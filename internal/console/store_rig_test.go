package console

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var (
	rigOpen   sync.Once
	rigShared *factoryd.PGStore
	rigErr    error
	rigStores sync.Map // the names of the tests that emptied it
)

// rigStore is the package's one Postgres database, opened once for the
// binary and emptied for the test: every table that holds a row is
// truncated, but the migrations' own and the cursors they seed, and every
// sequence they own that moved starts again at 1. A test that asks again,
// or a subtest of a test that asked, finds it as it stands.
func rigStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	// a test's rows need not outlive a crash of the server: a commit waits
	// for no disk flush
	rigOpen.Do(func() {
		rigShared, rigErr = factoryd.OpenStore(context.Background(), schematest.DSN(t, "console")+"&synchronous_commit=off")
	})
	if rigErr != nil {
		t.Fatal(rigErr)
	}
	for name := t.Name(); ; {
		if _, ok := rigStores.Load(name); ok {
			return rigShared
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			break
		}
		name = name[:i]
	}
	if _, err := rigShared.DB().ExecContext(context.Background(), `DO $$ DECLARE r record; filled text[] := '{}'; f boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public'
			AND tablename NOT IN ('schema_migrations', 'backfills', 'freeze_cursor', 'routine_merge_cursor') LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO f;
			IF f THEN filled := filled || quote_ident(r.tablename); END IF;
		END LOOP;
		IF cardinality(filled) > 0 THEN EXECUTE 'TRUNCATE ' || array_to_string(filled, ', ') || ' CASCADE'; END IF;
		FOR r IN SELECT q.schemaname, q.sequencename FROM pg_sequences q
			JOIN pg_class s ON s.relname = q.sequencename AND s.relkind = 'S'
			JOIN pg_depend d ON d.objid = s.oid AND d.deptype IN ('a', 'i')
			JOIN pg_class o ON o.oid = d.refobjid
			WHERE q.schemaname = 'public' AND q.last_value IS NOT NULL
			AND o.relname NOT IN ('schema_migrations', 'backfills', 'freeze_cursor', 'routine_merge_cursor') LOOP
			EXECUTE format('ALTER SEQUENCE %I.%I RESTART', r.schemaname, r.sequencename);
		END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	rigStores.Store(t.Name(), true)
	t.Cleanup(func() { rigStores.Delete(t.Name()) })
	return rigShared
}

// request files approval request q at its id as the gates file one: its
// row, and the approval_requested row that opens a merge or criteria
// request's case; a decided request is decided. A request filed again at
// its id replaces the first, its case and its row.
func (r *rig) request(t testing.TB, q factoryd.ApprovalRequest) {
	t.Helper()
	ctx := context.Background()
	db := r.pg.DB()
	for _, stmt := range []string{
		`DELETE FROM cases WHERE facts->>'approval' = $1::bigint::text`,
		`DELETE FROM events WHERE kind = 'approval_requested' AND detail->>'approval' = $1::bigint::text`,
		`DELETE FROM approval_requests WHERE id = $1`,
		`SELECT setval('approval_requests_id_seq', $1, false)`,
	} {
		if _, err := db.ExecContext(ctx, stmt, q.ID); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if q.Spec == nil {
		q.Spec = json.RawMessage(`{}`)
	}
	id, err := r.pg.OpenApproval(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	q.ID = id
	if !q.CreatedAt.IsZero() {
		if _, err := db.ExecContext(ctx, `UPDATE approval_requests SET created_at = $2 WHERE id = $1`, id, q.CreatedAt); err != nil {
			t.Fatal(err)
		}
	}
	if q.Kind != factoryd.ApprovalResource {
		row, err := factoryd.RequestRow(q)
		if err != nil {
			t.Fatal(err)
		}
		card, _, err := r.pg.Task(ctx, q.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pg.Record(ctx, kernel.Event{Repository: q.Project, TaskID: q.TaskID, IssueNumber: card.IssueNumber,
			Kind: kernel.EventApprovalRequested, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: row}); err != nil {
			t.Fatal(err)
		}
	}
	if q.Status != "" && q.Status != "pending" {
		if err := r.pg.DecideApproval(ctx, id, q.Kind, q.Status, q.DecidedBy, q.DecisionNote); err != nil {
			t.Fatal(err)
		}
	}
}

// approval reads request id as it stands.
func (r *rig) approval(t testing.TB, id int64) factoryd.ApprovalRequest {
	t.Helper()
	for _, status := range []string{"pending", "approved", "denied"} {
		rows, err := r.pg.ApprovalRequests(context.Background(), status)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range rows {
			if q.ID == id {
				return q
			}
		}
	}
	return factoryd.ApprovalRequest{}
}

// alerts replaces the alerts table with rows, each at its id, its raise
// and its resolve time.
func (r *rig) alerts(t testing.TB, rows ...factoryd.Alert) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.pg.DB().ExecContext(ctx, `TRUNCATE alerts`); err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		id, err := r.pg.InsertAlert(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pg.DB().ExecContext(ctx, `UPDATE alerts SET id = $2, raised_at = COALESCE($3, raised_at), resolved_at = COALESCE($4, resolved_at) WHERE id = $1`,
			id, a.ID, sql.NullTime{Time: a.RaisedAt, Valid: !a.RaisedAt.IsZero()}, a.ResolvedAt); err != nil {
			t.Fatal(err)
		}
	}
}

// cards writes bts through the store, oldest first: each task as filed,
// then the columns a filing leaves to the run (gate, admission, usage,
// model, hold, finish), its dependencies, and the ask of a card waiting on
// a human, which opens its case at the human (ask).
func (r *rig) cards(t testing.TB, bts ...factoryd.BoardTask) {
	t.Helper()
	ctx := context.Background()
	for _, bt := range bts {
		k := bt.Task
		if err := r.pg.CreateTask(ctx, k); err != nil {
			t.Fatalf("card %s: %v", k.ID, err)
		}
		u := k.Usage
		var hold struct {
			at                  *time.Time
			by, reason, release string
		}
		if h := k.Hold; h != nil {
			at := cmp.Or(h.At, time.Now())
			hold.at, hold.by, hold.reason, hold.release = &at, h.By, h.Reason, h.Release
		}
		if _, err := r.pg.DB().ExecContext(ctx, `UPDATE tasks SET gate = COALESCE(NULLIF($2, ''), gate), gate_since = COALESCE($3, gate_since),
			admitted_at = $4, finished_at = COALESCE($5, finished_at), model_alias = $6, resumed_at = $7,
			agent_time_ns = $8, attempts = $9, extra_time_ns = $10, retry_time_ns = $11, extra_attempts = $12, poster_attempts = $13,
			last_uncounted = $14, proof_lines = $15, plan_name = NULLIF($16, ''), merge_commit = NULLIF($17, ''), accent = NULLIF($18, ''),
			hold_at = $19, hold_by = $20, hold_reason = $21, hold_release = NULLIF($22, ''), agent_summary = $23
			WHERE id = $1`, k.ID, k.Gate, k.GateSince, k.AdmittedAt, k.FinishedAt, k.ModelAlias, k.ResumedAt,
			int64(u.AgentTime), u.Attempts, int64(u.ExtraTime), int64(u.RetryTime), u.ExtraAttempts, u.PosterAttempts,
			u.LastUncounted, u.ProofLines, k.PlanName, k.MergeCommit, k.Accent,
			hold.at, hold.by, hold.reason, hold.release, k.AgentSummary); err != nil {
			t.Fatalf("card %s: %v", k.ID, err)
		}
		if len(bt.Dependencies) > 0 {
			var on []string
			for _, d := range bt.Dependencies {
				on = append(on, d.TaskID)
			}
			if err := r.pg.AddTaskDeps(ctx, k.ID, on); err != nil {
				t.Fatalf("card %s: %v", k.ID, err)
			}
		}
		if k.Status == "waiting-human" && k.Track != policy.TrackPlan {
			r.ask(t, bt)
		}
	}
}

// ask opens the case of card bt waiting on a human as its stop opens it:
// a human card's question and an agent's are question_asked rows, any other
// stop a trip of the kind bt.AskKind names, other when none, with bt's
// escalation and choices. The case stands at the human.
func (r *rig) ask(t testing.TB, bt factoryd.BoardTask) int64 {
	t.Helper()
	ctx := context.Background()
	k := bt.Task
	var id int64
	switch {
	case k.Kind == "human" || strings.HasPrefix(bt.Escalation, factoryd.AgentAsks) || bt.Question != nil:
		q := factoryd.HumanQuestion{Ask: cmp.Or(strings.TrimPrefix(bt.Escalation, factoryd.AgentAsks), "What next?")}
		if bt.Question != nil {
			q = *bt.Question
		}
		if q.Choices == nil {
			for _, c := range bt.Choices {
				q.Choices = append(q.Choices, factoryd.QuestionChoice{Value: c, Label: c})
			}
		}
		detail := factoryd.HumanAsk{Q: q, Asker: "agent", Via: kernel.ViaChat}.Event(k).Detail
		if k.Kind != "human" {
			detail["case_kind"] = string(factoryd.CaseAgentEscalate)
			detail["reason"], detail["choices"] = bt.Escalation, bt.Choices
		}
		if bt.QuestionComment != 0 {
			detail["comment"] = bt.QuestionComment
		}
		if _, err := r.pg.Record(ctx, kernel.Event{Repository: k.Repository, TaskID: k.ID, IssueNumber: k.IssueNumber,
			Kind: kernel.EventQuestionAsked, Actor: "agent", Via: kernel.ViaChat, Detail: detail}); err != nil {
			t.Fatalf("card %s: %v", k.ID, err)
		}
		c, err := r.pg.NewestAskCase(ctx, k.ID)
		if err != nil {
			t.Fatal(err)
		}
		id = c.ID
	default:
		v, _, _ := r.ledger.CurrentPolicy(ctx)
		c, err := factoryd.TripCase(k, factoryd.CardFacts(k, v, ""), factoryd.TripInput{TaskID: k.ID, Reason: bt.Escalation, Choices: bt.Choices,
			Kind: cmp.Or(bt.AskKind, factoryd.CaseOther)}, func(s string) string { return s })
		if err != nil {
			t.Fatalf("card %s: %v", k.ID, err)
		}
		if c, _, err = r.pg.OpenCase(ctx, c); err != nil {
			t.Fatalf("card %s: %v", k.ID, err)
		}
		id = c.ID
	}
	if id == 0 {
		t.Fatalf("card %s: no case opened", k.ID)
	}
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// replaceCards empties the tasks and writes bts.
func (r *rig) replaceCards(t testing.TB, bts ...factoryd.BoardTask) {
	t.Helper()
	if _, err := r.pg.DB().Exec(`TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	r.cards(t, bts...)
}

// set writes tasks as cards, those waiting on a human stopped for reason.
func (r *rig) set(t testing.TB, reason string, tasks ...kernel.Task) {
	t.Helper()
	var bts []factoryd.BoardTask
	for _, k := range tasks {
		b := factoryd.BoardTask{Task: k}
		if k.Status == "waiting-human" {
			b.Escalation = reason
		}
		bts = append(bts, b)
	}
	r.replaceCards(t, bts...)
}

// task reads card id as it stands.
func (r *rig) task(t testing.TB, id string) kernel.Task {
	t.Helper()
	k, _, err := r.pg.Task(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// boardTask reads card id as the board reads it.
func (r *rig) boardTask(t testing.TB, id string) factoryd.BoardTask {
	t.Helper()
	bt, _, err := r.pg.BoardTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return bt
}
