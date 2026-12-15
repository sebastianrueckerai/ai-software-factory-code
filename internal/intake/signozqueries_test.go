package intake_test

import (
	"context"
	"encoding/json"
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
