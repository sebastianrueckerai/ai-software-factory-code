package hcloudtest_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloudtest"
)

// A request passes the interceptor to the project, and the interceptor
// sees the project's answer before the client does: here it takes the
// IPv4 off a created server.
func TestAnInterceptorChangesWhatTheProjectAnswered(t *testing.T) {
	c := hcloudtest.New(t)
	var seen []string
	c.Intercept(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/servers" {
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Error(err)
		}
		body["server"].(map[string]any)["public_net"].(map[string]any)["ipv4"] = nil
		w.WriteHeader(rec.Code)
		_ = json.NewEncoder(w).Encode(body)
	})
	s, err := client(c).CreateServer(t.Context(), hcloud.CreateServerRequest{Name: "a", ServerType: "cx33", Image: "debian-12", Location: "fsn1"})
	if err != nil || s.Name != "a" || s.IPv4() != "" {
		t.Fatalf("server = %+v, %v; want a without an IPv4", s, err)
	}
	if got, err := client(c).Servers(t.Context(), ""); err != nil || len(got) != 1 || got[0].IPv4() == "" {
		t.Fatalf("listed = %+v, %v; want the project's own server with its IPv4", got, err)
	}
	if want := []string{"POST /v1/servers", "GET /v1/servers"}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("seen = %v, want %v", seen, want)
	}
	if got := c.Calls(); !reflect.DeepEqual(got, []string{"POST /servers", "GET /servers"}) {
		t.Fatalf("project calls = %v", got)
	}
}

// An interceptor that answers itself keeps the request from the project.
func TestAnInterceptorMayAnswerWithoutTheProject(t *testing.T) {
	c := hcloudtest.New(t)
	c.Intercept(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) { w.WriteHeader(http.StatusTeapot) })
	_, err := client(c).Servers(t.Context(), "")
	var ae *hcloud.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusTeapot || len(c.Calls()) != 0 {
		t.Fatalf("err = %v, calls = %v; want an error and no call reaching the project", err, c.Calls())
	}
}

// AddServer's server lists with its labels and its IPv4, and its delete
// takes the IPv4 with it.
func TestAnAddedServerListsByItsLabelsAndTakesItsAddressWithIt(t *testing.T) {
	c := hcloudtest.New(t)
	id := c.AddServer("seed", map[string]string{"factory": "ci"})
	c.AddServer("other", map[string]string{"factory": "agent"})
	hc := client(c)
	got, err := hc.Servers(t.Context(), "factory=ci")
	if err != nil || len(got) != 1 || got[0].ID != id || got[0].Name != "seed" || got[0].IPv4() == "" {
		t.Fatalf("servers = %+v, %v", got, err)
	}
	if ips, _ := hc.PrimaryIPs(t.Context(), ""); len(ips) != 2 {
		t.Fatalf("%d primary IPs, want one per server", len(ips))
	}
	if err := hc.DeleteServer(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if ips, _ := hc.PrimaryIPs(t.Context(), ""); len(ips) != 1 {
		t.Fatalf("%d primary IPs after the delete, want 1", len(ips))
	}
	if want := map[int64]string{id + 2: "other running"}; !reflect.DeepEqual(c.Servers(), want) {
		t.Fatalf("servers = %v, want %v", c.Servers(), want)
	}
}
