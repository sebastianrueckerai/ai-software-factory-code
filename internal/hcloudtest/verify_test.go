package hcloudtest_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloudtest"
)

func client(c *hcloudtest.Cloud) *hcloud.Client {
	return &hcloud.Client{Token: hcloudtest.Token, BaseURL: c.URL, HTTP: http.DefaultClient}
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
