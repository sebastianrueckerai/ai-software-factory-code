package metrics_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// lateGauge reads factory.pass.late per pass; it takes no t, so a pass's own run may call it.
func lateGauge(reader *sdkmetric.ManualReader) (map[string]float64, error) {
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "factory.pass.late" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Gauge[float64]).DataPoints {
				v, _ := dp.Attributes.Value("pass")
				out[v.AsString()] = dp.Value
			}
		}
	}
	return out, nil
}

func latePasses(t *testing.T) (*factoryd.Passes, *sdkmetric.ManualReader) {
	t.Helper()
	m, reader := meter(t)
	p := &factoryd.Passes{}
	if err := p.RegisterLate(m); err != nil {
		t.Fatal(err)
	}
	return p, reader
}

func nextValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing within 5s")
	}
	var zero T
	return zero
}

type lateSeen struct {
	late map[string]float64
	err  error
}

// A run past its bound is cancelled, logged with its time over and flagged late until a run ends within it.
func TestARunPastItsBoundIsCancelledLoggedAndFlaggedLate(t *testing.T) {
	p, reader := latePasses(t)
	logs := &syncBuf{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	const bound = 100 * time.Millisecond
	cut := make(chan error, 1)
	seen := make(chan lateSeen, 2)
	var runs atomic.Int32
	start := time.Now()
	p.Run(ctx, "heal", time.Millisecond, bound, func(ctx context.Context) error {
		switch runs.Add(1) {
		case 1:
			<-ctx.Done()
			cut <- ctx.Err()
			return ctx.Err()
		case 2, 3:
			late, err := lateGauge(reader)
			seen <- lateSeen{late, err}
		}
		return nil
	})
	if err := nextValue(t, cut); err != context.DeadlineExceeded {
		t.Fatalf("first run's context ended with %v, want its deadline", err)
	}
	if took := time.Since(start); took < bound {
		t.Fatalf("first run cut after %s, before its bound of %s", took, bound)
	}
	second := nextValue(t, seen)
	if second.err != nil {
		t.Fatal(second.err)
	}
	if second.late["heal"] != 1 {
		t.Fatalf("factory.pass.late after the cut run = %v, want heal 1", second.late)
	}
	if !regexp.MustCompile(`pass heal: still running at its bound of 100ms`).MatchString(logs.String()) {
		t.Fatalf("logs = %q, want the bound line naming the pass", logs.String())
	}
	if !regexp.MustCompile(`pass heal: ended \S+ over its bound of 100ms`).MatchString(logs.String()) {
		t.Fatalf("logs = %q, want the cut run named with its time over", logs.String())
	}
	if strings.Contains(logs.String(), "pass heal: context deadline exceeded") {
		t.Fatalf("logs = %q, want the cut run's own deadline error left out", logs.String())
	}
	third := nextValue(t, seen)
	if third.err != nil {
		t.Fatal(third.err)
	}
	if third.late["heal"] != 0 {
		t.Fatalf("factory.pass.late after a quick run = %v, want heal 0", third.late)
	}
}

// A run that fails within its bound logs its error under the pass's name and is not late.
func TestARunsOwnErrorIsLoggedWithThePassName(t *testing.T) {
	p, reader := latePasses(t)
	logs := &syncBuf{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var runs atomic.Int32
	seen := make(chan lateSeen, 1)
	p.Run(ctx, "sweep", time.Millisecond, time.Minute, func(context.Context) error {
		if runs.Add(1) == 1 {
			return os.ErrInvalid
		}
		late, err := lateGauge(reader)
		select {
		case seen <- lateSeen{late, err}:
		default:
		}
		return nil
	})
	got := nextValue(t, seen)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.late["sweep"] != 0 {
		t.Fatalf("late after a failed run within its bound = %v, want sweep 0", got.late)
	}
	if !strings.Contains(logs.String(), "pass sweep: "+os.ErrInvalid.Error()) {
		t.Fatalf("logs = %q, want the run's error under the pass name", logs.String())
	}
}

// Ages names every pass from its start; a hung one ages from its start, a cadenced one from its newest end.
func TestAgesNameEveryPassAndAHungOneAgesFromItsStart(t *testing.T) {
	p, reader := latePasses(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	hung := make(chan struct{})
	before := time.Now()
	p.Run(ctx, "heal", time.Hour, 20*time.Millisecond, func(context.Context) error {
		<-hung
		return nil
	})
	healStarted := time.Now()
	var staleRuns atomic.Int32
	p.Run(ctx, "stale", time.Millisecond, time.Minute, func(context.Context) error {
		staleRuns.Add(1)
		return nil
	})
	var late map[string]float64
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		var err error
		if late, err = lateGauge(reader); err != nil {
			t.Fatal(err)
		}
		if late["heal"] == 1 || time.Now().After(deadline) {
			break
		}
	}
	if late["heal"] != 1 || late["stale"] != 0 {
		t.Fatalf("factory.pass.late while heal hangs = %v, want heal 1 and stale 0", late)
	}
	if n := staleRuns.Load(); n < 2 {
		t.Fatalf("stale ran %d times while heal hung, want its cadence kept", n)
	}
	now := time.Now().Add(time.Minute)
	ages := p.Ages(now)
	names := make([]string, 0, len(ages))
	for name := range ages {
		names = append(names, name)
	}
	slices.Sort(names)
	if want := []string{"heal", "stale"}; !slices.Equal(names, want) {
		t.Fatalf("Ages names %q, want %q", names, want)
	}
	if heal := ages["heal"]; heal < now.Sub(healStarted) || heal > now.Sub(before) {
		t.Fatalf("heal's age = %s, want within [%s, %s]", heal, now.Sub(healStarted), now.Sub(before))
	}
	if stale := ages["stale"]; stale >= ages["heal"] {
		t.Fatalf("stale's age = %s, want younger than heal's %s", stale, ages["heal"])
	}
}

// RunLive reads its bound at the start of every run.
func TestRunLiveReadsItsBoundAnewForEachRun(t *testing.T) {
	p, _ := latePasses(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var bound atomic.Int64
	bound.Store(int64(time.Second))
	left := make(chan time.Duration, 2)
	p.RunLive(ctx, "delta", time.Millisecond, func() time.Duration { return time.Duration(bound.Load()) }, func(ctx context.Context) error {
		dl, _ := ctx.Deadline()
		select {
		case left <- time.Until(dl):
		default:
		}
		bound.Store(int64(time.Hour))
		return nil
	})
	first, second := nextValue(t, left), nextValue(t, left)
	if first > time.Second || second < 30*time.Minute {
		t.Fatalf("time left at the start of the runs: %s then %s, want at most 1s then about an hour", first, second)
	}
}

func TestAPassWaitsForTheWorkToStartButIsListedInAges(t *testing.T) {
	starts := &factoryd.WorkStarts{}
	p := &factoryd.Passes{Starts: starts}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan struct{}, 1)
	p.Run(ctx, "held", time.Hour, time.Minute, func(context.Context) error { ran <- struct{}{}; return nil })
	select {
	case <-ran:
		t.Fatal("the pass ran before the work started")
	case <-time.After(100 * time.Millisecond):
	}
	if _, ok := p.Ages(time.Now())["held"]; !ok {
		t.Fatal("a held pass is not listed in Ages")
	}
	starts.Open()
	nextValue(t, ran)
}
