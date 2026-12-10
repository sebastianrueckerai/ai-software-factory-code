package roll_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// rtWatchWindow is the watch's window of these tests: the watch ends when
// it passes, which a test of a healthy roll waits out.
const rtWatchWindow = 60 * time.Millisecond

func rtWatch(t *testing.T, w *rtWorld, r *factoryd.Runner, from time.Time) factoryd.RollWatched {
	t.Helper()
	var got factoryd.RollWatched
	if err := rtActivity(t, r, factoryd.ActivityWatchRoll, &got, "t-roll", from, rtWatchWindow); err != nil {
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

// A roll whose gateway and dependencies answer through the window passes.
func TestWatchRollPassesAHealthyRoll(t *testing.T) {
	w := newRtWorld(t)
	url, reads := rtGateway(t, http.StatusOK)
	r := w.rtRunnerOf(url, func(context.Context) []string { return nil }, &rtAlerts{})
	if got := rtWatch(t, w, r, time.Now()); got.Why != "" {
		t.Fatalf("watch found %q in a healthy roll", got.Why)
	}
	if reads.Load() == 0 {
		t.Fatal("the gateway's health path was never read")
	}
}

// A gateway that answers its health path with an error fails the watch
// after two reads in a row.
func TestWatchRollFindsAGatewayThatDoesNotAnswer(t *testing.T) {
	w := newRtWorld(t)
	url, reads := rtGateway(t, http.StatusServiceUnavailable)
	r := w.rtRunnerOf(url, nil, nil)
	got := rtWatch(t, w, r, time.Now())
	if !strings.Contains(got.Why, "the gateway answers its health path with 503") {
		t.Fatalf("watch found %q", got.Why)
	}
	if reads.Load() < 2 {
		t.Fatalf("%d reads, want two strikes before it fails", reads.Load())
	}
}

// A gateway nobody listens at fails the watch, naming the failed request.
func TestWatchRollFindsAGatewayNobodyListensAt(t *testing.T) {
	w := newRtWorld(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	r := w.rtRunnerOf(url, nil, nil)
	if got := rtWatch(t, w, r, time.Now()); !strings.Contains(got.Why, "the gateway does not answer its health path") {
		t.Fatalf("watch found %q", got.Why)
	}
}

// A dependency probe that fails twice in a row fails the watch, naming it.
func TestWatchRollFindsADependencyThatDoesNotAnswer(t *testing.T) {
	w := newRtWorld(t)
	r := w.rtRunnerOf("", func(context.Context) []string { return []string{"postgres: refused"} }, nil)
	if got := rtWatch(t, w, r, time.Now()); got.Why != "a dependency does not answer: postgres: refused" {
		t.Fatalf("watch found %q", got.Why)
	}
}

// One failed read is no strike out: the pods of a roll restart, and the
// next read passes.
func TestWatchRollForgivesOneFailedRead(t *testing.T) {
	w := newRtWorld(t)
	var reads atomic.Int32
	r := w.rtRunnerOf("", func(context.Context) []string {
		if reads.Add(1) == 1 {
			return []string{"postgres: refused"}
		}
		return nil
	}, nil)
	if got := rtWatch(t, w, r, time.Now()); got.Why != "" {
		t.Fatalf("watch found %q after one failed read", got.Why)
	}
	if reads.Load() < 2 {
		t.Fatalf("%d reads, want the next read to pass", reads.Load())
	}
}

// An alert of the factory's namespace that started after the rollout fails
// the watch at once; one before it, in another namespace, or judged noise
// does not.
func TestWatchRollFindsAnAlertAfterTheRollout(t *testing.T) {
	w := newRtWorld(t)
	from := time.Now().Truncate(time.Second)
	at := func(d time.Duration) string { return from.Add(d).UTC().Format(time.RFC3339) }
	alert := func(ns string, start time.Duration, summary, verdict string) factoryd.Alert {
		return factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "5xx rate above 5 %", Verdict: verdict,
			Detail: map[string]any{"namespace": ns, "starts_at": at(start), "summary": summary}}
	}
	quiet := &rtAlerts{rows: []factoryd.Alert{
		alert("factory", -time.Minute, "before", ""),
		alert("elsewhere", time.Minute, "other namespace", ""),
		alert("factory", time.Minute, "noise", factoryd.VerdictNoise),
	}}
	if got := rtWatch(t, w, w.rtRunnerOf("", nil, quiet), from); got.Why != "" {
		t.Fatalf("watch found %q among alerts that do not count", got.Why)
	}
	loud := &rtAlerts{rows: []factoryd.Alert{alert("factory", 5*time.Minute, "5xx at 7 %", "")}}
	want := "the alert “5xx rate above 5 %” of namespace factory fired after the rollout: 5xx at 7 %"
	if got := rtWatch(t, w, w.rtRunnerOf("", nil, loud), from); got.Why != want {
		t.Fatalf("watch found %q, want %q", got.Why, want)
	}
}
