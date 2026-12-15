package roll_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func rkDay(h, m int) time.Time { return time.Date(2026, 11, 8, h, m, 0, 0, time.UTC) }

// A release whose fact the store refuses rolls back, the hold standing; with
// its fact both land, the fact once however often the release is written.
// Of two writers on one hold, the first restart wins and the other is told
// the hold moved.
func TestAReleaseAndItsFactLandTogether(t *testing.T) {
	ctx := context.Background()
	r := newRkRig(t)
	s := r.s
	facts := func() (n int) {
		t.Helper()
		if err := s.DB().QueryRowContext(ctx, `SELECT count(*) FROM events WHERE repository = 'sf/tx' AND kind = $1`, kernel.EventProductionReleased).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	fact := func(repository string, since, at time.Time, how string) kernel.Event {
		return kernel.Event{At: at, Repository: repository, Kind: kernel.EventProductionReleased, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
			Detail:      map[string]any{"how": how, "held_since": since.Format(time.RFC3339), "hours": at.Sub(since).Hours()},
			IdentityKey: "production_released sf/tx " + since.Format(time.RFC3339)}
	}
	held := time.Date(2026, 10, 29, 11, 0, 0, 0, time.UTC)
	end := func(repository string) error {
		return s.EndReleaseHold(ctx, "sf/tx", fact(repository, held, held.Add(time.Hour), "closed"))
	}
	if err := s.SetDeployNow(ctx, "sf/tx", "t9", held, kernel.Event{}); err != nil {
		t.Fatal(err)
	}
	if err := end(""); err == nil {
		t.Fatal("EndReleaseHold with a refused fact = nil, want its error")
	}
	if got, err := s.Release(ctx, "sf/tx"); err != nil || !got.HeldSince.Equal(held) || got.DeployNow != "t9" {
		t.Fatalf("Release after the refused fact = %+v, %v; want the hold standing since %v", got, err, held)
	}
	for range 2 {
		if err := end("sf/tx"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Release(ctx, "sf/tx"); err != nil || !got.HeldSince.IsZero() || got.DeployNow != "" {
		t.Fatalf("Release after the release = %+v, %v; want no hold", got, err)
	}
	if n := facts(); n != 1 {
		t.Fatalf("production_released rows of sf/tx = %d; want the one fact", n)
	}

	// a new hold since 13:00, read by two presses and a pass: the first
	// press restarts it at 14:00 with its fact, the second press and the
	// pass refuse, the restart and its fact standing
	next := held.Add(2 * time.Hour)
	press := func(at time.Time) error {
		return s.SetDeployNow(ctx, "sf/tx", "t9", at, fact("sf/tx", next, at, "deploy_now"))
	}
	if err := s.SetDeployNow(ctx, "sf/tx", "t9", next, kernel.Event{}); err != nil {
		t.Fatal(err)
	}
	if err := press(next.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := press(next.Add(70 * time.Minute)); !errors.Is(err, factoryd.ErrHoldMoved) {
		t.Fatalf("a second press on the hold the first restarted = %v, want ErrHoldMoved", err)
	}
	stale := fact("sf/tx", next, next.Add(80*time.Minute), "closed")
	if err := s.EndReleaseHold(ctx, "sf/tx", stale); !errors.Is(err, factoryd.ErrHoldMoved) {
		t.Fatalf("a stale end of the restarted hold = %v, want ErrHoldMoved", err)
	}
	if got, err := s.Release(ctx, "sf/tx"); err != nil || !got.HeldSince.Equal(next.Add(time.Hour)) || got.DeployNow != "t9" {
		t.Fatalf("Release after the stale writes = %+v, %v; want the restart at %v", got, err, next.Add(time.Hour))
	}
	if n := facts(); n != 2 {
		t.Fatalf("production_released rows of sf/tx = %d after the stale writes; want the two holds' ends", n)
	}
}

// The fixes of sf/a merged after 10:00 are the alert (its merge event at
// 10:30), the chain-repair merged with no event (its finish at 10:50 stands
// in) and the mainfix (11:00), in that order. The alert and the mainfix
// finished after their merges, in the other order; the first chain-repair
// merged at 09:00 and finished after 10:00. The revert, the webhook card and
// sf/b's alert are no fixes of sf/a, and the failed alert never merged.
func TestTheFixesMergedSinceAreThoseOfTheRepository(t *testing.T) {
	ctx := context.Background()
	s := newRkRig(t).s
	at := rkDay
	for i, c := range []struct {
		id, repository, source, status, commit string
		merged, finished                       time.Time
	}{
		{"f1", "sf/a", kernel.SourceAlert, "done", "a1", at(10, 30), at(11, 30)},
		{"f2", "sf/a", kernel.SourceMainFix, "done", "a2", at(11, 0), at(11, 5)},
		{"f3", "sf/a", kernel.SourceChainRepair, "done", "a3", at(9, 0), at(10, 10)},
		{"f4", "sf/a", kernel.SourceRevert, "done", "a4", at(10, 45), at(10, 46)},
		{"f5", "sf/a", "webhook", "done", "a5", at(10, 40), at(10, 41)},
		{"f6", "sf/b", kernel.SourceAlert, "done", "b6", at(10, 50), at(10, 51)},
		{"f7", "sf/a", kernel.SourceChainRepair, "done", "a7", time.Time{}, at(10, 50)},
		{"f8", "sf/a", kernel.SourceAlert, "failed", "", time.Time{}, at(10, 55)},
	} {
		issue := int64(31 + i)
		if err := s.CreateTask(ctx, kernel.Task{ID: c.id, BudgetEUR: 1, Status: c.status, Repository: c.repository, Source: c.source,
			Track: policy.TrackDirect, IssueNumber: issue, CreatedAt: c.finished}); err != nil {
			t.Fatal(err)
		}
		if c.commit != "" {
			if err := s.SetTaskMergeCommit(ctx, c.id, c.commit); err != nil {
				t.Fatal(err)
			}
		}
		if !c.merged.IsZero() {
			if _, err := s.Record(ctx, kernel.Event{At: c.merged, Repository: c.repository, TaskID: c.id, IssueNumber: issue,
				Kind: kernel.EventPullRequestMerged, Actor: factoryd.MergeUser, Via: "factoryd"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	fixes, err := s.FixesMergedSince(ctx, "sf/a", at(10, 0))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range fixes {
		ids = append(ids, f.ID)
	}
	if len(ids) != 3 || ids[0] != "f1" || ids[1] != "f7" || ids[2] != "f2" {
		t.Errorf("FixesMergedSince = %v, want f1, f7, f2", ids)
	}
}
