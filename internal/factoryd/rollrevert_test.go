package factoryd

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// watchRoll runs WatchRoll as an activity from the clock's now for the
// settling time.
func (m *moveRun) watchRoll(t *testing.T) RollWatched {
	t.Helper()
	m.r.cfg.FactoryNamespace = "factory"
	val, err := execActivity(t, m.r, ActivityWatchRoll, "t-roll", m.clock.Now(), rolloutSettle)
	if err != nil {
		t.Fatal(err)
	}
	var w RollWatched
	if err := val.Get(&w); err != nil {
		t.Fatal(err)
	}
	return w
}

// A roll that holds passes its whole watch time: the clock ends at the
// window's end, 10 minutes after the start, and nothing is found.
func TestWatchRollPassesAHealthyRoll(t *testing.T) {
	m := newMoveRun(t)
	from := m.clock.Now()
	if w := m.watchRoll(t); w.Why != "" {
		t.Fatalf("watch found %q in a healthy roll", w.Why)
	}
	if got := m.clock.Now(); !got.Equal(from.Add(10 * time.Minute)) {
		t.Fatalf("the watch ended at %s, want %s: the whole window", got, from.Add(10*time.Minute))
	}
}

// A smoke check that fails twice in a row is found at the second read, 15
// seconds after the first.
func TestWatchRollFindsAGatewayThatDoesNotAnswer(t *testing.T) {
	m := newMoveRun(t)
	m.gateway = http.StatusServiceUnavailable
	from := m.clock.Now()
	w := m.watchRoll(t)
	if w.Why != "the gateway answers its health path with 503" {
		t.Fatalf("watch found %q", w.Why)
	}
	if got := m.clock.Now(); !got.Equal(from.Add(rollPoll)) {
		t.Fatalf("the watch ended at %s, want %s: the second read", got, from.Add(rollPoll))
	}
}

// A dependency the probes name is as much a failure as the gateway.
func TestWatchRollFindsADependencyThatDoesNotAnswer(t *testing.T) {
	m := newMoveRun(t)
	m.probe = []string{"postgres: down"}
	if w := m.watchRoll(t); w.Why != "a dependency does not answer: postgres: down" {
		t.Fatalf("watch found %q", w.Why)
	}
}

// One failed read is no strike out: the pods of a roll restart, and the next
// read answers.
func TestWatchRollForgivesOneFailedRead(t *testing.T) {
	m := newMoveRun(t)
	m.r.supervisor.HTTP = &http.Client{Transport: &failFirst{}}
	if w := m.watchRoll(t); w.Why != "" {
		t.Fatalf("watch found %q after one failed read", w.Why)
	}
}

// failFirst fails the first request and passes the rest on.
type failFirst struct{ done bool }

func (f *failFirst) RoundTrip(req *http.Request) (*http.Response, error) {
	if !f.done {
		f.done = true
		return nil, context.DeadlineExceeded
	}
	return http.DefaultTransport.RoundTrip(req)
}

// An alert of the factory's namespace that began after the rollout is the
// watch's finding; one that began before it is not.
func TestWatchRollFindsAnAlertAfterTheRollout(t *testing.T) {
	m := newMoveRun(t)
	at := func(d time.Duration) string { return m.clock.Now().Add(d).UTC().Format(time.RFC3339) }
	m.alerts.rows = []Alert{{Kind: AlertSigNoz, Source: "5xx rate above 5 %", Detail: map[string]any{"namespace": "factory", "starts_at": at(-time.Minute), "summary": "5xx at 3 %"}}}
	if w := m.watchRoll(t); w.Why != "" {
		t.Fatalf("watch found %q in an alert that began before the rollout", w.Why)
	}
	m.alerts.rows = []Alert{{Kind: AlertSigNoz, Source: "5xx rate above 5 %", Detail: map[string]any{"namespace": "factory", "starts_at": at(5 * time.Minute), "summary": "5xx at 7 %"}}}
	want := "the alert “5xx rate above 5 %” of namespace factory fired after the rollout: 5xx at 7 %"
	if w := m.watchRoll(t); w.Why != want {
		t.Fatalf("watch found %q, want %q", w.Why, want)
	}
}

// rollPull is a roll's merged pull request, #n, its merge commit rollmerge.
func (m *moveRun) rollPull(merged bool) int64 {
	n := m.forge.attempt("factory/t-roll", "closed", merged, nil)
	m.forge.pulls[n].MergeSHA = "rollmerge"
	m.store.tasks["t-roll"] = Task{ID: "t-roll", Repository: "sf/" + infraName, Kind: "agent", Source: SourceRoll, Status: "running", PRNumber: n}
	return n
}

// The revert of a roll's merge goes to a pull request of the bot, and the
// bot merges it once its head is checked: the pull request is named, and
// nothing stands in its way.
func TestRevertRollMergesTheRevert(t *testing.T) {
	calls := stubRevert(t, "")
	m := newMoveRun(t)
	n := m.rollPull(true)
	head := m.forge.nextHead()
	next := int64(40 + len(m.forge.pulls))
	m.forge.statuses[head] = []CommitStatus{{State: "success", Context: checkContext}}
	got, err := m.r.RevertRoll(context.Background(), "t-roll", n, "the rollout is not confirmed")
	if err != nil {
		t.Fatal(err)
	}
	if got != (RollReverted{PR: next}) {
		t.Fatalf("reverted = %+v, want pull request #%d with nothing in the way", got, next)
	}
	branch := "factory/roll-revert-" + ShortSHA("rollmerge")
	if want := []string{"sf/" + infraName + " rollmerge " + branch + " salvage="}; !slices.Equal(*calls, want) {
		t.Fatalf("reverts = %q, want %q", *calls, want)
	}
	if want := branch + " " + head; !slices.Contains(m.forge.merges, want) {
		t.Fatalf("merges = %q, want %q", m.forge.merges, want)
	}
	// main asks for one approval and a bot merge carries none, so the
	// factory's gate approves its own revert before the bot merges it
	if want := fmt.Sprint(next) + " " + head; !slices.Contains(m.forge.approvals, want) {
		t.Fatalf("approvals = %q, want %q", m.forge.approvals, want)
	}
	if body := m.forge.bodies[next]; !strings.Contains(body, "did not hold: the rollout is not confirmed") {
		t.Fatalf("body = %q, want the failure named", body)
	}
}

// A revert that conflicts with main names the conflicting commit, and no
// pull request is opened.
func TestRevertRollNamesAConflict(t *testing.T) {
	stubRevert(t, "abc1234def")
	m := newMoveRun(t)
	n := m.rollPull(true)
	before := len(m.forge.pulls)
	got, err := m.r.RevertRoll(context.Background(), "t-roll", n, "x")
	if err != nil {
		t.Fatal(err)
	}
	if want := "the revert of abc1234 conflicts with main, which moved on since the merge"; got.PR != 0 || got.Why != want {
		t.Fatalf("reverted = %+v, want why %q", got, want)
	}
	if len(m.forge.pulls) != before {
		t.Fatalf("a pull request was opened for a revert that conflicts")
	}
}

// A pull request that never merged has no merge to revert.
func TestRevertRollOfAnUnmergedPullRequest(t *testing.T) {
	calls := stubRevert(t, "")
	m := newMoveRun(t)
	n := m.rollPull(false)
	got, err := m.r.RevertRoll(context.Background(), "t-roll", n, "x")
	if err != nil {
		t.Fatal(err)
	}
	if got.PR != 0 || !strings.Contains(got.Why, "is not merged, so there is no merge to revert") || len(*calls) != 0 {
		t.Fatalf("reverted = %+v, reverts %q", got, *calls)
	}
}
