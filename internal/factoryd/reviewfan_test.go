package factoryd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// labelledCalls are n judgement calls whose input is their label, "part i
// of n".
func labelledCalls(n int) []reviewCall {
	p, err := prompts.Build("judgement", judgementFacts{"p"})
	if err != nil {
		panic(err)
	}
	calls := make([]reviewCall, n)
	for i := range calls {
		label := fmt.Sprintf("part %d of %d", i+1, n)
		calls[i] = reviewCall{Label: label, Prompt: p, Input: func() any { return label }}
	}
	return calls
}

// echo answers a labelled call met, its label the reason.
func echo(user string) string { return `{"verdict":"met","reason":` + user + `}` }

// echoed is echo's answer to the call labelled label, as the ladder checked
// it.
func echoed(label string) string { return fmt.Sprintf(`{"reason":%q,"verdict":"met"}`, label) }

func fanRunner(t *testing.T, ll *fakeLiteLLM) *Runner {
	t.Helper()
	return &Runner{supervisor: testSupervisorModel(ll.srv(t).URL)}
}

// toldWaves is a context whose gate watch records the waves callAll
// bounds its run by (boundByParts).
func toldWaves() (context.Context, *[]int) {
	var told []int
	return context.WithValue(context.Background(), wavesKey{}, func(n int) { told = append(told, n) }), &told
}

// Eight calls held 100 ms each: four at once, the answers by call index,
// the run bound by two waves.
func TestCallAllRunsFourAtOnce(t *testing.T) {
	ll := &fakeLiteLLM{delay: 100 * time.Millisecond, answer: echo}
	calls := labelledCalls(8)
	ctx, told := toldWaves()
	results, err := fanRunner(t, ll).callAll(ctx, "t1", "big", time.Minute, time.Time{}, calls)
	if err != nil {
		t.Fatal(err)
	}
	if ll.peak != 4 || len(ll.chats) != 8 || len(results) != 8 || !slices.Equal(*told, []int{2}) {
		t.Fatalf("peak %d over %d calls, %d results, waves told %v: want 4 over 8, 8, [2]", ll.peak, len(ll.chats), len(results), *told)
	}
	for i, res := range results {
		if want := echoed(calls[i].Label); res.Err != nil || res.Content != want {
			t.Fatalf("result %d = %+v, want %s", i, res, want)
		}
	}
}

// The gateway refuses every call that shares it with another, for the
// task's budget or for the day's, the month's or the project's cap (each
// policy.HeadroomBound decision): the refused and the untaken calls run
// again one at a time, and each is answered. Only a call alone is
// answered, so six answers mean the retry ran one call at a time.
func TestCallAllRetriesHeadroomRefusalsOneByOne(t *testing.T) {
	for _, decision := range []string{policy.RefusedBudget, policy.RefusedDayCap, policy.RefusedMonthCap, policy.RefusedProjectCap} {
		t.Run(decision, func(t *testing.T) {
			ll := &fakeLiteLLM{delay: 100 * time.Millisecond, answer: echo, status: http.StatusTooManyRequests, decision: decision, crowded: true}
			calls := labelledCalls(6)
			results, err := fanRunner(t, ll).callAll(context.Background(), "t1", "big", time.Minute, time.Time{}, calls)
			if err != nil {
				t.Fatal(err)
			}
			for i, res := range results {
				if want := echoed(calls[i].Label); res.Err != nil || res.Content != want {
					t.Fatalf("result %d = %+v, want %s: a call alone is answered", i, res, want)
				}
			}
			if ll.peak != 4 || len(ll.chats) <= 6 {
				t.Fatalf("peak %d over %d calls: want 4 in the first pass and a retry of the refused", ll.peak, len(ll.chats))
			}
		})
	}
}

// The gateway refuses every call: the retry stops at its first refusal
// and gives every call that refusal. The run is bound by two waves, then
// by the five calls of the retry beside them.
func TestCallAllStopsAtTheFirstRefusalOfTheRetry(t *testing.T) {
	ll := &fakeLiteLLM{status: http.StatusTooManyRequests, decision: policy.RefusedBudget}
	ctx, told := toldWaves()
	results, err := fanRunner(t, ll).callAll(ctx, "t1", "big", time.Minute, time.Time{}, labelledCalls(5))
	if err != nil {
		t.Fatal(err)
	}
	for i, res := range results {
		var refusal *policy.Refusal
		if !errors.As(res.Err, &refusal) || refusal.Decision != policy.RefusedBudget {
			t.Fatalf("result %d = %+v, want the budget refusal", i, res)
		}
	}
	if len(ll.chats) > reviewParallel+1 {
		t.Fatalf("%d calls, want at most %d: the first pass and one call of the retry", len(ll.chats), reviewParallel+1)
	}
	if !slices.Equal(*told, []int{2, 7}) {
		t.Fatalf("waves told %v, want [2 7]", *told)
	}
}

// A failed call that no headroom refused is its result, not retried by
// callAll: each of the 5 is asked once more by its answer ladder alone,
// 10 calls.
func TestCallAllKeepsOtherErrors(t *testing.T) {
	ll := &fakeLiteLLM{status: http.StatusBadGateway}
	results, err := fanRunner(t, ll).callAll(context.Background(), "t1", "big", time.Minute, time.Time{}, labelledCalls(5))
	if err != nil {
		t.Fatal(err)
	}
	for i, res := range results {
		if res.Err == nil || !strings.Contains(res.Err.Error(), "status 502") {
			t.Fatalf("result %d = %+v, want the failed call", i, res)
		}
	}
	if len(ll.chats) != 10 {
		t.Fatalf("%d calls, want 10: the ladder's one retry each and none of callAll's", len(ll.chats))
	}
}

// A cancel while four calls wait on the gateway ends them all: callAll
// returns the context's error at once and leaves no goroutine behind.
func TestCallAllCancelReturnsContextError(t *testing.T) {
	ll := &fakeLiteLLM{delay: time.Minute, answer: echo}
	r := fanRunner(t, ll)
	start := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		results []callResult
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		results, err := r.callAll(ctx, "t1", "big", time.Hour, time.Time{}, labelledCalls(6))
		done <- outcome{results, err}
	}()
	for deadline := time.Now().Add(5 * time.Second); ll.running() < 4; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d calls in flight, want 4", ll.running())
		}
	}
	cancel()
	select {
	case o := <-done:
		if !errors.Is(o.err, context.Canceled) || o.results != nil {
			t.Fatalf("callAll = %v, %v: want no results and context.Canceled", o.results, o.err)
		}
	case <-time.After(time.Second):
		t.Fatal("callAll still runs 1 s after the cancel")
	}
	n := runtime.NumGoroutine()
	for deadline := time.Now().Add(time.Second); n > start && time.Now().Before(deadline); n = runtime.NumGoroutine() {
		time.Sleep(10 * time.Millisecond)
	}
	if n > start {
		t.Fatalf("%d goroutines after the cancel, %d before the calls", n, start)
	}
}

func TestPartsNamed(t *testing.T) {
	for _, tc := range []struct {
		at   []int
		n    int
		want string
	}{
		{[]int{2}, 9, "part 3 of 9"},
		{[]int{2, 3, 4}, 9, "parts 3 to 5 of 9"},
		{[]int{0, 5}, 6, "parts 1 and 6 of 6"},
		{[]int{0, 2, 3, 4, 8}, 9, "parts 1, 3 to 5 and 9 of 9"},
	} {
		if got := partsNamed(tc.at, tc.n); got != tc.want {
			t.Errorf("partsNamed(%v, %d) = %q, want %q", tc.at, tc.n, got, tc.want)
		}
	}
}

// heapPeak runs f and samples the heap every 2 ms: the most it held above
// what it held before f.
func heapPeak(f func()) uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	base := m.HeapAlloc
	var peak atomic.Uint64
	done := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > base && m.HeapAlloc-base > peak.Load() {
				peak.Store(m.HeapAlloc - base)
			}
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	f()
	close(done)
	<-sampled
	return peak.Load()
}

// A review and an audit of a diff near the 8 MiB bound, 128 files of 60 KiB
// each cut in two at 48 KiB, hold at most four times the diff above the
// process's own heap. The read holds the most: io.ReadAll's buffer, up to
// a quarter larger than the diff, the buffer it outgrew, and the text
// copied from it; then the text and its pieces, and the calls in flight,
// never every call's input at once. GOGC 10 keeps the sampled heap near
// the live one, which GOMEMLIMIT holds. It runs with FACTORYD_HEAP=1,
// without the race detector, which takes minutes over 8 MiB.
func TestReviewAndAuditHeapOfAnEightMiBDiff(t *testing.T) {
	if os.Getenv("FACTORYD_HEAP") == "" {
		t.Skip("set FACTORYD_HEAP=1 to run the heap measure (main CI shares its machine with the build and the image jobs, so its numbers mean nothing)")
	}
	var b strings.Builder
	for i := range 128 {
		b.WriteString(hunkFile(fmt.Sprintf("d%03d/f.go", i), 6, 10<<10).Text)
	}
	diff := b.String()
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		content := `{"verdict":"approve","summary":"ok","findings":[],"strict_improvement":false}`
		if r.Header.Get(gateway.HeaderFactoryPurpose) == policy.PurposeAudit {
			content = `{"findings":[]}`
		}
		io.WriteString(w, answerReply(content))
	}))
	defer gw.Close()
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	for _, name := range []string{ActivityModelReview, ActivityGateAudit} {
		r, _ := newAuditRunner(t, &gateForgejo{diff: diff}, &fakeLiteLLM{}, true)
		r.supervisor = testSupervisorModel(gw.URL)
		peak := heapPeak(func() {
			if _, err := execActivity(t, r, name, "t1", PullRequest{Number: 9}, "c1", GateResults{}); err != nil {
				t.Fatal(err)
			}
		})
		t.Logf("%s of a %d KiB diff: peak heap %d KiB above the base, %.1f times the diff", name, len(diff)>>10, peak>>10, float64(peak)/float64(len(diff)))
		if peak > 4*uint64(len(diff)) {
			t.Errorf("%s held %d KiB, over four times the %d KiB diff", name, peak>>10, len(diff)>>10)
		}
	}
}

// A call's timeout ends it a minute before the deadline it is given, or
// at its own timeout when that comes first.
func TestCallTimeoutKeepsAMinuteBeforeTheDeadline(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(10 * time.Minute)
	for timeout, want := range map[time.Duration]time.Duration{15 * time.Minute: 9 * time.Minute, 6 * time.Minute: 6 * time.Minute} {
		if got := callTimeout(now, deadline, timeout); got != want {
			t.Errorf("callTimeout(%s before the deadline, %s) = %s, want %s", deadline.Sub(now), timeout, got, want)
		}
	}
}

// A review's or an audit's gate retry is pinned to a provider-limit
// freeze's reset while a hold covers the class: the wave stops at the
// first freeze refusal, the retry waits the hold out uncapped at the
// reset plus the margin (waitUntil answers a cancelled context, so a
// cancelled attempt makes no call inside the freeze), and the refused
// calls are made again once, at the reset.
func TestGateRetryPinnedToTheFreezeReset(t *testing.T) {
	reset := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Second)
	var mu sync.Mutex
	var calls []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := len(calls)
		calls = append(calls, time.Now())
		mu.Unlock()
		if n < 2 {
			w.Header().Set(gateway.HeaderDecision, gateway.RefusedProviderLimit)
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, `{"error":{"message":"Usage limit reached for 5 hour"},"reset":%q}`, reset.Format(time.RFC3339))
			return
		}
		_, _ = w.Write([]byte(answerReply(echo(`"review answer"`))))
	}))
	defer srv.Close()
	r := &Runner{supervisor: testSupervisorModel(srv.URL)}

	// both calls of the wave are refused, the retry waits the freeze out
	// in one uncapped wait and re-calls each once, at the reset
	results, err := r.callAll(context.Background(), "t1", "big", time.Minute, time.Time{}, labelledCalls(2))
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	n, times := len(calls), slices.Clone(calls)
	mu.Unlock()
	if n != 4 {
		t.Fatalf("the pinned retry made %d calls in all, want two refusals and one re-call each", n)
	}
	for i, res := range results {
		if res.Err != nil || res.Content != echoed("review answer") {
			t.Fatalf("call %d = %q, %v; want the answer after the re-call at the reset", i, res.Content, res.Err)
		}
	}
	for _, at := range times[2:] {
		if at.Before(reset) {
			t.Fatalf("a re-call ran at %v, before the reset %v: the retry re-entered the frozen class", at, reset)
		}
	}

	// the production wait answers a cancelled context, so a cancelled
	// attempt holds at the freeze instead of sleeping through it
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitUntil(ctx, time.Now().Add(time.Hour)); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitUntil on a cancelled context = %v, want context.Canceled", err)
	}
	if err := waitUntil(context.Background(), time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("waitUntil past the moment = %v, want nil", err)
	}

	// an attempt whose context ends inside the freeze makes no re-call:
	// the hold answers the wave, the cancellation ends the attempt before
	// the retry
	frozen := time.Now().UTC().Add(5 * time.Hour).Truncate(time.Second)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	var again []string
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		again = append(again, r.Header.Get(gateway.HeaderFactoryTask))
		mu.Unlock()
		w.Header().Set(gateway.HeaderDecision, gateway.RefusedProviderLimit)
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprintf(w, `{"error":{"message":"Usage limit reached for 5 hour"},"reset":%q}`, frozen.Format(time.RFC3339))
		cancel()
	}))
	defer srv2.Close()
	r2 := &Runner{supervisor: testSupervisorModel(srv2.URL)}
	if _, err := r2.callAll(ctx, "t1", "big", time.Minute, time.Time{}, labelledCalls(2)); !errors.Is(err, context.Canceled) {
		t.Fatalf("the attempt inside the freeze = %v, want context.Canceled", err)
	}
	mu.Lock()
	n = len(again)
	mu.Unlock()
	if n > 2 {
		t.Fatalf("the cancelled attempt made %d calls, want no re-call inside the freeze", n)
	}
}
