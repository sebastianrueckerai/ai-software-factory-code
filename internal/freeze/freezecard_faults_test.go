package freeze_test

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// pass runs one pass and keeps its error: a pass under a fault may fail.
func (r *rig) pass() error { return r.w.Check(context.Background()) }

// pressAll is the retry press on both repositories' cards of class big, made again once when a close
// failed, as a human presses again, then the gateway's class_resumed row on the first repository's card.
func (r *rig) pressAll() {
	r.t.Helper()
	ctx := context.Background()
	for _, repo := range []string{"sf/acme", "sf/other"} {
		if err := r.w.CloseOnRetry(ctx, repo, "big", "sebastian"); err != nil {
			if err := r.w.CloseOnRetry(ctx, repo, "big", "sebastian"); err != nil {
				r.t.Fatalf("the press made again: %v", err)
			}
		}
	}
	for _, c := range r.freezeCards("done") {
		if c.Repository == "sf/acme" {
			r.row("sf/acme", "class_resumed", "big", r.now, c.ID)
			return
		}
	}
}

// lifecycle is one freeze's whole life on two repositories, every pass tolerant of a fault: the arms file
// a card in each, a later reset updates both, a press closes both, a refusal inside the reset reopens
// both, a self-resume holds five minutes and closes both, and a second freeze held past the policy's
// provider limit speaks once.
func (r *rig) lifecycle() {
	r.work("sf/acme", "a", "running", 2, "big")
	r.work("sf/acme", "q", "queued", 1, "big")
	r.work("sf/other", "o", "running", 1, "big")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.frozen("sf/other", "big", 5*time.Hour)
	r.pass()
	r.at(10 * time.Minute)
	r.frozen("sf/acme", "big", 9*time.Hour)
	r.pass()
	r.at(20 * time.Minute)
	r.pass()
	r.pressAll()
	r.pass()
	r.at(22 * time.Minute)
	r.frozen("sf/acme", "big", 9*time.Hour)
	r.pass()
	r.at(30 * time.Minute)
	r.resumed("sf/acme", "big")
	r.pass()
	for _, m := range []time.Duration{31, 36, 37, 38} {
		r.at(m * time.Minute)
		r.pass()
	}
	r.at(time.Hour)
	r.frozen("sf/acme", "big", 30*time.Hour)
	r.pass()
	for _, m := range []time.Duration{95, 96, 97} {
		r.at(m * time.Minute)
		r.pass()
	}
	r.at(2 * time.Hour)
	r.resumed("sf/acme", "big")
	r.pass()
	for _, m := range []time.Duration{126, 127, 128} {
		r.at(m * time.Minute)
		r.pass()
	}
}

// settle lifts every fault and runs passes, with the store's clock past the heal age of every close record,
// until the watcher has nothing more to do.
func (r *rig) settle() {
	r.t.Helper()
	r.fault.set(0, nil)
	r.flaky.mu.Lock()
	clear(r.flaky.failing)
	r.flaky.mu.Unlock()
	for range 3 {
		r.at(3 * time.Hour)
		exec(r.t, r.s, `UPDATE intake_events SET created_at = created_at - interval '10 minutes'`)
		r.check()
	}
}

// snapshot is what a freeze left, ids left out: each freeze card with its status, face, issue state,
// comments and asks, in repository and issue order.
func (r *rig) snapshot() string {
	var cards []kernel.Task
	cards = append(cards, r.freezeCards("waiting-human")...)
	cards = append(cards, r.freezeCards("done")...)
	sort.Slice(cards, func(i, j int) bool {
		if cards[i].Repository != cards[j].Repository {
			return cards[i].Repository < cards[j].Repository
		}
		return cards[i].IssueNumber < cards[j].IssueNumber
	})
	var b strings.Builder
	for _, c := range cards {
		said := r.said(c)
		sort.Strings(said)
		fmt.Fprintf(&b, "%s #%d %s issue %s asks %d\n%s\ncomments:\n  %s\n\n", c.Repository, c.IssueNumber, c.Status, state(r.f, c.Repository, c.IssueNumber),
			r.asks(c.ID), c.Objective, strings.Join(said, "\n  "))
	}
	return b.String()
}

var digits = regexp.MustCompile(`/[0-9]+`)

// shape is a request's kind: method and path with its repository and numbers left out.
func shape(req *http.Request) string {
	p := digits.ReplaceAllString(req.URL.Path, "/N")
	p = regexp.MustCompile(`^/api/v1/repos/[^/]+/[^/]+`).ReplaceAllString(p, "")
	return req.Method + " " + p
}

// counter counts the requests of each shape and fails the n-th one of the shape it is set to.
type counter struct {
	mu    sync.Mutex
	seen  map[string]int
	shape string
	n     int
}

func (c *counter) fault(req *http.Request) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := shape(req)
	c.seen[k]++
	return k == c.shape && c.seen[k] == c.n
}

// Whichever single call of the freeze's whole life fails once, a store write or read or a Forgejo
// request, the watcher's later passes bring the cards to the state a run with no failure leaves: the same
// faces, issue states, comments and asks. The faults are the first, second, middle and last call of each
// store method and each kind of Forgejo request that the clean run made, run side by side on eight
// databases.
func TestAFreezeIsAsWhenEveryCallOfItsLifeCanFailOnce(t *testing.T) {
	clean := newRig(t, "sf/acme", "sf/other")
	cnt := &counter{seen: map[string]int{}}
	clean.fault.set(500, cnt.fault)
	clean.lifecycle()
	want := clean.snapshot()
	storeCalls := map[string]int{}
	clean.flaky.mu.Lock()
	for k, v := range clean.flaky.calls {
		storeCalls[k] = v
	}
	clean.flaky.mu.Unlock()
	requests := map[string]int{}
	for k, v := range cnt.seen {
		requests[k] = v
	}
	if got := len(clean.freezeCards("done")); got != 3 {
		t.Fatalf("the clean run left %d done cards, want 3: the first episode's two and the second's one of sf/acme\n%s", got, want)
	}
	if !strings.Contains(want, "The provider's limit has held the ") {
		t.Fatalf("the clean run's second freeze never asked:\n%s", want)
	}

	// the first episode's two cards held from the refusal at 22 min to the resume at 30 min, the second
	// episode's one from 1 h to 2 h: each face and each close comment says it
	for held, times := range map[string]int{"the freeze held 0h 08m": 4, "the freeze held 1h 00m": 2} {
		if n := strings.Count(want, held); n != times {
			t.Fatalf("the clean run says %q %d times, want %d:\n%s", held, n, times, want)
		}
	}

	pick := func(n int) []int {
		var out []int
		for _, k := range []int{1, 2, (n + 1) / 2, n} {
			if k >= 1 && k <= n && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
		return out
	}
	// a fault arms one failure on r and says, after the lifecycle, whether it was reached
	type fault struct {
		what string
		arm  func(r *rig) func() bool
	}
	var faults []fault
	for op, n := range storeCalls {
		for _, k := range pick(n) {
			faults = append(faults, fault{fmt.Sprintf("store %s call %d of %d", op, k, n), func(r *rig) func() bool {
				r.flaky.failAt(op, k)
				return func() bool { return r.flaky.fired > 0 }
			}})
		}
	}
	for kind, n := range requests {
		for _, k := range pick(n) {
			faults = append(faults, fault{fmt.Sprintf("forgejo %s request %d of %d", kind, k, n), func(r *rig) func() bool {
				c := &counter{seen: map[string]int{}, shape: kind, n: k}
				r.fault.set(500, c.fault)
				return func() bool { return c.seen[kind] >= k }
			}})
		}
	}
	work := make(chan fault, len(faults))
	for _, f := range faults {
		work <- f
	}
	close(work)

	var mu sync.Mutex
	var ran, fired int
	t.Run("faults", func(t *testing.T) {
		for db := range 8 {
			t.Run(fmt.Sprint("db", db), func(t *testing.T) {
				t.Parallel()
				s := factorydtest.Store(t, fmt.Sprint("freezefault", db))
				for f := range work {
					t.Run(f.what, func(t *testing.T) {
						schematest.Empty(t, fmt.Sprint("freezefault", db))
						r := rigOn(t, s, "sf/acme", "sf/other")
						hit := f.arm(r)
						r.lifecycle()
						mu.Lock()
						ran++
						if hit() {
							fired++
						}
						mu.Unlock()
						r.settle()
						if got := r.snapshot(); got != want {
							t.Errorf("%s: the cards after the fault differ from a run with none:\nwant\n%s\ngot\n%s", f.what, want, got)
						}
					})
				}
			})
		}
	})
	if fired*10 < ran*8 {
		t.Errorf("the fault was reached in %d of %d runs, want at least 80%%: the clean run's calls are not the faulted runs'", fired, ran)
	}
}
