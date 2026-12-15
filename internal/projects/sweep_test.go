package projects_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestTheSweepLoopBooksAnExpiredHoldAtItsFullAmountUntilItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rig := newPolicyRig(t)
	if _, err := rig.store.DB().ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, track) VALUES ('t-held', 5, 0, 'running', 'sf/app', 'agent', 'webhook', 'direct')`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.store.DB().ExecContext(ctx, `INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES
		('t-held', 'model', 'review/big', 0.75, now() - interval '1 minute'), ('t-held', 'model', 'small', 0.5, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		factoryd.SweepLoop(ctx, rig.store, time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(time.Minute)
	for {
		var booked, left int
		if err := rig.store.DB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM ledger WHERE task_id = 't-held'), (SELECT count(*) FROM holds)`).Scan(&booked, &left); err != nil {
			t.Fatal(err)
		}
		if booked == 1 && left == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after a minute the sweep booked %d ledger rows and left %d holds, want 1 and 1", booked, left)
		}
		time.Sleep(time.Millisecond)
	}
	var spent float64
	if err := rig.store.DB().QueryRowContext(ctx, `SELECT spent_eur::float8 FROM tasks WHERE id = 't-held'`).Scan(&spent); err != nil || spent != 0.75 {
		t.Fatalf("spent after the sweep = %v (%v), want 0.75", spent, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("the sweep loop outlived its context")
	}
}
