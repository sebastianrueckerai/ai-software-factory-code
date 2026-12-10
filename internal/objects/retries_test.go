package objects_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

// objectsRecordWaits swaps the retry wait for one that records each pause and
// then runs then, or returns nil.
func objectsRecordWaits(t *testing.T, then func(context.Context, time.Duration) error) *[]time.Duration {
	var mu sync.Mutex
	waits := &[]time.Duration{}
	old := kernel.RetryWait
	kernel.RetryWait = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		*waits = append(*waits, d)
		mu.Unlock()
		if then != nil {
			return then(ctx, d)
		}
		return nil
	}
	t.Cleanup(func() { kernel.RetryWait = old })
	return waits
}

func TestAServerErrorIsRetriedTwiceAfter200And800Milliseconds(t *testing.T) {
	for _, code := range []int{500, 502, 503, 504} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			store := objectstest.New(t)
			store.Put("k", []byte("body"))
			store.Fail(objectstest.Status(code), objectstest.Status(code))
			waits := objectsRecordWaits(t, nil)
			if got, err := objectsClient(store).Get(context.Background(), "k"); err != nil || string(got) != "body" {
				t.Fatalf("Get = (%q, %v), want (body, nil)", got, err)
			}
			if n := len(store.Requests()); n != 3 {
				t.Fatalf("requests = %d, want 3", n)
			}
			if want := []time.Duration{200 * time.Millisecond, 800 * time.Millisecond}; len(*waits) != 2 || (*waits)[0] != want[0] || (*waits)[1] != want[1] {
				t.Fatalf("waits = %v, want %v", *waits, want)
			}
		})
	}
}

func TestTheThirdServerErrorEndsTheCall(t *testing.T) {
	store := objectstest.New(t)
	store.Fail(objectstest.Status(503), objectstest.Status(503), objectstest.Status(503), objectstest.Status(200))
	objectsRecordWaits(t, nil)
	_, err := objectsClient(store).Get(context.Background(), "k")
	if err == nil || !strings.Contains(err.Error(), "status 503") || !strings.Contains(err.Error(), "GET k") {
		t.Fatalf("err = %v, want the 503 refusal naming GET k", err)
	}
	if n := len(store.Requests()); n != 3 {
		t.Fatalf("requests = %d, want 3", n)
	}
}

func TestAClientErrorIsNotRetried(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			store := objectstest.New(t)
			store.Fail(objectstest.Status(code))
			waits := objectsRecordWaits(t, nil)
			got, err := objectsClient(store).Get(context.Background(), "k")
			if code == http.StatusNotFound && (got != nil || err != nil) {
				t.Fatalf("Get = (%q, %v), want (nil, nil)", got, err)
			}
			if code == http.StatusForbidden && (err == nil || !strings.Contains(err.Error(), "status 403")) {
				t.Fatalf("err = %v, want the 403", err)
			}
			if len(store.Requests()) != 1 || len(*waits) != 0 {
				t.Fatalf("%d requests, %d waits; want 1, 0", len(store.Requests()), len(*waits))
			}
		})
	}
}

func TestADroppedConnectionAndACutBodyAreRetried(t *testing.T) {
	for name, fault := range map[string]objectstest.Fault{"dropped": objectstest.Drop(), "cut": objectstest.Truncate()} {
		t.Run(name, func(t *testing.T) {
			store := objectstest.New(t)
			store.Put("k", []byte("whole"))
			store.Fail(fault)
			waits := objectsRecordWaits(t, nil)
			if got, err := objectsClient(store).Get(context.Background(), "k"); err != nil || string(got) != "whole" {
				t.Fatalf("Get = (%q, %v), want (whole, nil)", got, err)
			}
			if len(store.Requests()) != 2 || len(*waits) != 1 {
				t.Fatalf("%d requests, %d waits; want 2, 1", len(store.Requests()), len(*waits))
			}
		})
	}
}

func TestAFailureAfterTheCallersContextEndedIsNotRetried(t *testing.T) {
	for name, fault := range map[string]func(cancel context.CancelFunc) objectstest.Fault{
		"no answer": func(cancel context.CancelFunc) objectstest.Fault {
			return func(_ http.ResponseWriter, r *http.Request) {
				cancel()
				<-r.Context().Done()
			}
		},
		"cut body": func(cancel context.CancelFunc) objectstest.Fault {
			return func(w http.ResponseWriter, r *http.Request) {
				cancel()
				objectstest.Truncate()(w, r)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := objectstest.New(t)
			store.Put("k", []byte("whole"))
			store.Fail(fault(cancel))
			waits := objectsRecordWaits(t, nil)
			if got, err := objectsClient(store).Get(ctx, "k"); err == nil {
				t.Fatalf("Get = %q after the caller's context ended, want an error", got)
			}
			if len(store.Requests()) != 1 || len(*waits) != 0 {
				t.Fatalf("%d requests, %d waits; want 1, 0", len(store.Requests()), len(*waits))
			}
		})
	}
}

func TestTheContextEndingDuringTheWaitEndsTheCall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := objectstest.New(t)
	store.Fail(objectstest.Status(500))
	objectsRecordWaits(t, func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	})
	if _, err := objectsClient(store).Get(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if n := len(store.Requests()); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestTheWaitsErrorEndsTheCall(t *testing.T) {
	boom := errors.New("wait refused")
	store := objectstest.New(t)
	store.Fail(objectstest.Status(503))
	objectsRecordWaits(t, func(context.Context, time.Duration) error { return boom })
	if _, err := objectsClient(store).Get(context.Background(), "k"); !errors.Is(err, boom) || len(store.Requests()) != 1 {
		t.Fatalf("err = %v, %d requests; want the wait's error after 1 request", err, len(store.Requests()))
	}
}

// The retry waits into the next second, so a request signed once and sent
// again would carry the first attempt's date.
func TestARetriedPutSendsTheBodyAgainSignedAnew(t *testing.T) {
	store := objectstest.New(t)
	store.Fail(objectstest.Status(500))
	objectsRecordWaits(t, func(context.Context, time.Duration) error {
		time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
		return nil
	})
	if err := objectsClient(store).Put(context.Background(), "k", []byte("payload")); err != nil {
		t.Fatal(err)
	}
	reqs := store.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	for i, r := range reqs {
		if string(r.Body) != "payload" || r.SignatureErr != nil {
			t.Errorf("attempt %d: body %q, signature %v; want payload, valid", i, r.Body, r.SignatureErr)
		}
	}
	if a, b := reqs[0].Header.Get("x-amz-date"), reqs[1].Header.Get("x-amz-date"); a == b {
		t.Errorf("x-amz-date repeated: %q", a)
	}
}
