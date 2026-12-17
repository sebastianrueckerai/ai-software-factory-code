package roll_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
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

// An alert of the factory's namespace that started after the rollout fails
// the watch at once; one before it, in another namespace, or judged noise
// does not.
func TestWatchRollFindsAnAlertAfterTheRollout(t *testing.T) {
	w := newRtWorld(t)
	from := time.Now().Truncate(time.Second)
	at := func(d time.Duration) string { return from.Add(d).UTC().Format(time.RFC3339) }
	alert := func(ns string, start time.Duration, summary, verdict string) alerts.Alert {
		return alerts.Alert{Kind: alerts.AlertSigNoz, Source: "5xx rate above 5 %", Verdict: verdict,
			Detail: map[string]any{"namespace": ns, "starts_at": at(start), "summary": summary}}
	}
	quiet := &rtAlerts{rows: []alerts.Alert{
		alert("factory", -time.Minute, "before", ""),
		alert("elsewhere", time.Minute, "other namespace", ""),
		alert("factory", time.Minute, "noise", alerts.VerdictNoise),
	}}
	if got := rtWatch(t, w, w.rtRunnerOf("", nil, quiet), from); got.Why != "" {
		t.Fatalf("watch found %q among alerts that do not count", got.Why)
	}
	loud := &rtAlerts{rows: []alerts.Alert{alert("factory", 5*time.Minute, "5xx at 7 %", "")}}
	want := "the alert “5xx rate above 5 %” of namespace factory fired after the rollout: 5xx at 7 %"
	if got := rtWatch(t, w, w.rtRunnerOf("", nil, loud), from); got.Why != want {
		t.Fatalf("watch found %q, want %q", got.Why, want)
	}
}
