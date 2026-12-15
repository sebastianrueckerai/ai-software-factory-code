package objects_test

import (
	"context"
	"net/http"
	"slices"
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

// A 5xx, a dropped connection or a cut body is tried again after 200 and
// 800 ms, three tries in all; a refusal of the client's request is not.
func TestATransientFailureIsRetriedTwice(t *testing.T) {
	for name, tc := range map[string]struct {
		faults   []objectstest.Fault
		requests int
		ok       bool
	}{
		"500 then 502":            {[]objectstest.Fault{objectstest.Status(500), objectstest.Status(502)}, 3, true},
		"dropped then cut":        {[]objectstest.Fault{objectstest.Drop(), objectstest.Truncate()}, 3, true},
		"three 503s end the call": {[]objectstest.Fault{objectstest.Status(503), objectstest.Status(503), objectstest.Status(503)}, 3, false},
		"a 403 is not retried":    {[]objectstest.Fault{objectstest.Status(http.StatusForbidden)}, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			store := objectstest.New(t)
			store.Put("k", []byte("whole"))
			store.Fail(tc.faults...)
			waits := objectsRecordWaits(t, nil)
			got, err := objectsClient(store).Get(context.Background(), "k")
			if tc.ok && (err != nil || string(got) != "whole") {
				t.Fatalf("Get = (%q, %v), want (whole, nil)", got, err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("Get = %q, want the error", got)
			}
			if n := len(store.Requests()); n != tc.requests {
				t.Fatalf("requests = %d, want %d", n, tc.requests)
			}
			if want := []time.Duration{200 * time.Millisecond, 800 * time.Millisecond}[:tc.requests-1]; !slices.Equal(*waits, want) {
				t.Fatalf("waits = %v, want %v", *waits, want)
			}
		})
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
