package console

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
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
		time.Local = time.UTC
		rigShared, rigErr = factoryd.OpenStore(context.Background(), schematest.DSN(t, "console")+"&synchronous_commit=off")
		if rigErr == nil {
			_, rigErr = rigShared.DB().ExecContext(context.Background(), `CREATE OR REPLACE FUNCTION rig_chat_clock() RETURNS trigger AS $$
				BEGIN NEW.at := timestamptz '2026-10-11 09:30:00+00' + NEW.id * interval '1 second'; RETURN NEW; END $$ LANGUAGE plpgsql;
				DROP TRIGGER IF EXISTS rig_chat_clock ON chat_messages;
				CREATE TRIGGER rig_chat_clock BEFORE INSERT ON chat_messages FOR EACH ROW EXECUTE FUNCTION rig_chat_clock()`)
		}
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

// realChatClock stamps the chat rows the test stores by the real time; the
// rig stamps them by the fixed clock at, a second a row.
func (r *rig) realChatClock(t testing.TB) {
	t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), `ALTER TABLE chat_messages DISABLE TRIGGER rig_chat_clock`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := r.pg.DB().ExecContext(context.Background(), `ALTER TABLE chat_messages ENABLE TRIGGER rig_chat_clock`); err != nil {
			t.Error(err)
		}
	})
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
		if _, err := r.pg.Record(ctx, kernel.Event{Repository: q.Project, TaskID: q.TaskID, IssueNumber: card.IssueNumber, At: q.CreatedAt,
			Kind: kernel.EventApprovalRequested, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: row}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE facts->>'approval' = $1::bigint::text AND status = 'open'`, id); err != nil {
		t.Fatal(err)
	}
	if !q.CreatedAt.IsZero() {
		if _, err := db.ExecContext(ctx, `UPDATE cases SET opened_at = $2 WHERE facts->>'approval' = $1::bigint::text`, id, q.CreatedAt); err != nil {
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
	r.clear(t, false, "alerts")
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
	r.writeCards(t, bts...)
	for _, bt := range bts {
		if bt.Status == "waiting-human" && bt.Track != policy.TrackPlan {
			r.ask(t, bt)
		}
	}
}

// writeCards is cards without the asks.
func (r *rig) writeCards(t testing.TB, bts ...factoryd.BoardTask) {
	t.Helper()
	ctx := context.Background()
	bts = parentsFirst(r.withParents(t, bts))
	for _, bt := range bts {
		k := bt.Task
		if k.Kind == "agent" && k.Track == "" {
			k.Track = policy.TrackDirect
		}
		if k.ID == "t-m" {
			if _, err := r.pg.DB().ExecContext(ctx, `DELETE FROM tasks WHERE id = 't-m'`); err != nil {
				t.Fatalf("card t-m: %v", err)
			}
		}
		if err := r.pg.CreateTask(ctx, k); err != nil {
			t.Fatalf("card %s (%s %s parent %q): %v", k.ID, k.Source, k.Status, k.Parent, err)
		}
		u := k.Usage
		if k.HeldEUR > 0 {
			if _, err := r.pg.DB().ExecContext(ctx, `INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES ($1, 'model', 'small', $2, now() + interval '1 hour')`, k.ID, k.HeldEUR); err != nil {
				t.Fatalf("card %s: %v", k.ID, err)
			}
		}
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
			last_uncounted = $14, proof_lines = $15, plan_name = NULLIF($16, ''), merge_commit = $17, accent = NULLIF($18, ''),
			hold_at = $19, hold_by = $20, hold_reason = $21, hold_release = NULLIF($22, ''), agent_summary = $23
			WHERE id = $1`, k.ID, k.Gate, k.GateSince, k.AdmittedAt, k.FinishedAt, k.ModelAlias, k.ResumedAt,
			int64(u.AgentTime), u.Attempts, int64(u.ExtraTime), int64(u.RetryTime), u.ExtraAttempts, u.PosterAttempts,
			u.LastUncounted, u.ProofLines, k.PlanName, k.MergeCommit, k.Accent,
			hold.at, hold.by, hold.reason, hold.release, k.AgentSummary); err != nil {
			t.Fatalf("card %s: %v", k.ID, err)
		}
	}
	for _, bt := range bts {
		var on []string
		for _, d := range bt.Dependencies {
			on = append(on, d.TaskID)
		}
		if len(on) > 0 {
			if err := r.pg.AddTaskDeps(ctx, bt.ID, on); err != nil {
				t.Fatalf("card %s: %v", bt.ID, err)
			}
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
		if _, err := r.pg.Record(ctx, kernel.Event{Repository: k.Repository, TaskID: k.ID, IssueNumber: k.IssueNumber, At: bt.EscalatedAt,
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

// reviewedCard is the card of the rig's pending merge request, which a
// test's own t-m replaces.
func reviewedCard() factoryd.BoardTask {
	return factoryd.BoardTask{Task: kernel.Task{ID: "t-m", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 9}}
}

// replaceCards empties the tasks, their cases and their events, which the
// approval requests' rows outlive, and writes bts, the rig's t-m among them
// unless bts name one.
func (r *rig) replaceCards(t testing.TB, bts ...factoryd.BoardTask) {
	t.Helper()
	r.clear(t, false, "tasks")
	for _, stmt := range []string{
		`DELETE FROM cases WHERE NOT facts ? 'approval'`,
		`DELETE FROM events WHERE kind <> 'approval_requested'`,
	} {
		if _, err := r.pg.DB().Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	r.cards(t, withReviewed(bts)...)
}

// withReviewed is bts with the rig's t-m, unless bts hold a t-m or a card of
// its issue.
func withReviewed(bts []factoryd.BoardTask) []factoryd.BoardTask {
	m := reviewedCard()
	if slices.ContainsFunc(bts, func(b factoryd.BoardTask) bool {
		return b.ID == m.ID || b.Repository == m.Repository && b.IssueNumber == m.IssueNumber
	}) {
		return bts
	}
	return append([]factoryd.BoardTask{m}, bts...)
}

// parentsFirst orders bts so a card follows its parent, the rest as given.
func parentsFirst(bts []factoryd.BoardTask) []factoryd.BoardTask {
	var out []factoryd.BoardTask
	pending := slices.Clone(bts)
	for len(pending) > 0 {
		n := len(pending)
		for i := 0; i < len(pending); {
			p := pending[i].Parent
			if p == "" || !slices.ContainsFunc(pending, func(b factoryd.BoardTask) bool { return b.ID == p }) {
				out = append(out, pending[i])
				pending = slices.Delete(pending, i, i+1)
				continue
			}
			i++
		}
		if len(pending) == n {
			return append(out, pending...)
		}
	}
	return out
}

// rigWorkflows are the workflows of the rig: a signal is a call in fg.
type rigWorkflows struct {
	factoryd.Workflows
	fg *fakeForgejo
}

func (w rigWorkflows) Signal(_ context.Context, taskID, name string, sig factoryd.TaskSignal) error {
	w.fg.mu.Lock()
	defer w.fg.mu.Unlock()
	w.fg.calls = append(w.fg.calls, fmt.Sprintf("SIGNAL %s %s %d %d by %s", name, taskID, sig.Revision, sig.Index, sig.Author))
	return nil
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

// seat opens case c as its task's gates open one, at the human when atHuman,
// and answers the stored case.
func (r *rig) seat(t testing.TB, c factoryd.Case, atHuman bool) factoryd.Case {
	t.Helper()
	ctx := context.Background()
	if c.Repository == "" {
		card, _, err := r.pg.Task(ctx, c.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		c.Repository = card.Repository
	}
	c.ID, c.Status = 0, ""
	got, _, err := r.pg.OpenCase(ctx, c)
	if err != nil {
		t.Fatalf("case of %s: %v", c.TaskID, err)
	}
	if atHuman {
		if _, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, got.ID); err != nil {
			t.Fatal(err)
		}
		if got, err = r.pg.CaseByID(ctx, got.ID); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

// patch sets columns of card id by SQL: the states the store's methods reach
// only through a run.
func (r *rig) patch(t testing.TB, id, set string, args ...any) {
	t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), `UPDATE tasks SET `+set+` WHERE id = $1`, append([]any{id}, args...)...); err != nil {
		t.Fatalf("patch %s: %v", id, err)
	}
}

// ownCase is the live case of kind of card id.
func (r *rig) ownCase(t testing.TB, id string, kind factoryd.CaseKind) factoryd.Case {
	t.Helper()
	cs, err := r.pg.OpenCasesOf(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.Kind == kind {
			return c
		}
	}
	t.Fatalf("card %s holds no live %s case: %+v", id, kind, cs)
	return factoryd.Case{}
}

// hold puts card id on hold as its human's press does.
func (r *rig) hold(t testing.TB, id string, h kernel.CardHold) {
	t.Helper()
	held, err := r.pg.SetCardHold(context.Background(), id, kernel.CardHold{Reason: h.Reason, Release: h.Release, By: h.By, At: cmp.Or(h.At, time.Now())})
	if err != nil || !held {
		t.Fatalf("hold %s: held %v, %v", id, held, err)
	}
}

// plan files revision plan of card id and answers its number.
func (r *rig) plan(t testing.TB, id string, plan json.RawMessage, sha string) int {
	t.Helper()
	n, err := r.pg.AddPlanRevision(context.Background(), id, plan, sha)
	if err != nil {
		t.Fatalf("plan of %s: %v", id, err)
	}
	return n
}

// endCases ends every live case of card id as its answer does.
func (r *rig) endCases(t testing.TB, id string) {
	t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), `UPDATE cases SET status = 'resolved', resolved_at = now() WHERE task_id = $1 AND status IN ('open', 'at_human')`, id); err != nil {
		t.Fatal(err)
	}
}

// rewritePlan replaces the plan of revision n of card id.
func (r *rig) rewritePlan(t testing.TB, id string, n int, plan json.RawMessage) {
	t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), `UPDATE plan_revisions SET plan = $3 WHERE task_id = $1 AND revision = $2`, id, n, []byte(plan)); err != nil {
		t.Fatal(err)
	}
}

// questions files qs as the questions of revision n of plan id: the planner's
// first, then the confirmation, each as the plan's filing stores it.
func (r *rig) questions(t testing.TB, id string, n int, qs ...factoryd.PlanQuestion) {
	t.Helper()
	ctx := context.Background()
	var asked []factoryd.PlanQuestion
	for _, q := range qs {
		if q.Kind != factoryd.QuestionConfirmation {
			asked = append(asked, q)
		}
	}
	if len(asked) > 0 {
		if _, err := r.pg.PutPlanQuestions(ctx, id, n, asked); err != nil {
			t.Fatalf("questions of %s: %v", id, err)
		}
	}
	for _, q := range qs {
		if q.Kind == factoryd.QuestionConfirmation {
			if _, _, err := r.pg.PutPlanConfirmation(ctx, id, n, q); err != nil {
				t.Fatalf("confirmation of %s: %v", id, err)
			}
		}
	}
}

// drop deletes card id with the rows that hang on it.
func (r *rig) drop(t testing.TB, id string) {
	t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), `DELETE FROM tasks WHERE id = $1`, id); err != nil {
		t.Fatalf("drop %s: %v", id, err)
	}
}

// allCards are the stored cards of every project, as the board reads them.
func (r *rig) allCards(t testing.TB) []factoryd.BoardTask {
	t.Helper()
	rows, err := r.pg.DB().QueryContext(context.Background(), `SELECT id FROM tasks ORDER BY created_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	var out []factoryd.BoardTask
	for _, id := range ids {
		out = append(out, r.boardTask(t, id))
	}
	return out
}

// plansOf are the plans of every revision of card id, oldest first.
func (r *rig) plansOf(t testing.TB, id string) []json.RawMessage {
	t.Helper()
	rows, err := r.pg.DB().QueryContext(context.Background(), `SELECT plan FROM plan_revisions WHERE task_id = $1 ORDER BY revision`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

// withParents is bts with, for each parent a card names that neither bts
// nor the store holds, a long-finished card of that id: the store refuses a
// card whose parent it does not hold.
func (r *rig) withParents(t testing.TB, bts []factoryd.BoardTask) []factoryd.BoardTask {
	var stubs []factoryd.BoardTask
	for _, bt := range bts {
		p := bt.Parent
		if p == "" || slices.ContainsFunc(bts, func(b factoryd.BoardTask) bool { return b.ID == p }) ||
			slices.ContainsFunc(stubs, func(b factoryd.BoardTask) bool { return b.ID == p }) {
			continue
		}
		if _, ok, err := r.pg.Task(context.Background(), p); err != nil {
			t.Fatal(err)
		} else if ok {
			continue
		}
		long := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		stubs = append(stubs, factoryd.BoardTask{Task: kernel.Task{ID: p, Kind: "agent", Status: "done", Track: policy.TrackDirect,
			Repository: bt.Repository, IssueNumber: 900000 + int64(len(stubs)), Objective: "the parent of " + bt.ID, CreatedAt: long, FinishedAt: &long}})
	}
	return append(stubs, bts...)
}

// spend books eur to repository on day through a task of the repository:
// the chat's task for chat, else one task that no board lists.
func (r *rig) spend(t testing.TB, repository string, day time.Time, eur float64, chat bool) {
	t.Helper()
	ctx := context.Background()
	id := "spend-" + repository
	if chat {
		task, err := r.pg.EnsureChatTask(ctx, "spend-chat", repository, 100, day)
		if err != nil {
			t.Fatal(err)
		}
		id = task.ID
	} else if err := r.pg.InsertTask(ctx, kernel.Task{ID: id, Kind: "rig-spend", Status: "closed", Repository: repository}, `ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.DB().ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at) VALUES ($1, $2::date, $3, 'rig', $4, $2)`, id, day.UTC(), policy.KindModel, eur); err != nil {
		t.Fatal(err)
	}
}

// sql runs query on the rig's database: into dest when it is not nil, else
// as a statement.
func (r *rig) sql(t testing.TB, query string, dest any, args ...any) {
	t.Helper()
	var err error
	if dest == nil {
		_, err = r.pg.DB().ExecContext(context.Background(), query, args...)
	} else {
		err = r.pg.DB().QueryRowContext(context.Background(), query, args...).Scan(dest)
	}
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// clear empties tables and every table that refers to them by a foreign
// key, as TRUNCATE ... CASCADE does, by deletes in one transaction with the
// foreign keys switched off: far cheaper than a truncate's new files. With
// restart, their id sequences start at 1 again.
func (r *rig) clear(t testing.TB, restart bool, tables ...string) {
	t.Helper()
	r.sql(t, fmt.Sprintf(`DO $$ DECLARE rel regclass; seq text; BEGIN
		SET LOCAL session_replication_role = replica;
		FOR rel IN WITH RECURSIVE c(oid) AS (SELECT unnest('{%s}'::text[])::regclass UNION
			SELECT k.conrelid FROM pg_constraint k JOIN c ON k.confrelid = c.oid WHERE k.contype = 'f') SELECT oid FROM c LOOP
			EXECUTE format('DELETE FROM %%s', rel);
			IF %t THEN
				FOR seq IN SELECT pg_get_serial_sequence(rel::text, a.attname) FROM pg_attribute a WHERE a.attrelid = rel AND a.attnum > 0 AND NOT a.attisdropped LOOP
					IF seq IS NOT NULL THEN EXECUTE format('ALTER SEQUENCE %%s RESTART', seq); END IF;
				END LOOP;
			END IF;
		END LOOP; END $$`, strings.Join(tables, ","), restart), nil)
}
