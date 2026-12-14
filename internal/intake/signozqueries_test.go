package intake_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

// signozClient is the SigNoz client of the account of sz.
func signozClient(sz *signoztest.Server) *factoryd.SigNoz {
	return &factoryd.SigNoz{BaseURL: sz.URL, Email: sz.Email, Password: sz.Password}
}

// signozQuery is the one builder query of a query_range body.
type signozQuery struct {
	SchemaVersion  string `json:"schemaVersion"`
	Start, End     int64
	RequestType    string `json:"requestType"`
	CompositeQuery struct {
		Queries []struct {
			Type string `json:"type"`
			Spec struct {
				Name, Signal string
				Filter       struct{ Expression string }
				Order        []struct {
					Key       struct{ Name string }
					Direction string
				}
				Aggregations []struct{ Expression string }
				GroupBy      []struct{ Name string }
				Limit        int
			}
		}
	} `json:"compositeQuery"`
}

// signozQueries are the query_range bodies sz received, with their bearers.
func signozQueries(t *testing.T, sz *signoztest.Server) (qs []signozQuery, auths []string) {
	t.Helper()
	for _, r := range sz.Requests() {
		if r.Method+" "+r.Path != "POST /api/v5/query_range" {
			continue
		}
		var q signozQuery
		if err := json.Unmarshal(r.Body, &q); err != nil {
			t.Fatal(err)
		}
		qs, auths = append(qs, q), append(auths, r.Auth)
	}
	return qs, auths
}

const signozKills = "resource.service.name = 'talos-kmsg' AND (body CONTAINS 'Sending SIGKILL to cgroup' OR body CONTAINS 'oom-kill:')"

// signozKillLine is the guard's kill line of pod 91adbc7d-… on sf-2.
const signozKillLine = `[talos] Sending SIGKILL to cgroup {"component": "controller-runtime", "cgroup": "/sys/fs/cgroup/kubepods/burstable/pod91adbc7d-6406-4a24-ac91-c1979b028d36"}` + "\n"

// The kernel lines are one raw log query of the window, the kill filter
// and, for one pod, its UID; the kill lines of the answer come back parsed,
// any other line dropped.
func TestKernelLinesQueryTheWindowAndKeepTheKills(t *testing.T) {
	to := time.Date(2026, 11, 23, 14, 5, 0, 0, time.UTC)
	from := to.Add(-kube.KernelWindow)
	for name, tc := range map[string]struct{ uid, filter string }{
		"every pod":    {"", signozKills},
		"one pod":      {"91adbc7d-6406-4a24-ac91-c1979b028d36", signozKills + " AND body CONTAINS '91adbc7d-6406-4a24-ac91-c1979b028d36'"},
		"a static pod": {"95b8e1d73a17b344fb5a65306746a377", signozKills + " AND body CONTAINS '95b8e1d73a17b344fb5a65306746a377'"},
	} {
		t.Run(name, func(t *testing.T) {
			sz := signoztest.New(t)
			sz.AddLogs(signoztest.LogRow{Timestamp: time.Date(2026, 11, 23, 14, 2, 0, 500000000, time.UTC), Body: signozKillLine, Node: "sf-2", Seq: 711},
				signoztest.LogRow{Timestamp: time.Date(2026, 11, 23, 14, 3, 0, 0, time.UTC), Body: "[talos] eth0: renamed from tmpff297\n", Node: "sf-2", Seq: 712})
			got, err := signozClient(sz).KernelLines(context.Background(), from, to, tc.uid)
			want := kube.KernelKill{Source: "guard", Node: "sf-2", PodUID: "91adbc7d-6406-4a24-ac91-c1979b028d36", Seq: 711, At: time.Date(2026, 11, 23, 14, 2, 0, 500000000, time.UTC)}
			if err != nil || len(got) != 1 || got[0] != want {
				t.Fatalf("KernelLines = %+v, %v; want [%+v]", got, err, want)
			}
			qs, auths := signozQueries(t, sz)
			if len(qs) != 1 || auths[0] != "Bearer jwt-1" {
				t.Fatalf("queries %+v with %v, want one with the first login's bearer", qs, auths)
			}
			body := qs[0]
			q := body.CompositeQuery.Queries
			if body.SchemaVersion != "v1" || body.RequestType != "raw" || len(q) != 1 || q[0].Type != "builder_query" ||
				q[0].Spec.Name != "A" || q[0].Spec.Signal != "logs" || q[0].Spec.Filter.Expression != tc.filter || q[0].Spec.Limit != 1000 ||
				len(q[0].Spec.Order) != 2 || q[0].Spec.Order[0].Key.Name != "timestamp" || q[0].Spec.Order[1].Key.Name != "id" ||
				q[0].Spec.Order[0].Direction != "asc" || q[0].Spec.Order[1].Direction != "asc" {
				t.Errorf("query = %+v", body)
			}
			if body.Start != from.UnixMilli() || body.End != to.UnixMilli() {
				t.Errorf("window = %d..%d, want %d..%d", body.Start, body.End, from.UnixMilli(), to.UnixMilli())
			}
		})
	}
}

// A pod UID that is no Kubernetes UID never enters a query.
func TestKernelLinesRefuseAnyOtherUID(t *testing.T) {
	sz := signoztest.New(t)
	c := signozClient(sz)
	for _, uid := range []string{"x' OR body CONTAINS '", "91ADBC7D-6406-4A24-AC91-C1979B028D36", "91adbc7d-6406-4a24-ac91-c1979b028d3", "pod91adbc7d-6406-4a24-ac91-c1979b028d36"} {
		if _, err := c.KernelLines(context.Background(), time.Now().Add(-time.Minute), time.Now(), uid); err == nil {
			t.Errorf("uid %q: no refusal", uid)
		}
	}
	if qs, _ := signozQueries(t, sz); len(qs) != 0 {
		t.Fatalf("%d queries sent", len(qs))
	}
}

// A query answered 401 logs in once more and is sent again with the new
// bearer; an answer that is no 200 or no JSON is an error.
func TestKernelLinesLogInAgainAfterA401(t *testing.T) {
	sz := signoztest.New(t)
	at := time.Date(2026, 11, 23, 14, 2, 0, 0, time.UTC)
	sz.AddLogs(signoztest.LogRow{Timestamp: at, Body: signozKillLine, Node: "sf-2", Seq: 711})
	c := signozClient(sz)
	if _, err := c.KernelLines(context.Background(), at.Add(-time.Minute), at.Add(time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	sz.Expire()
	got, err := c.KernelLines(context.Background(), at.Add(-time.Minute), at.Add(time.Minute), "")
	if err != nil || len(got) != 1 || sz.Logins() != 2 {
		t.Fatalf("got %+v, %v after %d logins; want one kill after 2", got, err, sz.Logins())
	}
	if _, auths := signozQueries(t, sz); !slices.Equal(auths, []string{"Bearer jwt-1", "Bearer jwt-1", "Bearer jwt-2"}) {
		t.Fatalf("bearers %v, want the expired one once and then the new one", auths)
	}
	sz.Fail(signoztest.Status(http.StatusBadGateway, "down"), signoztest.Status(http.StatusOK, "not json"))
	for i := range 2 {
		if _, err := c.KernelLines(context.Background(), at.Add(-time.Minute), at.Add(time.Minute), ""); err == nil {
			t.Errorf("fault %d: no error", i)
		}
	}
}

// The client holds one request at a time: a read that waits for the slot
// gives up when its context ends, and the holder's read completes.
func TestASigNozReadGivesUpWaitingWhenItsContextEnds(t *testing.T) {
	sz := signoztest.New(t)
	c := signozClient(sz)
	if _, err := c.FiringAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	sz.Fail(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.Write([]byte(`{"status":"success","data":{"data":{"results":[]}}}`))
	})
	done := make(chan error, 1)
	go func() {
		_, err := c.KernelLines(context.Background(), time.Now().Add(-time.Minute), time.Now(), "")
		done <- err
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	waited := make(chan error, 1)
	go func() {
		_, err := c.FiringAlerts(ctx)
		waited <- err
	}()
	cancel()
	if err := <-waited; !errors.Is(err, context.Canceled) {
		t.Errorf("FiringAlerts = %v, want its context's end", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Errorf("the holder: %v", err)
	}
	if _, err := c.ErrorSpans(ctx, "factory-gateway", time.Now().Add(-time.Minute), time.Now()); !errors.Is(err, context.Canceled) {
		t.Errorf("ErrorSpans on an ended context = %v", err)
	}
}

// ErrorSpans counts the service's error spans of the window by name and
// status message in one scalar query, the most first; a service that is no
// DNS label never enters a query.
func TestErrorSpansCountTheWindowByOperation(t *testing.T) {
	to := time.Date(2026, 12, 9, 4, 28, 0, 0, time.UTC)
	from := to.Add(-20 * time.Minute)
	sz := signoztest.New(t)
	sz.SetSpans("factory-gateway", signoztest.Spans{Name: "GET /healthz", Count: 2},
		signoztest.Spans{Name: "POST /v1/chat/completions", Status: "upstream answered 502", Count: 41})
	c := signozClient(sz)
	got, err := c.ErrorSpans(context.Background(), "factory-gateway", from, to)
	want := []factoryd.ErrorSpans{{Name: "POST /v1/chat/completions", Status: "upstream answered 502", Count: 41}, {Name: "GET /healthz", Count: 2}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ErrorSpans = %+v, %v; want %+v", got, err, want)
	}
	qs, _ := signozQueries(t, sz)
	if len(qs) != 1 {
		t.Fatalf("%d queries, want 1", len(qs))
	}
	body, q := qs[0], qs[0].CompositeQuery.Queries
	if body.RequestType != "scalar" || len(q) != 1 || q[0].Type != "builder_query" || q[0].Spec.Signal != "traces" ||
		q[0].Spec.Filter.Expression != "service.name = 'factory-gateway' AND has_error = true" ||
		len(q[0].Spec.Aggregations) != 1 || q[0].Spec.Aggregations[0].Expression != "count()" ||
		len(q[0].Spec.GroupBy) != 2 || q[0].Spec.GroupBy[0].Name != "name" || q[0].Spec.GroupBy[1].Name != "status_message" {
		t.Errorf("query = %+v", body)
	}
	if body.Start != from.UnixMilli() || body.End != to.UnixMilli() {
		t.Errorf("window = %d..%d, want %d..%d", body.Start, body.End, from.UnixMilli(), to.UnixMilli())
	}
	if _, err := c.ErrorSpans(context.Background(), "x' OR true OR name = '", from, to); err == nil {
		t.Fatal("a service that is no DNS label entered the query")
	}
	if qs, _ := signozQueries(t, sz); len(qs) != 1 {
		t.Fatalf("%d queries after the refusal, want still 1", len(qs))
	}
}
