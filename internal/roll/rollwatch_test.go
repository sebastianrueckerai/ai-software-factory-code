package roll_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// rtWatchWindow is the watch's window of these tests: the watch ends when
// it passes, which a test of a healthy roll waits out.
const rtWatchWindow = 60 * time.Millisecond

func rtWatch(t *testing.T, w *rtWorld, r *factoryd.Runner, from time.Time) cases.RollWatched {
	t.Helper()
	return rtWatchFor(t, r, from, rtWatchWindow)
}

func rtWatchFor(t *testing.T, r *factoryd.Runner, from time.Time, window time.Duration) cases.RollWatched {
	t.Helper()
	var got cases.RollWatched
	if err := rtActivity(t, r, stepnames.ActivityWatchRoll, &got, "t-roll", from, window); err != nil {
		t.Fatalf("WatchRoll: %v", err)
	}
	return got
}

func rtGateway(t *testing.T, code int) (url string, reads *atomic.Int32) {
	t.Helper()
	reads = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.URL.Path != "/healthz" {
			rw.WriteHeader(http.StatusNotFound)
			return
		}
		rw.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, reads
}

// A gateway that answers its health path with an error fails the watch
// after two reads in a row. The window holds both reads after the
// activity environment's start.
func TestWatchRollFindsAGatewayThatDoesNotAnswer(t *testing.T) {
	w := newRtWorld(t)
	url, reads := rtGateway(t, http.StatusServiceUnavailable)
	r := w.rtRunnerOf(url, nil, nil)
	got := rtWatchFor(t, r, time.Now(), time.Second)
	if !strings.Contains(got.Why, "the gateway answers its health path with 503") {
		t.Fatalf("watch found %q", got.Why)
	}
	if reads.Load() < 2 {
		t.Fatalf("%d reads, want two strikes before it fails", reads.Load())
	}
}

// rtAlertReads answers its rows in turn, one set a read, the last set for
// every read after it.
type rtAlertReads struct {
	mu    sync.Mutex
	reads int
	rows  [][]alerts.Alert
}

func (a *rtAlertReads) NewestAlertRows(context.Context, string, string) ([]alerts.Alert, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rows := a.rows[min(a.reads, len(a.rows)-1)]
	a.reads++
	return rows, nil
}

// rtAlert is a 5xx alert row of namespace ns first raised at raised and
// last started at start.
func rtAlert(ns string, raised, start time.Time, summary, verdict string) alerts.Alert {
	return alerts.Alert{Kind: alerts.AlertSigNoz, Source: "5xx rate above 5 %", Verdict: verdict, RaisedAt: raised,
		Detail: map[string]any{"namespace": ns, "starts_at": alerts.Stamp(start), "summary": summary}}
}

// An alert of the factory's namespace first raised inside the watch fails
// it at once. One raised before the rollout does not, though a repeat
// firing moved its start after it (the rollout at 11:35 and the row raised
// at 11:10 whose start a firing at 11:44 overwrote), nor one in another
// namespace, one judged noise, one raised after the window, or a
// provider's (the gateway's provider failures), or one that factoryd marked
// as no release's (a project that was not removed). A warning that is no
// provider's, a Job that failed, counts as any alert does.
func TestWatchRollCountsTheAlertsRaisedInItsWindow(t *testing.T) {
	w := newRtWorld(t)
	from := time.Now()
	warning := rtAlert("factory", from, from, "the providers failed", "")
	warning.Source, warning.Detail["labels"] = "Model and tool providers fail above 5 % of the gateway's requests", map[string]any{"severity": "warning", alerts.ProviderLabel: "true"}
	project := rtAlert("factory", from, from.Add(-2*time.Hour), "the configuration has no file projects/old.yaml", "")
	project.Source, project.Detail["labels"] = "Project old left the configuration and was not removed", map[string]any{alerts.NoChangeLabel: "true"}
	quiet := &rtAlerts{rows: []alerts.Alert{
		rtAlert("factory", from.Add(-25*time.Minute), from.Add(9*time.Minute), "raised before the rollout", ""),
		rtAlert("elsewhere", from, from, "other namespace", ""),
		rtAlert("factory", from, from, "noise", alerts.VerdictNoise),
		rtAlert("factory", from.Add(time.Hour), from.Add(time.Hour), "after the window", ""),
		warning,
		project,
	}}
	if got := rtWatch(t, w, w.rtRunnerOf("", nil, quiet), from); got.Why != "" {
		t.Fatalf("watch found %q among alerts that do not count", got.Why)
	}
	loud := &rtAlerts{rows: []alerts.Alert{rtAlert("factory", from.Add(5*time.Minute), from.Add(5*time.Minute), "5xx at 7 %", "")}}
	want := "the alert “5xx rate above 5 %” of namespace factory fired after the rollout: 5xx at 7 %"
	if got := rtWatchFor(t, w.rtRunnerOf("", nil, loud), from, alerts.RolloutSettle); got.Why != want {
		t.Fatalf("watch found %q, want %q", got.Why, want)
	}
	job := rtAlert("factory", from.Add(5*time.Minute), from.Add(5*time.Minute), "the migration Job failed", "")
	job.Source, job.Detail["labels"] = "Job failed", map[string]any{"severity": "warning", "event": "true"}
	want = "the alert “Job failed” of namespace factory fired after the rollout: the migration Job failed"
	if got := rtWatchFor(t, w.rtRunnerOf("", nil, &rtAlerts{rows: []alerts.Alert{job}}), from, alerts.RolloutSettle); got.Why != want {
		t.Fatalf("watch of a failed Job found %q, want %q", got.Why, want)
	}
}

// A firing a rollout's window held is the alert intake's to judge: the
// watch counts it only once the intake files it. Held at the first read
// and judged noise at the next (row 22093, held for the factoryd rollout
// at 10:19 and judged noise at 10:32), the roll holds; held and then filed
// as a card's issue, the roll fails.
func TestWatchRollWaitsForTheIntakesJudgmentOfAHeldFiring(t *testing.T) {
	w := newRtWorld(t)
	firing := func(at time.Time, verdict string, issue any) alerts.Alert {
		a := rtAlert("factory", at, at, "5xx at 30 %", verdict)
		a.Detail["roll_window"] = "Deployment factory/factoryd"
		if issue != nil {
			a.Detail["issue"] = issue
		}
		return a
	}
	judged := &rtAlertReads{}
	r := w.rtRunnerOf("", nil, judged)
	from := time.Now()
	judged.rows = [][]alerts.Alert{{firing(from, "", nil)}, {firing(from, alerts.VerdictNoise, nil)}}
	if got := rtWatchFor(t, r, from, 2*time.Second); got.Why != "" {
		t.Fatalf("watch found %q in a held firing judged noise", got.Why)
	}
	if judged.reads < 2 {
		t.Fatalf("%d reads, want the watch to read the judgment after the held firing", judged.reads)
	}
	kept := &rtAlertReads{}
	r = w.rtRunnerOf("", nil, kept)
	from = time.Now()
	kept.rows = [][]alerts.Alert{{firing(from, "", nil)}, {firing(from, "", 3108)}}
	want := "the alert “5xx rate above 5 %” of namespace factory fired after the rollout: 5xx at 30 %"
	if got := rtWatchFor(t, r, from, 2*time.Second); got.Why != want {
		t.Fatalf("watch found %q, want %q", got.Why, want)
	}
}

// A firing that a part's move holds is judged when the move ends, maybe hours
// later. It is that move's, so a roll neither waits for it nor goes back for it.
func TestWatchRollLeavesTheFiringsOfAPartsMoveToTheMove(t *testing.T) {
	w := newRtWorld(t)
	from := time.Now().Add(-alerts.HeldJudged - time.Minute)
	a := rtAlert("factory", from, from, "5xx at 30 %", "")
	a.Detail["roll_window"], a.Detail["part_move"] = "the move of card #40", 40
	if got := rtWatchFor(t, w.rtRunnerOf("", nil, &rtAlerts{rows: []alerts.Alert{a}}), from, alerts.RolloutSettle); got.Why != "" {
		t.Fatalf("watch found %q in a firing that a move holds", got.Why)
	}
}
