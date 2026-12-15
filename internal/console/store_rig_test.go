package console

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var rigStores sync.Map // test name to *factoryd.PGStore

// rigStore is the package's one Postgres database, emptied for the test:
// every table that holds a row is truncated, but the migrations' own and
// the cursors they seed, and every sequence they own that moved starts
// again at 1. A test that asks again, or a subtest of a test that asked,
// gets the same store as it stands.
func rigStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	for name := t.Name(); ; {
		if s, ok := rigStores.Load(name); ok {
			return s.(*factoryd.PGStore)
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			break
		}
		name = name[:i]
	}
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "console"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		rigStores.Delete(t.Name())
		s.Close()
	})
	if _, err := s.DB().ExecContext(context.Background(), `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public'
			AND tablename NOT IN ('schema_migrations', 'backfills', 'freeze_cursor', 'routine_merge_cursor') LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I CASCADE', r.tablename); END IF;
		END LOOP;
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
	rigStores.Store(t.Name(), s)
	return s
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
