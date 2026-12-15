package intake_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
