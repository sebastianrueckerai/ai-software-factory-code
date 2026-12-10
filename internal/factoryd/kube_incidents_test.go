package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func signozKernelServer(t *testing.T, logins *atomic.Int32, query func(w http.ResponseWriter, r *http.Request, n int32)) *SigNoz {
	t.Helper()
	var queries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/sessions/context":
			io.WriteString(w, `{"status":"success","data":{"orgs":[{"id":"org-1"}]}}`)
		case "POST /api/v2/sessions/email_password":
			n := logins.Add(1)
			io.WriteString(w, `{"status":"success","data":{"accessToken":"tok-`+string(rune('0'+n))+`"}}`)
		case "POST /api/v5/query_range":
			query(w, r, queries.Add(1))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	return &SigNoz{BaseURL: srv.URL, Email: "viewer@example.com", Password: "pw", HTTP: srv.Client()}
}

const kernelAnswer = `{"status":"success","data":{"type":"raw","data":{"results":[{"queryName":"A","nextCursor":"","rows":[
 {"timestamp":"2026-11-23T14:02:00.5Z","data":{"body":"[talos] Sending SIGKILL to cgroup {\"component\": \"controller-runtime\", \"cgroup\": \"/sys/fs/cgroup/kubepods/burstable/pod91adbc7d-6406-4a24-ac91-c1979b028d36\"}\n",
  "attributes_number":{"seq":711,"clock":6252819000},"resources_string":{"k8s.node.name":"sf-2"}}},
 {"timestamp":"2026-11-23T14:03:00Z","data":{"body":"[talos] eth0: renamed from tmpff297\n","attributes_number":{"seq":712},"resources_string":{"k8s.node.name":"sf-2"}}}
]}]}}}`

func TestSigNozKernelLinesQueriesTheWindow(t *testing.T) {
	to := time.Date(2026, 11, 23, 14, 5, 0, 0, time.UTC)
	from := to.Add(-KernelWindow)
	const kills = "resource.service.name = 'talos-kmsg' AND (body CONTAINS 'Sending SIGKILL to cgroup' OR body CONTAINS 'oom-kill:')"
	for name, tc := range map[string]struct{ uid, filter string }{
		"every pod":    {"", kills},
		"one pod":      {"91adbc7d-6406-4a24-ac91-c1979b028d36", kills + " AND body CONTAINS '91adbc7d-6406-4a24-ac91-c1979b028d36'"},
		"a static pod": {"95b8e1d73a17b344fb5a65306746a377", kills + " AND body CONTAINS '95b8e1d73a17b344fb5a65306746a377'"},
	} {
		t.Run(name, func(t *testing.T) {
			var logins atomic.Int32
			s := signozKernelServer(t, &logins, func(w http.ResponseWriter, r *http.Request, _ int32) {
				if r.Header.Get("Authorization") != "Bearer tok-1" {
					t.Errorf("authorization %q", r.Header.Get("Authorization"))
				}
				var body struct {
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
								Limit int
							}
						}
					} `json:"compositeQuery"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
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
				io.WriteString(w, kernelAnswer)
			})
			got, err := s.KernelLines(context.Background(), from, to, tc.uid)
			want := KernelKill{Source: "guard", Node: "sf-2", PodUID: "91adbc7d-6406-4a24-ac91-c1979b028d36", Seq: 711, At: time.Date(2026, 11, 23, 14, 2, 0, 500000000, time.UTC)}
			if err != nil || len(got) != 1 || got[0] != want {
				t.Fatalf("KernelLines = %+v, %v; want [%+v]", got, err, want)
			}
		})
	}
}

// A pod UID that is no Kubernetes UID never enters the query.
func TestSigNozKernelLinesRefusesAnyOtherUID(t *testing.T) {
	var logins atomic.Int32
	s := signozKernelServer(t, &logins, func(w http.ResponseWriter, r *http.Request, _ int32) {
		t.Errorf("a query was sent")
	})
	for _, uid := range []string{"x' OR body CONTAINS '", "91ADBC7D-6406-4A24-AC91-C1979B028D36", "91adbc7d-6406-4a24-ac91-c1979b028d3", "pod91adbc7d-6406-4a24-ac91-c1979b028d36"} {
		if _, err := s.KernelLines(context.Background(), time.Now().Add(-time.Minute), time.Now(), uid); err == nil {
			t.Errorf("uid %q: no refusal", uid)
		}
	}
}

func TestSigNozKernelLinesLogsInAgainAfter401(t *testing.T) {
	var logins atomic.Int32
	s := signozKernelServer(t, &logins, func(w http.ResponseWriter, r *http.Request, n int32) {
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok-2" {
			t.Errorf("second query sent %q", r.Header.Get("Authorization"))
		}
		io.WriteString(w, kernelAnswer)
	})
	now := time.Now()
	got, err := s.KernelLines(context.Background(), now.Add(-time.Minute), now, "")
	if err != nil || len(got) != 1 || logins.Load() != 2 {
		t.Fatalf("got %+v, %v after %d logins; want one kill after 2", got, err, logins.Load())
	}
}

func TestSigNozWaitGivesUpWhenItsContextEnds(t *testing.T) {
	var logins atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	s := signozKernelServer(t, &logins, func(w http.ResponseWriter, r *http.Request, _ int32) {
		close(started)
		<-release
		io.WriteString(w, kernelAnswer)
	})
	done := make(chan error, 1)
	go func() {
		_, err := s.KernelLines(context.Background(), time.Now().Add(-time.Minute), time.Now(), "")
		done <- err
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	begun := time.Now()
	_, err := s.FiringAlerts(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(begun) > 2*time.Second {
		t.Errorf("FiringAlerts = %v after %v; want its deadline, promptly", err, time.Since(begun))
	}
	close(release)
	if err := <-done; err != nil {
		t.Errorf("the holder: %v", err)
	}
}

// ErrorSpans counts the service's error spans of the window by name and
// status message in one scalar query, the most first.
func TestSigNozErrorSpansCountsTheWindowByOperation(t *testing.T) {
	to := time.Date(2026, 12, 9, 4, 28, 0, 0, time.UTC)
	from := to.Add(-20 * time.Minute)
	var logins atomic.Int32
	s := signozKernelServer(t, &logins, func(w http.ResponseWriter, r *http.Request, _ int32) {
		var body struct {
			Start, End     int64
			RequestType    string `json:"requestType"`
			CompositeQuery struct {
				Queries []struct {
					Type string `json:"type"`
					Spec struct {
						Signal       string
						Filter       struct{ Expression string }
						Aggregations []struct{ Expression string }
						GroupBy      []struct{ Name string }
					}
				}
			} `json:"compositeQuery"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		q := body.CompositeQuery.Queries
		if body.RequestType != "scalar" || len(q) != 1 || q[0].Type != "builder_query" || q[0].Spec.Signal != "traces" ||
			q[0].Spec.Filter.Expression != "service.name = 'factory-gateway' AND has_error = true" ||
			len(q[0].Spec.Aggregations) != 1 || q[0].Spec.Aggregations[0].Expression != "count()" ||
			len(q[0].Spec.GroupBy) != 2 || q[0].Spec.GroupBy[0].Name != "name" || q[0].Spec.GroupBy[1].Name != "status_message" {
			t.Errorf("query = %+v", body)
		}
		if body.Start != from.UnixMilli() || body.End != to.UnixMilli() {
			t.Errorf("window = %d..%d, want %d..%d", body.Start, body.End, from.UnixMilli(), to.UnixMilli())
		}
		io.WriteString(w, `{"status":"success","data":{"type":"scalar","data":{"results":[{"queryName":"A","columns":[
			{"name":"name","queryName":"A","columnType":"group"},{"name":"status_message","queryName":"A","columnType":"group"},
			{"name":"count()","queryName":"A","aggregationIndex":0,"columnType":"aggregation"}],
			"data":[["GET /healthz","",2],["POST /v1/chat/completions","upstream answered 502",41]]}]}}}`)
	})
	got, err := s.ErrorSpans(context.Background(), "factory-gateway", from, to)
	want := []ErrorSpans{{Name: "POST /v1/chat/completions", Status: "upstream answered 502", Count: 41}, {Name: "GET /healthz", Count: 2}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ErrorSpans = %+v, %v; want %+v", got, err, want)
	}
	if _, err := s.ErrorSpans(context.Background(), "x' OR true OR name = '", from, to); err == nil {
		t.Fatal("a service that is no DNS label entered the query")
	}
}
