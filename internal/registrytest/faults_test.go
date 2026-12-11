package registrytest_test

import (
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registrytest"
)

func manifest(t *testing.T, r *registrytest.Registry, path string) int {
	t.Helper()
	code, _, _ := get(t, r.URL+path, map[string]string{
		"Authorization": "Bearer bearer-tok",
		"Accept":        "application/vnd.oci.image.index.v1+json",
	}, "", "")
	return code
}

func TestFailAnswersAPatternUntilUnhandleGivesItBack(t *testing.T) {
	r := registrytest.New(t)
	r.Put("sf/app/manifests/v1", "m")
	r.Fail("GET /v2/sf/", http.StatusBadGateway, `{"errors":[]}`)
	if code := manifest(t, r, "/v2/sf/app/manifests/v1"); code != 502 {
		t.Fatalf("failed: %d, want 502", code)
	}
	r.Unhandle("GET /v2/sf/")
	if code := manifest(t, r, "/v2/sf/app/manifests/v1"); code != 200 {
		t.Fatalf("after Unhandle: %d, want 200", code)
	}
}

func TestFailTimesFailsTheFirstRequestsOnly(t *testing.T) {
	r := registrytest.New(t)
	r.Put("sf/app/manifests/v1", "m")
	r.FailTimes("GET /v2/sf/app/manifests/v1", 2, http.StatusNotFound, "")
	var got []int
	for range 3 {
		got = append(got, manifest(t, r, "/v2/sf/app/manifests/v1"))
	}
	if got[0] != 404 || got[1] != 404 || got[2] != 200 {
		t.Fatalf("answers %v, want 404 404 200", got)
	}
}

func TestRequestsRecordEveryRequestInOrder(t *testing.T) {
	r := registrytest.New(t)
	r.Put("sf/app/manifests/v1", "m")
	r.Fail("GET /v2/sf/other/", http.StatusNotFound, "")
	get(t, r.URL+"/v2/token", nil, "puller", "pull-pw")
	manifest(t, r, "/v2/sf/app/manifests/v1")
	manifest(t, r, "/v2/sf/other/manifests/v1")
	want := []string{"GET /v2/token", "GET /v2/sf/app/manifests/v1", "GET /v2/sf/other/manifests/v1"}
	got := r.Requests()
	if len(got) != len(want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("request %d is %q, want %q", i, got[i], want[i])
		}
	}
}
