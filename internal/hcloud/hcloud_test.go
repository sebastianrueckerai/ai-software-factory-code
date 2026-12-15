package hcloud_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *hcloud.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &hcloud.Client{Token: "tok", BaseURL: srv.URL, HTTP: srv.Client()}
}

// A created server carries the labels the collector keys on, its firewall
// and its IPv4, and the answer reads back its id and address.
func TestCreateServerSendsRequestAndDecodes(t *testing.T) {
	var got map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/servers" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("request = %s %s, auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"server":{"id":42,"name":"vm","status":"initializing","labels":{"factory":"ci"},
			"public_net":{"ipv4":{"id":7,"ip":"203.0.113.9"},"ipv6":null}},"action":{"id":1}}`)
	})
	s, err := c.CreateServer(context.Background(), hcloud.CreateServerRequest{
		Name: "vm", ServerType: "cx23", Location: "fsn1", Image: "debian-12", UserData: "#!/bin/bash",
		Labels:    map[string]string{"factory": "ci"},
		Firewalls: []hcloud.FirewallRef{{Firewall: 5}},
		PublicNet: &hcloud.PublicNet{EnableIPv4: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != 42 || s.IPv4() != "203.0.113.9" || s.Labels["factory"] != "ci" {
		t.Fatalf("server = %+v", s)
	}
	want := map[string]any{
		"name": "vm", "server_type": "cx23", "location": "fsn1", "image": "debian-12", "user_data": "#!/bin/bash",
		"labels":     map[string]any{"factory": "ci"},
		"firewalls":  []any{map[string]any{"firewall": float64(5)}},
		"public_net": map[string]any{"enable_ipv4": true, "enable_ipv6": false},
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Fatalf("body = %s, want %s", gb, wb)
	}
}

// A list walks every page with its selector, and a next_page that does not
// move forward is an error, not an endless loop. A volume's server and an
// address's assignee read as unset when null: the collector deletes an
// address no server holds.
func TestListsWalkEveryPage(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path + "?" + r.URL.Query().Get("page") {
		case "/servers?1":
			if sel := r.URL.Query().Get("label_selector"); sel != "factory=ci" {
				t.Errorf("label_selector = %q", sel)
			}
			io.WriteString(w, `{"servers":[{"id":1},{"id":2}],"meta":{"pagination":{"page":1,"next_page":2}}}`)
		case "/servers?2":
			io.WriteString(w, `{"servers":[{"id":3}],"meta":{"pagination":{"page":2,"next_page":null}}}`)
		case "/firewalls?1", "/firewalls?2":
			io.WriteString(w, `{"firewalls":[{"id":9}],"meta":{"pagination":{"page":1,"next_page":1}}}`)
		case "/volumes?1":
			io.WriteString(w, `{"volumes":[{"id":1,"server":null},{"id":2,"server":9}],"meta":{"pagination":{"next_page":null}}}`)
		case "/primary_ips?1":
			io.WriteString(w, `{"primary_ips":[{"id":5,"ip":"203.0.113.5","assignee_id":null},{"id":6,"ip":"203.0.113.6","assignee_id":9}],"meta":{"pagination":{"next_page":null}}}`)
		default:
			t.Errorf("unexpected %s", r.URL)
			io.WriteString(w, `{"meta":{"pagination":{"next_page":null}}}`)
		}
	})
	ctx := context.Background()
	servers, err := c.Servers(ctx, "factory=ci")
	if err != nil || len(servers) != 3 || servers[0].ID != 1 || servers[2].ID != 3 {
		t.Fatalf("servers = %+v, %v", servers, err)
	}
	if _, err := c.Firewalls(ctx, ""); err == nil {
		t.Fatal("want an error for a next_page that does not advance")
	}
	vols, err := c.Volumes(ctx, "")
	if err != nil || len(vols) != 2 || vols[0].Server != nil || vols[1].Server == nil || *vols[1].Server != 9 {
		t.Fatalf("volumes = %+v, %v", vols, err)
	}
	ips, err := c.PrimaryIPs(ctx, "")
	if err != nil || len(ips) != 2 || ips[0].AssigneeID != nil || ips[1].AssigneeID == nil || *ips[1].AssigneeID != 9 {
		t.Fatalf("primary ips = %+v, %v", ips, err)
	}
}

// A read of what is gone is ErrNotFound, a delete of what is gone is done,
// and a refusal carries its code, which the collector retries on.
func TestErrorsCarryCodeAndNotFound(t *testing.T) {
	status, code := http.StatusNotFound, "not_found"
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, `{"error":{"code":"`+code+`","message":"m"}}`)
	})
	ctx := context.Background()
	if _, err := c.Server(ctx, 1); !errors.Is(err, hcloud.ErrNotFound) {
		t.Fatalf("get missing server err = %v, want ErrNotFound", err)
	}
	for name, del := range map[string]func(context.Context, int64) error{
		"server": c.DeleteServer, "firewall": c.DeleteFirewall, "volume": c.DeleteVolume, "primary ip": c.DeletePrimaryIP,
	} {
		if err := del(ctx, 1); err != nil {
			t.Errorf("delete %s on 404: %v", name, err)
		}
	}
	status, code = http.StatusConflict, "resource_in_use"
	if err := c.DeleteFirewall(ctx, 1); !hcloud.IsCode(err, "resource_in_use") || errors.Is(err, hcloud.ErrNotFound) {
		t.Fatalf("err = %v, want resource_in_use", err)
	}
}

// A 429 waits what Retry-After says and is sent again with its body, at
// most three tries; a wait longer than a caller can afford is not waited.
func TestRateLimitedRequestsRetry(t *testing.T) {
	var bodies []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if len(bodies) < 3 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"firewall":{"id":9}}`)
	})
	fw, err := c.CreateFirewall(context.Background(), hcloud.CreateFirewallRequest{Name: "fw"})
	if err != nil || fw.ID != 9 {
		t.Fatalf("firewall = %+v, err = %v", fw, err)
	}
	if len(bodies) != 3 || bodies[0] != bodies[2] || bodies[0] == "" {
		t.Fatalf("bodies = %q, want the same body three times", bodies)
	}

	for after, want := range map[string]int{"0": 3, "3600": 1} {
		n := 0
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			n++
			w.Header().Set("Retry-After", after)
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"code":"rate_limit_exceeded","message":"slow down"}}`)
		})
		if _, err := c.Server(context.Background(), 1); !hcloud.IsCode(err, "rate_limit_exceeded") || n != want {
			t.Errorf("Retry-After %s: err %v after %d requests, want %d", after, err, n, want)
		}
	}
}
