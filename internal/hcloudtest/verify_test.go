package hcloudtest_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloudtest"
)

func client(c *hcloudtest.Cloud) *hcloud.Client {
	return &hcloud.Client{Token: hcloudtest.Token, BaseURL: c.URL, HTTP: http.DefaultClient}
}

// Every request needs the project's bearer token; any other answers 401
// with the error object, code unauthorized.
func TestARequestWithoutTheTokenIsUnauthorized(t *testing.T) {
	c := hcloudtest.New(t)
	bad := &hcloud.Client{Token: "other", BaseURL: c.URL}
	_, err := bad.Servers(t.Context(), "")
	var ae *hcloud.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnauthorized || ae.Code != "unauthorized" {
		t.Fatalf("err = %v, want 401 unauthorized", err)
	}
	resp, err := http.Get(c.URL + "/servers")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body["error"]["code"] != "unauthorized" || body["error"]["message"] == "" {
		t.Fatalf("body = %v, %v; want the error object", body, err)
	}
}

// A list answers per_page items, 25 by default and 50 at most, with
// meta.pagination; the client walks every page.
func TestAListPagesWithItsMeta(t *testing.T) {
	c := hcloudtest.New(t)
	hc := client(c)
	for i := range 60 {
		if _, err := hc.CreateFirewall(t.Context(), hcloud.CreateFirewallRequest{Name: fmt.Sprintf("fw-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := hc.Firewalls(t.Context(), "")
	if err != nil || len(all) != 60 {
		t.Fatalf("firewalls = %d, %v; want 60 over two pages", len(all), err)
	}
	var pages []string
	for _, r := range c.Requests() {
		if r.Method == "GET" {
			pages = append(pages, r.Query["page"][0]+"/"+r.Query["per_page"][0])
		}
	}
	if !slices.Equal(pages, []string{"1/50", "2/50"}) {
		t.Fatalf("pages asked = %v", pages)
	}
	for q, want := range map[string]string{
		"":                  `{"page":1,"per_page":25,"previous_page":null,"next_page":2,"last_page":3,"total_entries":60}`,
		"?per_page=100":     `{"page":1,"per_page":50,"previous_page":null,"next_page":2,"last_page":2,"total_entries":60}`,
		"?page=3":           `{"page":3,"per_page":25,"previous_page":2,"next_page":null,"last_page":3,"total_entries":60}`,
		"?label_selector=x": `{"page":1,"per_page":25,"previous_page":null,"next_page":null,"last_page":1,"total_entries":0}`,
	} {
		req, _ := http.NewRequest("GET", c.URL+"/firewalls"+q, nil)
		req.Header.Set("Authorization", "Bearer "+hcloudtest.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var got struct {
			Meta struct {
				Pagination json.RawMessage `json:"pagination"`
			} `json:"meta"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		var a, b any
		_ = json.Unmarshal(got.Meta.Pagination, &a)
		_ = json.Unmarshal([]byte(want), &b)
		if fmt.Sprint(a) != fmt.Sprint(b) {
			t.Errorf("%s: pagination = %s, want %s", q, got.Meta.Pagination, want)
		}
	}
}

// A label selector's terms must all hold: k=v, k==v, k!=v, k, !k, k in
// (...) and k notin (...).
func TestALabelSelectorKeepsWhatMatchesEveryTerm(t *testing.T) {
	c := hcloudtest.New(t)
	hc := client(c)
	for name, labels := range map[string]map[string]string{
		"a": {"factory": "ci", "job": "1"},
		"b": {"factory": "ci", "job": "2"},
		"c": {"factory": "agents"},
		"d": {},
	} {
		if _, err := hc.CreateFirewall(t.Context(), hcloud.CreateFirewallRequest{Name: name, Labels: labels}); err != nil {
			t.Fatal(err)
		}
	}
	for sel, want := range map[string]string{
		"factory=ci":                 "a,b",
		"factory==ci,job=2":          "b",
		"factory!=ci":                "c,d",
		"job":                        "a,b",
		"!job":                       "c,d",
		"factory in (ci,agents)":     "a,b,c",
		"factory notin (ci),factory": "c",
		"job in (1, 2),factory=ci":   "a,b",
	} {
		got, err := hc.Firewalls(t.Context(), sel)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, f := range got {
			names = append(names, f.Name)
		}
		slices.Sort(names)
		if strings.Join(names, ",") != want {
			t.Errorf("%q = %v, want %s", sel, names, want)
		}
	}
	if _, err := hc.Firewalls(t.Context(), "job in 1"); !hcloud.IsCode(err, "invalid_input") {
		t.Fatalf("a set without parentheses: err = %v, want invalid_input", err)
	}
}

// A server's create gives it a primary IPv4 and applies its firewalls; a
// firewall applied to a server answers resource_in_use to its delete
// until the server is gone, and the server's delete takes its address.
// What is gone answers 404 not_found, which the client's deletes take as
// done.
func TestAServerHoldsItsFirewallAndItsAddressUntilItIsGone(t *testing.T) {
	c := hcloudtest.New(t)
	hc := client(c)
	ctx := t.Context()
	fw, err := hc.CreateFirewall(ctx, hcloud.CreateFirewallRequest{Name: "fw", Labels: map[string]string{"job": "7"},
		Rules: []hcloud.FirewallRule{{Direction: "in", Protocol: "tcp", Port: "1234", SourceIPs: []string{"198.51.100.1/32"}}}})
	if err != nil || fw.ID == 0 || len(fw.Rules) != 1 || fw.Labels["job"] != "7" {
		t.Fatalf("firewall = %+v, %v", fw, err)
	}
	srv, err := hc.CreateServer(ctx, hcloud.CreateServerRequest{Name: "vm", ServerType: "cx33", Location: "fsn1", Image: "debian-12",
		Firewalls: []hcloud.FirewallRef{{Firewall: fw.ID}}, PublicNet: &hcloud.PublicNet{EnableIPv4: true}})
	if err != nil || srv.IPv4() == "" {
		t.Fatalf("server = %+v, %v; want a public IPv4", srv, err)
	}
	if _, err := hc.CreateServer(ctx, hcloud.CreateServerRequest{Name: "vm", ServerType: "cx33", Image: "debian-12"}); !hcloud.IsCode(err, "uniqueness_error") {
		t.Fatalf("a second server named vm: %v, want uniqueness_error", err)
	}
	if _, err := hc.CreateServer(ctx, hcloud.CreateServerRequest{Name: "vm2", ServerType: "cx33", Image: "debian-12", Firewalls: []hcloud.FirewallRef{{Firewall: 1}}}); !errors.Is(err, hcloud.ErrNotFound) {
		t.Fatalf("a server with a missing firewall: %v, want not found", err)
	}
	ips, _ := hc.PrimaryIPs(ctx, "")
	if len(ips) != 1 || ips[0].AssigneeID == nil || *ips[0].AssigneeID != srv.ID || ips[0].IP != srv.IPv4() {
		t.Fatalf("primary ips = %+v, want the server's", ips)
	}
	if err := hc.DeleteFirewall(ctx, fw.ID); !hcloud.IsCode(err, "resource_in_use") {
		t.Fatalf("delete of an applied firewall: %v, want resource_in_use", err)
	}
	if err := hc.DeletePrimaryIP(ctx, ips[0].ID); !hcloud.IsCode(err, "resource_in_use") {
		t.Fatalf("delete of an assigned address: %v, want resource_in_use", err)
	}

	c.HoldDeletes(true)
	if err := hc.DeleteServer(ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := hc.Server(ctx, srv.ID); err != nil || got.Status != "deleting" {
		t.Fatalf("server while its delete runs = %+v, %v; want status deleting", got, err)
	}
	if err := hc.DeleteFirewall(ctx, fw.ID); !hcloud.IsCode(err, "resource_in_use") {
		t.Fatalf("delete of a firewall its deleting server holds: %v, want resource_in_use", err)
	}
	c.FinishDeletes()
	if _, err := hc.Server(ctx, srv.ID); !errors.Is(err, hcloud.ErrNotFound) {
		t.Fatalf("server after its delete: %v, want not found", err)
	}
	if ips, _ := hc.PrimaryIPs(ctx, ""); len(ips) != 0 {
		t.Fatalf("primary ips = %+v, want the server's gone with it", ips)
	}
	if err := hc.DeleteFirewall(ctx, fw.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := hc.Firewall(ctx, fw.ID); !errors.Is(err, hcloud.ErrNotFound) {
		t.Fatalf("firewall after its delete: %v, want not found", err)
	}
	if err := hc.DeleteServer(ctx, srv.ID); err != nil {
		t.Fatalf("a second delete: %v, want none, the client takes not_found as done", err)
	}
}

// An attached volume answers locked to its delete until it is detached;
// an unassigned address deletes.
func TestAVolumeDeletesOnceDetached(t *testing.T) {
	c := hcloudtest.New(t)
	hc := client(c)
	ctx := t.Context()
	id := c.AddVolume("v", 10, 5, map[string]string{"job": "1"})
	if v, err := hc.Volume(ctx, id); err != nil || v.Server == nil || *v.Server != 5 {
		t.Fatalf("volume = %+v, %v", v, err)
	}
	if err := hc.DeleteVolume(ctx, id); !hcloud.IsCode(err, "locked") {
		t.Fatalf("delete of an attached volume: %v, want locked", err)
	}
	if err := hc.DetachVolume(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := hc.DeleteVolume(ctx, id); err != nil {
		t.Fatal(err)
	}
	if vs, _ := hc.Volumes(ctx, "job=1"); len(vs) != 0 {
		t.Fatalf("volumes = %+v", vs)
	}
	ip := c.AddPrimaryIP(nil)
	if err := hc.DeletePrimaryIP(ctx, ip); err != nil {
		t.Fatal(err)
	}
}

// The catalogue prices cx33 and a primary IPv4 by location, and volumes.
func TestThePricingNamesItsCatalogue(t *testing.T) {
	c := hcloudtest.New(t)
	p, err := client(c).Pricing(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	srv, err1 := p.ServerHourlyNet("cx33", "nbg1")
	ip, err2 := p.PrimaryIPHourlyNet("ipv4", "hel1")
	vol, err3 := p.VolumeGBMonthNet()
	if err := errors.Join(err1, err2, err3); err != nil || srv != 0.0088 || ip != 0.0008 || vol != 0.044 {
		t.Fatalf("prices = %v %v %v, %v", srv, ip, vol, err)
	}
}

// A scripted fault answers the next request of its route once; a throttle
// answers 429 with Retry-After, which the client waits out.
func TestAFaultAnswersItsRouteOnce(t *testing.T) {
	c := hcloudtest.New(t)
	hc := client(c)
	ctx := t.Context()
	c.Fail("POST /servers", http.StatusForbidden, "resource_limit_exceeded", "Primary IP limit exceeded")
	req := hcloud.CreateServerRequest{Name: "vm", ServerType: "cx33", Image: "debian-12"}
	var ae *hcloud.APIError
	if _, err := hc.CreateServer(ctx, req); !errors.As(err, &ae) || ae.Status != 403 || ae.Code != "resource_limit_exceeded" || ae.Message != "Primary IP limit exceeded" {
		t.Fatalf("err = %v, want the fault", err)
	}
	if _, err := hc.CreateServer(ctx, req); err != nil {
		t.Fatalf("the next create: %v", err)
	}
	c.Fail("DELETE /firewalls/{id}", http.StatusInternalServerError, "server_error", "boom")
	if err := hc.DeleteFirewall(ctx, 999); !hcloud.IsCode(err, "server_error") {
		t.Fatalf("err = %v", err)
	}
	c.Throttle("GET /servers", "0")
	if got, err := hc.Servers(ctx, ""); err != nil || len(got) != 1 {
		t.Fatalf("servers after a throttle = %+v, %v; want the retry's answer", got, err)
	}
	if calls := c.Calls(); calls[len(calls)-1] != "GET /servers" || calls[len(calls)-2] != "GET /servers" {
		t.Fatalf("calls = %v, want the throttled list asked twice", calls)
	}
}
