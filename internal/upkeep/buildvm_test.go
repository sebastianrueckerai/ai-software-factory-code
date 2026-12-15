package upkeep_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloudtest"
)

type buildvmRig struct {
	vms *factoryd.BuildVMs
	hz  *hcloudtest.Cloud
	reg *cloudres.Memory
	col *cloudres.Collector
	api *hcloud.Client
}

func newBuildvmRig(t *testing.T, max int, mods ...func(*factoryd.BuildVMConfig)) *buildvmRig {
	t.Helper()
	return newBuildvmRigWith(t, nil, max, mods...)
}

// newBuildvmRigWith puts front before the project's every request, when it is not nil.
func newBuildvmRigWith(t *testing.T, front func(w http.ResponseWriter, r *http.Request, next http.Handler), max int, mods ...func(*factoryd.BuildVMConfig)) *buildvmRig {
	t.Helper()
	hz, reg := hcloudtest.New(t), cloudres.NewMemory()
	price := func(nets ...string) []any {
		var out []any
		for i, loc := range []string{"fsn1", "nbg1", "hel1"} {
			out = append(out, map[string]any{"location": loc, "price_hourly": map[string]string{"net": nets[min(i, len(nets)-1)]}})
		}
		return out
	}
	hz.Pricing = map[string]any{
		"currency":     "EUR",
		"server_types": []any{map[string]any{"name": "cx23", "prices": price("0.0088", "0.0090", "0.0091")}},
		"primary_ips":  []any{map[string]any{"type": "ipv4", "prices": price("0.0008")}},
	}
	if front != nil {
		hz.Intercept(t, front)
	}
	api := buildvmClient(hz)
	col := &cloudres.Collector{Project: "ci", Registry: reg, Provider: api, RetryWait: time.Nanosecond, NodeIPs: []string{"198.51.100.1/32"}}
	cfg := factoryd.BuildVMConfig{Max: max, ServerType: "cx23", AllowedSources: []string{"198.51.100.1", "198.51.100.2/32"}, Lease: time.Hour}
	for _, m := range mods {
		m(&cfg)
	}
	vms, err := factoryd.NewBuildVMs(cfg, api, reg, col)
	if err != nil {
		t.Fatal(err)
	}
	return &buildvmRig{vms: vms, hz: hz, reg: reg, col: col, api: api}
}

// buildvmClient reaches hz without kept connections: a connection kept
// across a synctest bubble's end would outlive it.
func buildvmClient(hz *hcloudtest.Cloud) *hcloud.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	return &hcloud.Client{Token: hcloudtest.Token, BaseURL: hz.URL, HTTP: &http.Client{Transport: tr}}
}

// buildvmChanges are the requests of hz after the first skip that change
// it, as "METHOD path".
func buildvmChanges(hz *hcloudtest.Cloud, skip int) []string {
	var out []string
	for _, c := range hz.Calls()[skip:] {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

// buildvmBodies are the bodies of the requests of the route "METHOD path".
func buildvmBodies[T any](hz *hcloudtest.Cloud, route string) []T {
	var out []T
	for _, r := range hz.Requests() {
		if r.Method+" "+r.Path == route {
			var v T
			_ = json.Unmarshal(r.Body, &v)
			out = append(out, v)
		}
	}
	return out
}

func buildvmServerIDs(hz *hcloudtest.Cloud) []int64 {
	var ids []int64
	for id := range hz.Servers() {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func buildvmBubble(t *testing.T, body func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, body)
}

func buildvmRow(t *testing.T, reg *cloudres.Memory, id int64) cloudres.Resource {
	t.Helper()
	r, ok := reg.Get(id)
	if !ok {
		t.Fatalf("row %d does not exist", id)
	}
	return r
}

func TestABuildVMsPKIAdmitsOnlyTheClientPairForTheVMName(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	vm, err := rig.vms.Provision(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	p := vm.PKI
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(p.CACert) {
		t.Fatal("CA does not parse")
	}
	serverPair, err := tls.X509KeyPair(p.ServerCert, p.ServerKey)
	if err != nil {
		t.Fatal(err)
	}
	clientPair, err := tls.X509KeyPair(p.ClientCert, p.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{serverPair}, ClientCAs: pool,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = c.Write([]byte("ok")) // completes the handshake, or fails it
			}()
		}
	}()
	dial := func(cfg *tls.Config) error {
		cfg.RootCAs, cfg.MinVersion = pool, tls.VersionTLS12
		c, err := tls.Dial("tcp", ln.Addr().String(), cfg)
		if err != nil {
			return err
		}
		defer c.Close()
		_, err = io.ReadAll(c)
		return err
	}
	if err := dial(&tls.Config{ServerName: "buildkitd", Certificates: []tls.Certificate{clientPair}}); err != nil {
		t.Fatalf("mTLS with the client pair: %v", err)
	}
	if err := dial(&tls.Config{ServerName: "buildkitd"}); err == nil {
		t.Fatal("a client without a certificate got through")
	}
	if err := dial(&tls.Config{ServerName: "other", Certificates: []tls.Certificate{clientPair}}); err == nil {
		t.Fatal("the server certificate verified for a name it does not carry")
	}
	if err := dial(&tls.Config{ServerName: "buildkitd", Certificates: []tls.Certificate{serverPair}}); err == nil {
		t.Fatal("the server pair was accepted as a client")
	}
}

func TestAProvisionedVMsFirewallAdmitsBuildkitdOnlyFromTheNodesAndEgressOnlyDNSAndWeb(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	if _, err := rig.vms.Provision(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	anywhere := []string{"0.0.0.0/0"}
	want := []hcloud.FirewallRule{
		{Direction: "in", Protocol: "tcp", Port: "1234", SourceIPs: []string{"198.51.100.1/32", "198.51.100.2/32"}},
		{Direction: "out", Protocol: "tcp", Port: "80", DestinationIPs: anywhere},
		{Direction: "out", Protocol: "tcp", Port: "443", DestinationIPs: anywhere},
		{Direction: "out", Protocol: "udp", Port: "53", DestinationIPs: anywhere},
		{Direction: "out", Protocol: "tcp", Port: "53", DestinationIPs: anywhere},
	}
	if got := buildvmBodies[hcloud.CreateFirewallRequest](rig.hz, "POST /firewalls")[0].Rules; !reflect.DeepEqual(got, want) {
		t.Fatalf("rules = %+v", got)
	}
}

func TestProvisioningRegistersTheServerRowBeforeCreatingItAndRecordsBothLive(t *testing.T) {
	var rig *buildvmRig
	var atCreate []cloudres.Resource
	rig = newBuildvmRigWith(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/servers" {
			atCreate, _ = rig.reg.Open(context.Background(), "ci")
		}
		next.ServeHTTP(w, r)
	}, 2)
	buildvmBubble(t, func(t *testing.T) {
		ctx := context.Background()
		vm, err := rig.vms.Provision(ctx, 77)
		if err != nil {
			t.Fatal(err)
		}
		if len(atCreate) != 2 || atCreate[0].Kind != cloudres.KindFirewall || atCreate[0].State != cloudres.StateLive ||
			atCreate[1].Kind != cloudres.KindServer || atCreate[1].State != cloudres.StateRequested {
			t.Fatalf("rows when the server was created = %+v", atCreate)
		}
		if vm.IPv4 != "203.0.113.104" {
			t.Fatalf("ipv4 = %q", vm.IPv4)
		}
		// the bubble's clock starts at 2000-01-01 00:00:00 UTC
		start := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
		lease := start.Add(time.Hour)
		fw, srv := buildvmRow(t, rig.reg, 1), buildvmRow(t, rig.reg, 2)
		if fw.Kind != cloudres.KindFirewall || fw.State != cloudres.StateLive || fw.ProviderID != "101" || fw.OwnerRef != "77" ||
			fw.Name != "ci-build-77-firewall-946684800" || !fw.LeaseExpires.Equal(lease) || fw.PricePerHourEUR != 0 {
			t.Fatalf("firewall row = %+v", fw)
		}
		// cx23 in fsn1 0.0088 plus its IPv4 0.0008
		if srv.Kind != cloudres.KindServer || srv.State != cloudres.StateLive || srv.ProviderID != "102" || srv.OwnerRef != "77" ||
			srv.Name != "ci-build-77-server-946684800" || !srv.LeaseExpires.Equal(lease) || math.Abs(srv.PricePerHourEUR-0.0096) > 1e-12 ||
			srv.Size != "cx23" {
			t.Fatalf("server row = %+v", srv)
		}
		req := buildvmBodies[hcloud.CreateServerRequest](rig.hz, "POST /servers")[0]
		if req.ServerType != "cx23" || req.Location != "fsn1" || req.Image != "debian-12" || req.Name != srv.Name ||
			!reflect.DeepEqual(req.Firewalls, []hcloud.FirewallRef{{Firewall: 101}}) ||
			!reflect.DeepEqual(req.PublicNet, &hcloud.PublicNet{EnableIPv4: true}) ||
			!reflect.DeepEqual(req.Labels, map[string]string{"factory": "ci", "job": "77", "resource": "2"}) {
			t.Fatalf("server request = %+v", req)
		}
		if !reflect.DeepEqual(buildvmBodies[hcloud.CreateFirewallRequest](rig.hz, "POST /firewalls")[0].Labels, map[string]string{"factory": "ci", "job": "77", "resource": "1"}) {
			t.Fatalf("firewall labels = %v", buildvmBodies[hcloud.CreateFirewallRequest](rig.hz, "POST /firewalls")[0].Labels)
		}
	})
}

func TestTheVMCapHoldsUntilAVMIsReleased(t *testing.T) {
	rig := newBuildvmRig(t, 1)
	ctx := context.Background()
	if _, err := rig.vms.Provision(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if free, err := rig.vms.FreeSlot(ctx); err != nil || free {
		t.Fatalf("slot = %v, %v with the cap reached", free, err)
	}
	calls := len(rig.hz.Calls())
	if _, err := rig.vms.Provision(ctx, 2); !errors.Is(err, factoryd.ErrNoBuildVMSlot) {
		t.Fatalf("err = %v, want ErrNoBuildVMSlot", err)
	}
	if got := rig.hz.Calls()[calls:]; len(got) != 0 {
		t.Fatalf("the capped provision called the API: %v", got)
	}
	if err := rig.vms.Release(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if free, err := rig.vms.FreeSlot(ctx); err != nil || !free {
		t.Fatalf("slot = %v, %v after the release", free, err)
	}
}

func TestAFailedProvisionPausesClaimsForAMinute(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	buildvmBubble(t, func(t *testing.T) {
		ctx := context.Background()
		rig.hz.Fail("GET /pricing", 500, "server_error", "down")
		if _, err := rig.vms.Provision(ctx, 1); err == nil {
			t.Fatal("want an error with the price catalogue down")
		}
		if free, _ := rig.vms.FreeSlot(ctx); free {
			t.Fatal("slot free right after the provider failed")
		}
		if _, err := rig.vms.Provision(ctx, 2); !errors.Is(err, factoryd.ErrNoBuildVMSlot) {
			t.Fatalf("err = %v, want ErrNoBuildVMSlot during the pause", err)
		}
		time.Sleep(59 * time.Second)
		if free, _ := rig.vms.FreeSlot(ctx); free {
			t.Fatal("slot free before the minute is over")
		}
		time.Sleep(time.Second)
		if free, _ := rig.vms.FreeSlot(ctx); !free {
			t.Fatal("slot still paused after the minute")
		}
	})
}

// buildvmCISweepRig holds two CI machines and an agent machine; ids are theirs in that order.
func buildvmCISweepRig(t *testing.T) (hz *hcloudtest.Cloud, ids [3]int64) {
	t.Helper()
	hz = hcloudtest.New(t)
	ids[0] = hz.AddServer("ci-11", map[string]string{"factory": "ci"})
	ids[1] = hz.AddServer("ci-12", map[string]string{"factory": "ci"})
	ids[2] = hz.AddServer("agent", map[string]string{"factory": "agent"}) // the selector excludes it
	return hz, ids
}

// The shutdown's sweep lists with factory=ci and deletes every machine it finds.
func TestTheCISweepDeletesEveryMachineLabelledCIAndNoOther(t *testing.T) {
	hz, ids := buildvmCISweepRig(t)
	if err := factoryd.SweepCIMachines(context.Background(), buildvmClient(hz)); err != nil {
		t.Fatal(err)
	}
	reqs := hz.Requests()
	if reqs[0].Method != "GET" || reqs[0].Path != "/servers" || !reflect.DeepEqual(reqs[0].Query["label_selector"], []string{"factory=ci"}) || factoryd.CISweepLabelSelector != "factory=ci" {
		t.Fatalf("first request = %+v", reqs[0])
	}
	if got := buildvmServerIDs(hz); !reflect.DeepEqual(got, []int64{ids[2]}) {
		t.Fatalf("servers left = %v, want only the agent machine", got)
	}
	if got, want := buildvmChanges(hz, 0), []string{"DELETE /servers/" + strconv.FormatInt(ids[0], 10), "DELETE /servers/" + strconv.FormatInt(ids[1], 10)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}
