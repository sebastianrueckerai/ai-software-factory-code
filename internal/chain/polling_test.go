package chain_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// run starts the poller's Run and answers its stop, which waits for it.
func (r *pollRig) run() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.poller.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

func (r *pollRig) hasRows(full string, n int) func() bool {
	return func() bool { return len(r.rows(full)) == n }
}

// Run ticks at once, and a nudge ticks the one repository it names at
// once, whatever the poll interval. A repository no project names is
// ignored, and nudges never block the sender.
func TestANudgeTicksOneRepositoryNow(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	r.push(pollCode, c1, "success")
	stop := r.run()
	defer stop()
	await(t, "the first tick", r.hasRows(pollCode, 1))

	c2 := r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, c2)
	run2 := r.push(pollCode, c2, "success")
	r.poller.Nudge("sf/nobody")
	for range 100 {
		r.poller.Nudge(pollCode)
	}
	want := []row{{0, c2, run2.ID, run2.Index, "success"}, {12, c2, run2.ID, run2.Index, "success"}}
	// the tick writes the pull request's row before main's: wait for both
	await(t, "the nudged tick", func() bool { return slices.Equal(r.rows(pollCode), want) })
	stop()
	r.wantRows(pollCode, want...)
}

// A project list that cannot be read fails the tick: Run logs it once
// however often it ticks, and a nudge meets the same failure.
func TestAnUnreadableProjectListLogsOnce(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t)
	r.projects.mu.Lock()
	r.projects.err = errors.New("projects unreadable")
	r.projects.mu.Unlock()
	if err := r.poller.Tick(context.Background()); err == nil {
		t.Fatal("Tick answered no error over an unreadable project list")
	}
	stop := r.run()
	await(t, "the failure logged", func() bool { return out.count("chain poller: projects unreadable") == 1 })
	r.projects.mu.Lock()
	reads := r.projects.reads
	r.projects.mu.Unlock()
	r.poller.Nudge(pollCode)
	await(t, "the nudge taken", func() bool {
		r.projects.mu.Lock()
		defer r.projects.mu.Unlock()
		return r.projects.reads > reads
	})
	stop()
	if n := out.count("chain poller: projects unreadable"); n != 1 {
		t.Fatalf("logged the failure %d times, want 1", n)
	}
}

// A repository's failing poll logs once until it recovers and stops no
// other repository's poll; once it recovers, the next failure logs again.
func TestAFailingRepositoryLogsOnceAndStopsNoOther(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t, pollCode, pollDemo)
	r.push(pollCode, r.forge.Branch(pollCode, "main"), "success")
	r.push(pollDemo, r.forge.Branch(pollDemo, "main"), "success")
	r.forge.Fail("GET /api/v1/repos/sf/demo/actions/runs", http.StatusInternalServerError, `{"message":"broken"}`)

	r.tick()
	r.tick()
	if n := out.count("chain poller: " + pollDemo + ": "); n != 1 {
		t.Fatalf("logged the failure %d times over two ticks, want 1", n)
	}
	if len(r.rows(pollCode)) != 1 {
		t.Fatalf("rows of %s %+v, want the head row beside the failing repository", pollCode, r.rows(pollCode))
	}
}

// An inactive project is not polled.
func TestAnInactiveProjectIsNotPolled(t *testing.T) {
	r := newPollRig(t)
	r.projects.mu.Lock()
	r.projects.list[0].File = false
	r.projects.mu.Unlock()
	r.push(pollCode, r.forge.Branch(pollCode, "main"), "success")

	r.tick()

	r.wantRows(pollCode)
	if n := len(r.forge.Requests()); n != 0 {
		t.Fatalf("made %d forge requests, want none", n)
	}
}

// pollAge reads factory.chain.poll_age of repository; false when it
// reports none.
func pollAge(t *testing.T, reader *sdkmetric.ManualReader, repository string) (float64, bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			g, ok := m.Data.(metricdata.Gauge[float64])
			if m.Name != "factory.chain.poll_age" || !ok {
				continue
			}
			for _, dp := range g.DataPoints {
				if v, _ := dp.Attributes.Value("repository"); v.AsString() == repository {
					return dp.Value, true
				}
			}
		}
	}
	return 0, false
}

// factory.chain.poll_age is the seconds since the repository's last
// successful tick, read at collection: it grows while the poller does
// not tick, a failing tick does not reset it, and a successful one does.
// A repository no longer served leaves the gauge.
func TestThePollAgeGrowsUntilASuccessfulTick(t *testing.T) {
	r := newPollRig(t)
	r.push(pollCode, r.forge.Branch(pollCode, "main"), "success")
	reader := sdkmetric.NewManualReader()
	if err := r.poller.RegisterPollAge(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.advance(90 * time.Second)
	if age, _ := pollAge(t, reader, pollCode); age != 90 {
		t.Fatalf("poll age %v, want 90", age)
	}
	r.forge.Fail("GET /api/v1/repos/sf/code/actions/runs", http.StatusInternalServerError, `{"message":"broken"}`)
	r.tick()
	r.advance(30 * time.Second)
	if age, _ := pollAge(t, reader, pollCode); age != 120 {
		t.Fatalf("poll age %v after a failing tick, want 120", age)
	}

	r.projects.mu.Lock()
	r.projects.list = nil
	r.projects.mu.Unlock()
	r.tick()
	if _, ok := pollAge(t, reader, pollCode); ok {
		t.Fatal("a repository no project serves still reports a poll age")
	}
}

// A poller whose run ended reports no age: another factoryd polls now.
func TestAStoppedPollerReportsNoPollAge(t *testing.T) {
	r := newPollRig(t)
	r.push(pollCode, r.forge.Branch(pollCode, "main"), "success")
	reader := sdkmetric.NewManualReader()
	if err := r.poller.RegisterPollAge(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")); err != nil {
		t.Fatal(err)
	}
	stop := r.run()
	await(t, "the first tick", r.hasRows(pollCode, 1))
	if _, ok := pollAge(t, reader, pollCode); !ok {
		t.Fatal("a running poller reports no poll age")
	}
	stop()
	if _, ok := pollAge(t, reader, pollCode); ok {
		t.Fatal("a stopped poller still reports a poll age")
	}
}

// Run ticks again every poll interval without a nudge.
func TestRunTicksEveryPollInterval(t *testing.T) {
	r := newPollRig(t)
	r.poller.Poll = 20 * time.Millisecond
	c1 := r.merge(pollCode, "a.go")
	r.push(pollCode, c1, "success")
	stop := r.run()
	defer stop()
	await(t, "the first tick", r.hasRows(pollCode, 1))

	c2 := r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, c2)
	r.push(pollCode, c2, "success")
	await(t, "the next poll", r.hasRows(pollCode, 2))
}

// The poller's caches assume one goroutine: ticks of the ticker and of
// nudges arriving from other goroutines never overlap (the race detector
// holds this under go test -race).
func TestANudgedTickAndTheTickerNeverOverlap(t *testing.T) {
	r := newPollRig(t)
	r.poller.Poll = time.Millisecond
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	r.push(pollCode, c1, "success")
	stop := r.run()
	done := make(chan struct{})
	for range 4 {
		go func() {
			for range 50 {
				r.poller.Nudge(pollCode)
				time.Sleep(time.Millisecond)
			}
			done <- struct{}{}
		}()
	}
	for range 4 {
		<-done
	}
	await(t, "the head and the card's row", r.hasRows(pollCode, 2))
	stop()
	if len(r.rows(pollCode)) != 2 {
		t.Fatalf("rows %+v, want the head and the card's row", r.rows(pollCode))
	}
}
