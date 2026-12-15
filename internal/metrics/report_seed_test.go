package metrics_test

import (
	"cmp"
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The report window of most tests: Sep 28 to Oct 11 inclusive, so [Sep 28,
// Oct 12); the previous window is [Sep 14, Sep 28); the seven weekly buckets
// start Aug 24: b0 Aug 24, b3 Sep 14, b4 Sep 21, b5 Sep 28, b6 Oct 5.
var windowFrom, windowTo = utc(9, 28, 0, 0), utc(10, 11, 0, 0)

func utc(m, day, hour, min int) time.Time {
	return time.Date(2026, time.Month(m), day, hour, min, 0, 0, time.UTC)
}

// freshStore is a store with every table the report reads emptied.
func freshStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	return pgStore(t, `TRUNCATE events, alerts, ledger, audit, project_rolls, ci_runs, rolls, chat_messages, cases, tasks CASCADE`)
}

func exec(t *testing.T, s *factoryd.PGStore, q string, args ...any) {
	t.Helper()
	if _, err := s.DB().ExecContext(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func reportOf(t *testing.T, s *factoryd.PGStore, repo string) metrics.MetricsReport {
	t.Helper()
	r, err := s.ProjectMetrics(context.Background(), repo, windowFrom, windowTo)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// card is one task of a fixture; zero fields take the common default: a done
// agent card of the webhook, direct track.
type card struct {
	id, repo, kind, status string
	mergeCommit            string
	created, finished      time.Time
}

func put(t *testing.T, s *factoryd.PGStore, c card) {
	t.Helper()
	ctx := context.Background()
	kind, track := cmp.Or(c.kind, "agent"), policy.TrackDirect
	if kind == "chat" {
		track = ""
	}
	if err := s.InsertTask(ctx, kernel.Task{ID: c.id, Repository: c.repo, Kind: kind, Source: "webhook", Status: cmp.Or(c.status, "done"),
		Track: track, BudgetEUR: 1, CreatedAt: c.created, Objective: "work " + c.id}, ""); err != nil {
		t.Fatal(err)
	}
	if !c.finished.IsZero() {
		exec(t, s, `UPDATE tasks SET finished_at = $2 WHERE id = $1`, c.id, c.finished)
	}
	if c.mergeCommit != "" {
		if err := s.SetTaskMergeCommit(ctx, c.id, c.mergeCommit); err != nil {
			t.Fatal(err)
		}
	}
}

func merged(t *testing.T, s *factoryd.PGStore, repo, task string, at time.Time) {
	t.Helper()
	record(t, s, repo, task, kernel.EventPullRequestMerged, kernel.ViaFactoryd, at, map[string]any{})
}

func record(t *testing.T, s *factoryd.PGStore, repo, task, kind, via string, at time.Time, detail map[string]any) {
	t.Helper()
	if _, err := s.Record(context.Background(), kernel.Event{Repository: repo, TaskID: task, Kind: kind, Actor: "x", Via: via, At: at, Detail: detail}); err != nil {
		t.Fatal(err)
	}
}

// ledgerRow books eur on day, at noon UTC.
func ledgerRow(t *testing.T, s *factoryd.PGStore, task, day, kind, ref string, eur float64) {
	t.Helper()
	exec(t, s, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at) VALUES ($1, $2, $3, $4, $5, ($2::date + interval '12 hours') AT TIME ZONE 'UTC')`, task, day, kind, ref, eur)
}

func alertRow(t *testing.T, s *factoryd.PGStore, kind, task, fingerprint string, at time.Time) {
	t.Helper()
	exec(t, s, `INSERT INTO alerts (kind, source, task_id, fingerprint, raised_at) VALUES ($1, 'x', $2, $3, $4)`, kind, task, fingerprint, at)
}

func projectRoll(t *testing.T, s *factoryd.PGStore, repo, digest, commit string, ready time.Time) {
	t.Helper()
	if err := s.RecordProjectRoll(context.Background(), repo, "web", digest, commit, ready); err != nil {
		t.Fatal(err)
	}
}

func ciRun(t *testing.T, s *factoryd.PGStore, repo, commit string, pushed time.Time, ms int64) {
	t.Helper()
	if err := s.RecordCIRun(context.Background(), repo, commit, pushed, ms); err != nil {
		t.Fatal(err)
	}
}

// same compares got to want field by field, floats within 1e-9.
func same(t *testing.T, name string, got, want any) {
	t.Helper()
	if !nearValue(reflect.ValueOf(got), reflect.ValueOf(want)) {
		t.Errorf("%s = %+v\nwant %+v", name, got, want)
	}
}

func nearValue(a, b reflect.Value) bool {
	switch a.Kind() {
	case reflect.Float64:
		return math.Abs(a.Float()-b.Float()) < 1e-9
	case reflect.Struct:
		for i := range a.NumField() {
			if !nearValue(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Array, reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !nearValue(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	}
	return a.Equal(b)
}

const minute, hour = float64(time.Minute / time.Millisecond), float64(time.Hour / time.Millisecond)
