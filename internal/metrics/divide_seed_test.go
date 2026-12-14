package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

const dReset = `TRUNCATE events, tasks, ledger, plan_revisions, releases CASCADE`

// dWindow is the report window: [Sep 28, Oct 12) with the equal window
// before it from Sep 14 and the spark's seven weekly buckets from Aug 24
// (bucket 3 opens Sep 14, bucket 4 Sep 21, bucket 5 Sep 28, bucket 6 Oct 5).
func dWindow() (from, to time.Time) {
	return time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)
}

// dEnd is the window's exclusive end, Oct 12.
func dEnd() time.Time {
	_, to := dWindow()
	return to.AddDate(0, 0, 1)
}

func dCard(t *testing.T, s *factoryd.PGStore, id, repo, source string, issue int64) {
	t.Helper()
	if source == "" {
		source = "api"
	}
	task := kernel.Task{ID: id, Status: "in-review", Objective: "the divide panels' fixture", Repository: repo,
		Kind: "agent", Source: source, Track: "direct", BudgetEUR: 5, IssueNumber: issue}
	if err := s.InsertTask(context.Background(), task, ""); err != nil {
		t.Fatal(err)
	}
}

// dRecord records e at at and answers its id: 0 for a row its identity already holds.
func dRecord(t *testing.T, s *factoryd.PGStore, e kernel.Event, at time.Time) int64 {
	t.Helper()
	e.At = at
	id, err := s.Record(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func dMerged(t *testing.T, s *factoryd.PGStore, task, repo string, at time.Time) {
	t.Helper()
	dRecord(t, s, kernel.Event{Repository: repo, TaskID: task, Kind: kernel.EventPullRequestMerged,
		Actor: factoryd.MergeUser, Via: kernel.ViaFactoryd, Detail: map[string]any{"pr": 9, "commit": "m"}}, at)
}

// dStarted records a session_started row through the fact: one row per card and session.
func dStarted(t *testing.T, s *factoryd.PGStore, session, task, repo string, attempt int, at time.Time) int64 {
	t.Helper()
	return dRecord(t, s, metrics.SessionStartFact{Task: task, Session: session, Model: "big", Attempt: attempt}.Event(task, repo, 9, at), at)
}

// dStartedRaw records a session_started row without an identity, as a retry or a
// reattachment left one: the same session again.
func dStartedRaw(t *testing.T, s *factoryd.PGStore, session, task, repo string, attempt int, at time.Time) {
	t.Helper()
	dRecord(t, s, kernel.Event{Repository: repo, TaskID: task, Kind: kernel.EventSessionStarted,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
		Detail: map[string]any{"session": session, "model": "big", "attempt": attempt}}, at)
}

func dEnded(t *testing.T, s *factoryd.PGStore, session string, outcome factoryd.SessionOutcome, task, repo string, attempt int, at time.Time) int64 {
	t.Helper()
	return dRecord(t, s, metrics.SessionEndFact{Session: session, Attempt: attempt, Outcome: string(outcome),
		Started: at.Add(-time.Hour)}.Event(task, repo, 9, at), at)
}

func dExec(t *testing.T, s *factoryd.PGStore, query string, args ...any) {
	t.Helper()
	if _, err := s.DB().ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func dMetrics(t *testing.T, s *factoryd.PGStore, repo string) metrics.MetricsReport {
	t.Helper()
	from, to := dWindow()
	r, err := s.ProjectMetrics(context.Background(), repo, from, to)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func dDay(n int) time.Time {
	from, _ := dWindow()
	return from.AddDate(0, 0, n)
}

func dBound(t *testing.T, s *factoryd.PGStore, card, repo, head, gate string, bound, ins, del int, at time.Time) int64 {
	t.Helper()
	return dRecord(t, s, metrics.GateHeadFact{Task: card, Head: head, Gate: gate, Decision: "auto",
		Bound: bound, Insertions: ins, Deletions: del}.Event(repo, 9), at)
}

// dRawGate records a gate_head row exactly as detail says; keyed false leaves it identity-less.
func dRawGate(t *testing.T, s *factoryd.PGStore, card, repo, head string, keyed bool, detail map[string]any, at time.Time) int64 {
	t.Helper()
	e := kernel.Event{Repository: repo, TaskID: card, Kind: kernel.EventGateHead,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: detail}
	if keyed {
		e.IdentityKey = metrics.IdentityKey(kernel.EventGateHead, card, head)
	}
	return dRecord(t, s, e, at)
}

// dRawReview records a model_review row exactly as detail says.
func dRawReview(t *testing.T, s *factoryd.PGStore, card, repo, commit, round string, keyed bool, detail map[string]any, at time.Time) int64 {
	t.Helper()
	e := kernel.Event{Repository: repo, TaskID: card, Kind: kernel.EventModelReview,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: detail}
	if keyed {
		e.IdentityKey = metrics.IdentityKey(kernel.EventModelReview, card, commit, round)
	}
	return dRecord(t, s, e, at)
}

func dReview(t *testing.T, s *factoryd.PGStore, card, repo, commit string, round int, verdict, note string, at time.Time) int64 {
	t.Helper()
	return dRecord(t, s, metrics.ReviewAttemptFact{PR: 9, Commit: commit, Round: round, Model: "big",
		Verdict: verdict, Note: note}.Event(card, repo, 9), at)
}
