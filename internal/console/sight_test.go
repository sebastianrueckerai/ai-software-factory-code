package console

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// flakyRepo answers the read of the code project's repository, a reader's
// sight of its board: 502 while fail holds, else 200 where shows and 404
// where not; asks counts the reads. Its fields are atomics, so a test
// flips them while a stream's handler reads them.
type flakyRepo struct {
	base  http.RoundTripper
	shows bool
	fail  atomic.Bool
	asks  atomic.Int64
}

func (f *flakyRepo) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path != "/api/v1/repos/sf/code" {
		return f.base.RoundTrip(r)
	}
	f.asks.Add(1)
	status := http.StatusNotFound
	switch {
	case f.fail.Load():
		status = http.StatusBadGateway
	case f.shows:
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

// readerRig is the members' rig with bob logged in, who writes demo and
// sees the code project only where Forgejo shows him its repository.
func readerRig(t *testing.T, shows bool) (*rig, *flakyRepo, *http.Cookie) {
	r := newRig(t)
	members(r)
	f := &flakyRepo{base: http.DefaultTransport, shows: shows}
	r.c.cfg.HTTP = &http.Client{Transport: f}
	ck, _ := memberLogin(t, r, "bob")
	return r, f, ck
}

// A stream connect whose sight check errors still follows the board without a page reload. A read
// that fails during the connect is asked again within a bound instead of answered 503, which closes
// the EventSource for good.
func TestAStreamConnectSurvivesAnErroredSightCheck(t *testing.T) {
	r, f, ck := readerRig(t, true)
	f.fail.Store(true)
	srv := httptest.NewServer(r.c)
	reqCtx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); srv.Close() }()
	type outcome struct {
		resp *http.Response
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"/projects/ai-software-factory-code/events/stream", nil)
		if err != nil {
			done <- outcome{err: err}
			return
		}
		req.AddCookie(ck)
		resp, err := srv.Client().Do(req)
		done <- outcome{resp: resp, err: err}
	}()
	time.Sleep(time.Second)
	f.fail.Store(false) // Forgejo answers again while the connect waits
	select {
	case o := <-done:
		if o.err != nil {
			t.Fatal(o.err)
		}
		defer o.resp.Body.Close()
		if o.resp.StatusCode != http.StatusOK {
			t.Fatalf("a connect whose sight check errored once = %d, want 200", o.resp.StatusCode)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the connect did not recover within the bound")
	}
}
