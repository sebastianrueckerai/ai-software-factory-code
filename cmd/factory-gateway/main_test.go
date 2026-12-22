package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// drainServer serves h on a local port with the calls context drainCalls
// cancels, and answers the server, its cancel and its URL.
func drainServer(t *testing.T, h http.HandlerFunc) (*http.Server, context.CancelFunc, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	calls, endCalls := context.WithCancel(context.Background())
	server := &http.Server{Handler: h, BaseContext: func(net.Listener) context.Context { return calls }}
	go server.Serve(l) // #nosec G104 -- ends with ErrServerClosed at the test's shutdown
	return server, endCalls, "http://" + l.Addr().String()
}

// A roll lets a slow call in flight finish within the drain: its caller
// gets the whole answer, and the shutdown returns only after the call
// ended.
func TestDrainLetsACallInFlightFinish(t *testing.T) {
	started := make(chan struct{})
	var finished atomic.Bool
	server, endCalls, url := drainServer(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(300 * time.Millisecond)
		io.WriteString(w, "answer") // #nosec G104 -- the test reads it back
		finished.Store(true)
	})
	got := make(chan string, 1)
	go func() {
		res, err := http.Get(url)
		if err != nil {
			got <- err.Error()
			return
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		got <- string(b)
	}()
	<-started
	drainCalls(server, endCalls, callDrain, callSettle)
	if !finished.Load() {
		t.Fatal("the shutdown returned while the call ran")
	}
	if s := <-got; s != "answer" {
		t.Fatalf("the caller got %q, want the whole answer", s)
	}
	if _, err := http.Get(url); err == nil {
		t.Fatal("the drained server took a new call")
	}
}

// A gateway with no call in flight ends at once, whatever the drain.
func TestDrainWithNoCallInFlightEndsAtOnce(t *testing.T) {
	server, endCalls, _ := drainServer(t, func(http.ResponseWriter, *http.Request) {})
	begin := time.Now()
	drainCalls(server, endCalls, callDrain, callSettle)
	if d := time.Since(begin); d > time.Second {
		t.Fatalf("the shutdown took %s, want it at once", d)
	}
}

// The pod's grace period covers the drain of a loop session's model call
// (65536 output tokens at 48 a second and 19 s, 1384 s), the settling
// (10 s) and the telemetry's flush (5 s), or the kubelet kills the gateway
// while a call it lets run still streams.
func TestTheGracePeriodCoversTheDrain(t *testing.T) {
	if callDrain != 1384*time.Second {
		t.Fatalf("callDrain is %s, want 1384 s", callDrain)
	}
	data, err := os.ReadFile("../../k8s/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	grace := -1
	for {
		var doc struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     struct {
				Template struct {
					Spec struct {
						Grace int `yaml:"terminationGracePeriodSeconds"`
					}
				}
			}
		}
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if doc.Kind == "Deployment" && doc.Metadata.Name == "factory-gateway" {
			grace = doc.Spec.Template.Spec.Grace
		}
	}
	if want := int((callDrain + callSettle + telemetryFlush).Seconds()); grace < want {
		t.Fatalf("factory-gateway's terminationGracePeriodSeconds is %d, want %d at least", grace, want)
	}
}

// A call still running when the drain ends is cancelled, and its handler
// finishes its bookkeeping (the gateway books the hold and audits the
// call) before the shutdown returns, not after the process is gone.
func TestDrainCancelsACallPastItAndLetsItSettle(t *testing.T) {
	started := make(chan struct{})
	var settled atomic.Bool
	server, endCalls, url := drainServer(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		time.Sleep(50 * time.Millisecond) // the hold's release and the audit row
		settled.Store(true)
	})
	go http.Get(url) // #nosec G104 G107 -- the call is cut by design
	<-started
	begin := time.Now()
	drainCalls(server, endCalls, 100*time.Millisecond, 2*time.Second)
	if !settled.Load() {
		t.Fatal("the shutdown returned before the cut call settled")
	}
	if d := time.Since(begin); d > time.Second {
		t.Fatalf("the shutdown took %s, want the drain plus the settling only", d)
	}
}

// While the database is unreachable, the store wait retries instead of
// fatal on the first error: a failover or a node flap made the gateway
// crash-loop for a transient fault. A SIGTERM (a roll) ends the wait.
func TestOpenStoreWaitRetriesUntilTheWaitPasses(t *testing.T) {
	start := time.Now()
	if _, err := openStoreWait(context.Background(), "postgres://postgres@127.0.0.1:1/postgres", 400*time.Millisecond, 100*time.Millisecond); err == nil {
		t.Fatal("openStoreWait on a closed port: err = nil, want the dial error")
	}
	if took := time.Since(start); took < 400*time.Millisecond {
		t.Fatalf("openStoreWait gave up after %s, want retries past the 400 ms wait", took)
	}
}
