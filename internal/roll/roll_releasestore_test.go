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

func TestHoldReasonNamesThePlans(t *testing.T) {
	plan := func(issue int64) factoryd.Group { return factoryd.Group{Issue: issue} }
	for _, c := range []struct {
		groups []factoryd.Group
		want   string
	}{
		{[]factoryd.Group{plan(12)}, "plan #12 is open on main"},
		{[]factoryd.Group{{Issue: 12, Name: "members page"}}, "plan “members page” (#12) is open on main"},
		{[]factoryd.Group{plan(12), plan(15)}, "plans #12 and #15 are open on main"},
		{[]factoryd.Group{plan(12), plan(15), plan(18)}, "plans #12, #15 and #18 are open on main"},
	} {
		if got := factoryd.HoldReason(c.groups); got != c.want {
			t.Errorf("HoldReason(%d groups) = %q, want %q", len(c.groups), got, c.want)
		}
	}
}

// A group counts every child but a closed one as its total, and a done or
// merged one as merged.
func TestAGroupCountsItsMergedCards(t *testing.T) {
	g := factoryd.Group{Children: map[string]int{"merged": 2, "done": 1, "queued": 2, "closed": 1}}
	if merged, total := g.Merged(); merged != 3 || total != 5 {
		t.Errorf("Merged() = (%d, %d), want (3, 5)", merged, total)
	}
}

func rkUTC(r factoryd.Release) factoryd.Release {
	r.AsksAt, r.HeldSince, r.AskedAt = r.AsksAt.UTC(), r.HeldSince.UTC(), r.AskedAt.UTC()
	return r
}

func rkDay(h, m int) time.Time { return time.Date(2026, 11, 8, h, m, 0, 0, time.UTC) }

// The release row goes through its writers: the asks of /release, the clock,
// the ask's time, Deploy now and its clearing, the hold's end and the told
// commit's clearing. A pass that read the row before a Deploy now never
// undoes the press.
func TestTheReleaseRowGoesThroughItsWriters(t *testing.T) {
	ctx := context.Background()
	s := newRkRig(t).s
	at := rkDay
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, want factoryd.Release) {
		t.Helper()
		got, err := s.Release(ctx, want.Repository)
		must(err)
		if got = rkUTC(got); !rkSame(got, want) {
			t.Errorf("%s: Release = %+v, want %+v", step, got, want)
		}
	}
	hold := func(repository string, since, asked, was, wasHeld time.Time, landed bool) {
		t.Helper()
		if got, err := s.PutReleaseHold(ctx, repository, since, asked, was, wasHeld); err != nil || got != landed {
			t.Errorf("PutReleaseHold(%s, %s, %s, %s, %s) = %v, %v; want %v", repository,
				since.Format("15:04"), asked.Format("15:04"), was.Format("15:04"), wasHeld.Format("15:04"), got, err, landed)
		}
	}

	check("no row", factoryd.Release{Repository: "sf/a"})
	must(s.RecordReleaseAsk(ctx, "sf/b", "b1", false, at(8, 0)))
	must(s.RecordReleaseAsk(ctx, "sf/a", "c1", true, at(9, 0)))
	must(s.RecordReleaseAsk(ctx, "sf/a", "c2", true, at(9, 5)))
	must(s.RecordReleaseAsk(ctx, "sf/a", "c3", false, at(9, 10)))
	want := factoryd.Release{Repository: "sf/a", AsksAt: at(9, 10), ToldHeld: "c2"}
	check("three asks", want)

	hold("sf/a", at(10, 0), time.Time{}, time.Time{}, time.Time{}, true)
	want.HeldSince = at(10, 0)
	check("the clock starts", want)
	hold("sf/a", at(10, 0), at(10, 20), time.Time{}, at(10, 0), true)
	want.AskedAt = at(10, 20)
	check("the ask", want)

	must(s.SetDeployNow(ctx, "sf/a", "c9", at(10, 30), kernel.Event{}))
	want.DeployNow, want.HeldSince, want.AskedAt = "c9", at(10, 30), time.Time{}
	check("Deploy now", want)
	hold("sf/a", at(10, 0), at(10, 35), at(10, 20), at(10, 0), false)
	check("a pass that read the row before the press", want)
	hold("sf/a", at(10, 0), at(10, 35), time.Time{}, at(10, 0), false)
	check("a first ask whose read of the clock is older than the press", want)
	hold("sf/a", at(10, 30), at(10, 40), time.Time{}, at(10, 30), true)
	want.AskedAt = at(10, 40)
	check("an ask after the press", want)
	hold("sf/a", at(10, 30), at(10, 45), time.Time{}, at(10, 30), false)
	check("a stale read once more", want)

	must(s.ClearDeployNow(ctx, "sf/a", "c8"))
	check("ClearDeployNow of another commit", want)
	must(s.ClearDeployNow(ctx, "sf/a", "c9"))
	want.DeployNow = ""
	check("ClearDeployNow", want)
	must(s.ClearDeployNow(ctx, "sf/none", "c9"))

	must(s.SetDeployNow(ctx, "sf/a", "c9", at(11, 0), kernel.Event{}))
	must(s.EndReleaseHold(ctx, "sf/a", kernel.Event{}))
	want.HeldSince, want.AskedAt = time.Time{}, time.Time{}
	check("the release", want)

	must(s.ClearToldHeld(ctx, "sf/a", "c1"))
	check("ClearToldHeld of another commit", want)
	must(s.ClearToldHeld(ctx, "sf/a", "c2"))
	want.ToldHeld = ""
	check("ClearToldHeld", want)

	hold("sf/c", at(10, 0), at(10, 20), at(9, 0), at(9, 0), true)
	newHold := factoryd.Release{Repository: "sf/c", HeldSince: at(10, 0), AskedAt: at(10, 20)}
	check("PutReleaseHold on no row", newHold)
	must(s.SetDeployNow(ctx, "sf/d", "d9", at(11, 0), kernel.Event{}))
	newDeploy := factoryd.Release{Repository: "sf/d", HeldSince: at(11, 0), DeployNow: "d9"}
	check("SetDeployNow on no row", newDeploy)

	rows, err := s.Releases(ctx)
	must(err)
	all := []factoryd.Release{want, {Repository: "sf/b", AsksAt: at(8, 0)}, newHold, newDeploy}
	if len(rows) != len(all) {
		t.Fatalf("Releases = %+v, want %+v", rows, all)
	}
	for i := range rows {
		if !rkSame(rkUTC(rows[i]), all[i]) {
			t.Errorf("Releases[%d] = %+v, want %+v", i, rows[i], all[i])
		}
	}

	for _, n := range []int64{1, 0} {
		if got, err := s.DeleteProjectRelease(ctx, "sf/b"); err != nil || got != n {
			t.Fatalf("DeleteProjectRelease(sf/b) = %d, %v; want %d", got, err, n)
		}
	}
	rows, err = s.Releases(ctx)
	must(err)
	var names []string
	for _, r := range rows {
		names = append(names, r.Repository)
	}
	if len(names) != 3 || names[0] != "sf/a" || names[1] != "sf/c" || names[2] != "sf/d" {
		t.Errorf("Releases after the removal = %v, want sf/a, sf/c, sf/d", names)
	}
}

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
		if err := s.DB().QueryRowContext(ctx, `SELECT count(*) FROM events WHERE repository = 'sf/tx' AND kind = $1`, factoryd.EventProductionReleased).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	fact := func(repository string, since, at time.Time, how string) kernel.Event {
		return kernel.Event{At: at, Repository: repository, Kind: factoryd.EventProductionReleased, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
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
		{"f1", "sf/a", factoryd.SourceAlert, "done", "a1", at(10, 30), at(11, 30)},
		{"f2", "sf/a", factoryd.SourceMainFix, "done", "a2", at(11, 0), at(11, 5)},
		{"f3", "sf/a", factoryd.SourceChainRepair, "done", "a3", at(9, 0), at(10, 10)},
		{"f4", "sf/a", factoryd.SourceRevert, "done", "a4", at(10, 45), at(10, 46)},
		{"f5", "sf/a", "webhook", "done", "a5", at(10, 40), at(10, 41)},
		{"f6", "sf/b", factoryd.SourceAlert, "done", "b6", at(10, 50), at(10, 51)},
		{"f7", "sf/a", factoryd.SourceChainRepair, "done", "a7", time.Time{}, at(10, 50)},
		{"f8", "sf/a", factoryd.SourceAlert, "failed", "", time.Time{}, at(10, 55)},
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
				Kind: factoryd.EventPullRequestMerged, Actor: factoryd.MergeUser, Via: "factoryd"}); err != nil {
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
