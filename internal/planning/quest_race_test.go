package planning_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A batch never overwrites an answer that lands while it runs: its write waits on the
// row, and once the other human's answer commits it stores nothing and answers as answered.
func TestABatchNeverOverwritesAnAnswerThatLandsWhileItRuns(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questAsking(w)
	db := w.pg.DB()
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback() // #nosec G104 -- a no-op after Commit
	if _, err := lock.ExecContext(ctx, `SELECT 1 FROM plan_questions WHERE task_id = 't-plan' AND idx = 1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- factoryd.AnswerPlanQuestions(ctx, w.pg, &questSignals{}, "t-plan", 1, []factoryd.PlanAnswer{{Idx: 1, Text: "5 minutes"}}, "bob")
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()
			AND wait_event_type = 'Lock' AND query LIKE 'UPDATE plan_questions%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the batch never reached its write")
		}
	}
	if _, err := lock.ExecContext(ctx, `UPDATE plan_questions SET answer = '60 seconds', answered_by = 'alice', answered_at = now() WHERE task_id = 't-plan' AND idx = 1`); err != nil {
		t.Fatal(err)
	}
	if err := lock.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, factoryd.ErrAnswered) {
		t.Fatalf("the batch behind alice's answer: %v, want ErrAnswered", err)
	}
	qs, err := w.pg.PlanQuestions(ctx, "t-plan", 1)
	if err != nil || qs[0].Answer != "60 seconds" || qs[0].AnsweredBy != "alice" {
		t.Fatalf("the stored answer %q by %q (%v), want alice's 60 seconds", qs[0].Answer, qs[0].AnsweredBy, err)
	}
}
