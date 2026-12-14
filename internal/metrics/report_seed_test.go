package metrics_test

import (
	"context"
	"math"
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
	s := pgStore(t, `TRUNCATE events, alerts, ledger, audit, project_rolls, ci_runs, rolls, chat_messages, tasks CASCADE`)
	return s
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
	id, repo, kind, source, status string
	fingerprint, sha, mergeCommit  string
	created, finished, reverted    time.Time
	files, insertions, deletions   int
}

func put(t *testing.T, s *factoryd.PGStore, c card) {
	t.Helper()
	ctx := context.Background()
	if c.kind == "" {
		c.kind = "agent"
	}
	if c.source == "" {
		c.source = "webhook"
	}
	if c.status == "" {
		c.status = "done"
	}
	track := policy.TrackDirect
	if c.kind == "chat" {
		track = ""
	}
	if err := s.InsertTask(ctx, kernel.Task{ID: c.id, Repository: c.repo, Kind: c.kind, Source: c.source, Status: c.status,
		Track: track, BudgetEUR: 1, AlertFingerprint: c.fingerprint, SHA: c.sha, CreatedAt: c.created, Objective: "work " + c.id}, ""); err != nil {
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
	if !c.reverted.IsZero() {
		if _, err := s.MarkReverted(ctx, c.id, c.reverted); err != nil {
			t.Fatal(err)
		}
	}
	if c.files > 0 {
		if err := s.SetDiffSize(ctx, c.id, c.files, c.insertions, c.deletions); err != nil {
			t.Fatal(err)
		}
	}
}

// event records a factoryd or human event of the repository at at.
func event(t *testing.T, s *factoryd.PGStore, repo, task, kind, via string, at time.Time, detail map[string]any) {
	t.Helper()
	if detail == nil {
		detail = map[string]any{}
	}
	if _, err := s.Record(context.Background(), kernel.Event{Repository: repo, TaskID: task, Kind: kind, Actor: "x", Via: via, At: at, Detail: detail}); err != nil {
		t.Fatal(err)
	}
}

func merged(t *testing.T, s *factoryd.PGStore, repo, task string, at time.Time) {
	t.Helper()
	event(t, s, repo, task, kernel.EventPullRequestMerged, kernel.ViaFactoryd, at, nil)
}

func status(t *testing.T, s *factoryd.PGStore, repo, task string, at time.Time, to string) {
	t.Helper()
	event(t, s, repo, task, kernel.EventTaskStatus, kernel.ViaFactoryd, at, map[string]any{"status": to})
}

func ledgerRow(t *testing.T, s *factoryd.PGStore, task, day, kind, ref string, eur float64) {
	t.Helper()
	exec(t, s, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ($1, $2, $3, $4, $5)`, task, day, kind, ref, eur)
}

func auditRow(t *testing.T, s *factoryd.PGStore, task string, at time.Time, alias, deployment string, prompt, output int, eur float64) {
	t.Helper()
	exec(t, s, `INSERT INTO audit (ts, task_id, decision, reason, model_alias, deployment, prompt_tokens, output_tokens, call_cost_eur) VALUES ($1, $2, 'call', '', $3, $4, $5, $6, $7)`,
		at, task, alias, deployment, prompt, output, eur)
}

func alertRow(t *testing.T, s *factoryd.PGStore, kind, task string, at time.Time, fingerprint string) {
	t.Helper()
	exec(t, s, `INSERT INTO alerts (kind, source, task_id, raised_at, fingerprint) VALUES ($1, 'x', $2, $3, $4)`, kind, task, at, fingerprint)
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

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// wantFigure compares a figure to want, floats within 1e-9.
func wantFigure(t *testing.T, name string, got, want metrics.Figure) {
	t.Helper()
	ok := got.Has == want.Has && got.PrevHas == want.PrevHas && near(got.Value, want.Value) && near(got.Prev, want.Prev)
	for i := range got.Weeks {
		ok = ok && near(got.Weeks[i], want.Weeks[i])
	}
	if !ok {
		t.Fatalf("%s = %+v, want %+v", name, got, want)
	}
}

func wantShares(t *testing.T, name string, got, want []metrics.MixShare) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %+v, want %+v", name, got, want)
	}
	for i, w := range want {
		if got[i].Alias != w.Alias || !near(got[i].Share, w.Share) {
			t.Fatalf("%s[%d] = %+v, want %+v", name, i, got[i], w)
		}
	}
}

const (
	hour   = float64(time.Hour / time.Millisecond)
	minute = float64(time.Minute / time.Millisecond)
)
