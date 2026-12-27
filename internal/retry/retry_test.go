package retry_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
)

var errDown = errors.New("down")

func always(error) bool { return true }

// The waits double from 1 s to 4 s, and the last one is cut to end at 10 s:
// tries at 0, 1, 3, 7 and 10 s.
func TestDoBacksOffUntilItsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var at []time.Duration
		err := retry.Do(t.Context(), retry.Waits{By: began.Add(10 * time.Second), First: time.Second, Most: 4 * time.Second}, always, func() error {
			at = append(at, time.Since(began))
			return errDown
		})
		want := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 10 * time.Second}
		if !errors.Is(err, errDown) || !slices.Equal(at, want) {
			t.Fatalf("Do = %v with tries at %v, want the last error and tries at %v", err, at, want)
		}
	})
}

func TestDoStopsAtSuccessAtARefusedErrorAndAtItsContextsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		waits := retry.Waits{By: time.Now().Add(time.Minute), First: time.Second, Most: time.Second}
		tries := 0
		if err := retry.Do(t.Context(), waits, always, func() error {
			if tries++; tries < 3 {
				return errDown
			}
			return nil
		}); err != nil || tries != 3 {
			t.Fatalf("Do = %v after %d tries, want success at the third", err, tries)
		}
		tries = 0
		if err := retry.Do(t.Context(), waits, func(error) bool { return false }, func() error { tries++; return errDown }); !errors.Is(err, errDown) || tries != 1 {
			t.Fatalf("Do = %v after %d tries, want the refused error at the first", err, tries)
		}
		tries = 0
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		if err := retry.Do(ctx, waits, always, func() error { tries++; return errDown }); !errors.Is(err, errDown) || tries != 2 {
			t.Fatalf("Do = %v after %d tries, want the last error after the tries at 0 and 1 s", err, tries)
		}
	})
}

func TestUnsentIsARefusedConnectionAlone(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if _, err := http.Get("http://" + ln.Addr().String()); !retry.Unsent(err) {
		t.Errorf("Unsent(%v) = false, want true: nothing listens there", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer srv.Close()
	if _, err := http.Get(srv.URL); err == nil || retry.Unsent(err) {
		t.Errorf("Unsent(%v) = true, want false: the server took the request and cut it", err)
	}
}
