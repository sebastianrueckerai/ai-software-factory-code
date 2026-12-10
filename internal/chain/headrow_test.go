package chain_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The head row holds the commit's newest verdict: an older run never
// unseats it, and the verdict it already carries leaves its time alone.
func TestTheHeadRowHoldsTheNewestVerdictAndKeepsItsTime(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	if _, _, ok, err := s.ChainHeadRow(ctx, codeRepo); err != nil || ok {
		t.Fatalf("ChainHeadRow of no row = %v, %v; want none", ok, err)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 100, "pending"))
	first := readRow(t, s, codeRepo, 0)
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 0, "pending"))
	if r := readRow(t, s, codeRepo, 0); !r.updated.Equal(first.updated) || r.index != 100 {
		t.Fatalf("row after the same verdict %+v; want it untouched since %v at number 100", r, first.updated)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a0", 9, 90, "success"))
	if sha, status, ok, err := s.ChainHeadRow(ctx, codeRepo); err != nil || !ok || sha != "a1" || status != "pending" {
		t.Fatalf("ChainHeadRow after an older run = %q %q %v %v; want a1 pending", sha, status, ok, err)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 0, "failure"))
	if r := readRow(t, s, codeRepo, 0); r.status != "failure" || r.index != 100 || r.updated.Before(first.updated) {
		t.Fatalf("row after the run's verdict %+v; want failure, number 100 kept", r)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a2", 11, 101, "success"))
	if sha, status, ok, err := s.ChainHeadRow(ctx, codeRepo); err != nil || !ok || sha != "a2" || status != "success" {
		t.Fatalf("ChainHeadRow after a new commit = %q %q %v %v; want a2 success", sha, status, ok, err)
	}
	if _, _, ok, _ := s.ChainHeadRow(ctx, webRepo); ok {
		t.Fatal("another repository reads a head row")
	}
}

// A stall marks only a pending head of its commit and moves no time: the
// row keeps the time its pending was first recorded. The same run's pending
// never unseats the stall; a newer run of the commit does.
func TestAStallKeepsThePendingsTimeAndOutlastsTheSamePending(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	if _, ok, err := s.ChainHeadSince(ctx, codeRepo, "a1"); err != nil || ok {
		t.Fatalf("ChainHeadSince of no row = %v, %v; want none", ok, err)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 0, "pending"))
	since, ok, err := s.ChainHeadSince(ctx, codeRepo, "a1")
	if err != nil || !ok {
		t.Fatalf("ChainHeadSince = %v, %v", ok, err)
	}
	if _, ok, _ := s.ChainHeadSince(ctx, codeRepo, "b2"); ok {
		t.Fatal("ChainHeadSince of another commit found the row")
	}

	must(t, s.RecordChainStall(ctx, codeRepo, "b2"))
	if r := readRow(t, s, codeRepo, 0); r.status != "pending" {
		t.Fatalf("a stall of another commit moved the head to %q", r.status)
	}
	must(t, s.RecordChainStall(ctx, codeRepo, "a1"))
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 10, 0, "pending"))
	if r := readRow(t, s, codeRepo, 0); r.status != "stalled" || !r.updated.Equal(since) {
		t.Fatalf("row after the stall and the same pending %+v; want stalled since %v", r, since)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 12, 0, "pending"))
	if r := readRow(t, s, codeRepo, 0); r.status != "pending" || r.run != 12 {
		t.Fatalf("row after the commit's newer run %+v; want run 12 pending", r)
	}

	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 12, 0, "success"))
	must(t, s.RecordChainStall(ctx, codeRepo, "a1"))
	if r := readRow(t, s, codeRepo, 0); r.status != "success" {
		t.Fatalf("a stall moved a concluded head to %q", r.status)
	}
}

// The stall ladder stays with its commit: a newer run of the commit keeps
// the re-run and the dismissal, a new commit clears both.
func TestTheStallLadderStaysWithItsCommit(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	ladder := func(sha string) factoryd.ChainLadder {
		t.Helper()
		l, err := s.ChainLadder(ctx, codeRepo, sha)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if l := ladder("a1"); l != (factoryd.ChainLadder{}) {
		t.Fatalf("ladder of no row %+v; want none", l)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 21, 0, "pending"))
	if l := ladder("a1"); !l.RerunAt.IsZero() || l.Dismissed {
		t.Fatalf("ladder of a fresh head %+v; want none", l)
	}
	must(t, s.MarkChainRerun(ctx, codeRepo, "b2"))
	if l := ladder("a1"); !l.RerunAt.IsZero() {
		t.Fatalf("a re-run of another commit stamped the head: %+v", l)
	}
	must(t, s.MarkChainRerun(ctx, codeRepo, "a1"))
	if l := ladder("a1"); l.RerunAt.IsZero() || time.Since(l.RerunAt) > time.Minute {
		t.Fatalf("ladder after the re-run %+v; want it stamped now", l)
	}
	must(t, s.DismissChainStall(ctx, codeRepo, "a1", "sebastian"))
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 22, 0, "pending"))
	if l := ladder("a1"); l.RerunAt.IsZero() || !l.Dismissed {
		t.Fatalf("ladder after the commit's newer run %+v; want both kept", l)
	}
	if l := ladder("b2"); l != (factoryd.ChainLadder{}) {
		t.Fatalf("ladder of a commit the head is not at %+v; want none", l)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "b2", 23, 0, "pending"))
	if l := ladder("b2"); !l.RerunAt.IsZero() || l.Dismissed {
		t.Fatalf("ladder of the new commit %+v; want it cleared", l)
	}
}

// A dismissal marks the head dismissed and resolves the repository's open
// stall alert as noise by the person who dismissed it; no other alert moves.
func TestADismissalResolvesTheOpenStallAlertAsNoise(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	must(t, s.RecordChainHead(ctx, codeRepo, "a1", 21, 0, "pending"))
	must(t, s.RecordChainStall(ctx, codeRepo, "a1"))
	for _, a := range []factoryd.Alert{
		{Kind: factoryd.AlertChainStalled, Source: codeRepo, Fingerprint: codeRepo},
		{Kind: factoryd.AlertChainRed, Source: codeRepo, Fingerprint: codeRepo},
		{Kind: factoryd.AlertChainStalled, Source: webRepo, Fingerprint: webRepo},
	} {
		if _, err := s.InsertAlert(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	must(t, s.DismissChainStall(ctx, codeRepo, "a1", "sebastian"))
	if r := readRow(t, s, codeRepo, 0); !r.dismissed || r.status != "stalled" {
		t.Fatalf("head after the dismissal %+v; want dismissed and still stalled", r)
	}
	alerts, err := s.Alerts(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range alerts {
		got[a.Kind+" "+a.Fingerprint] = a.Verdict + " " + a.ResolvedBy
	}
	want := map[string]string{
		factoryd.AlertChainStalled + " " + codeRepo: factoryd.VerdictNoise + " sebastian",
		factoryd.AlertChainRed + " " + codeRepo:     " ",
		factoryd.AlertChainStalled + " " + webRepo:  " ",
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("alert %s is %q; want %q (all %v)", k, got[k], v, got)
		}
	}
}

// A dismissal of a stall that no longer stands changes nothing and names
// why: the head moved on to another commit, or concluded green or red.
func TestADismissalOfAStallThatNoLongerStandsIsRefused(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t)
	if err := s.DismissChainStall(ctx, codeRepo, "a1", "sebastian"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("dismissal without a head row = %v; want no rows", err)
	}
	must(t, s.RecordChainHead(ctx, codeRepo, "b2c3d4e5f6a7", 23, 0, "pending"))
	if _, err := s.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertChainStalled, Source: codeRepo, Fingerprint: codeRepo}); err != nil {
		t.Fatal(err)
	}
	open := func() int {
		t.Helper()
		var n int
		must(t, s.DB().QueryRowContext(ctx, `SELECT count(*) FROM alerts WHERE verdict IS NULL`).Scan(&n))
		return n
	}

	err := s.DismissChainStall(ctx, codeRepo, "a1", "sebastian")
	var gone factoryd.ErrStallGone
	if !errors.As(err, &gone) || gone != (factoryd.ErrStallGone{Head: "b2c3d4e5f6a7"}) ||
		err.Error() != "the head moved on to b2c3d4e; this stall no longer stands" {
		t.Fatalf("dismissal of a commit the head left = %v; want the head moved on to b2c3d4e", err)
	}
	if r := readRow(t, s, codeRepo, 0); r.dismissed || open() != 1 {
		t.Fatalf("the refused dismissal moved the head %+v or the alert (%d open)", r, open())
	}

	for status, word := range map[string]string{"success": "green", "failure": "red"} {
		must(t, s.RecordChainHead(ctx, codeRepo, "b2c3d4e5f6a7", 23, 0, status))
		err := s.DismissChainStall(ctx, codeRepo, "b2c3d4e5f6a7", "sebastian")
		if !errors.As(err, &gone) || gone.Verdict != word ||
			err.Error() != "the head concluded "+word+"; this stall no longer stands" {
			t.Fatalf("dismissal of a head concluded %s = %v; want concluded %s", status, err, word)
		}
		if r := readRow(t, s, codeRepo, 0); r.dismissed || open() != 1 {
			t.Fatalf("the refused dismissal moved the head %+v or the alert (%d open)", r, open())
		}
	}
}
