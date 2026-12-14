package upkeep_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloudtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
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

// buildvmReads is how many requests of the route "METHOD path" hz received.
func buildvmReads(hz *hcloudtest.Cloud, route string) int {
	return strings.Count("\n"+strings.Join(hz.Calls(), "\n")+"\n", "\n"+route+"\n")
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

func TestABuildVMsCertificatesOutliveTheLeaseByAnHour(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	vm, err := rig.vms.Provision(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for name, pemBytes := range map[string][]byte{"ca": vm.PKI.CACert, "server": vm.PKI.ServerCert, "client": vm.PKI.ClientCert} {
		block, _ := pem.Decode(pemBytes)
		if block == nil {
			t.Fatalf("%s certificate is not PEM", name)
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		// lease 1h plus the hour of margin, valid from 5 minutes before the provision
		if got, want := c.NotAfter.Sub(c.NotBefore), 2*time.Hour+5*time.Minute; got != want {
			t.Errorf("%s certificate valid for %s, want %s", name, got, want)
		}
	}
}

func buildvmUserData(t *testing.T, rig *buildvmRig, vm factoryd.BuildVM) string {
	t.Helper()
	reqs := buildvmBodies[hcloud.CreateServerRequest](rig.hz, "POST /servers")
	if len(reqs) == 0 {
		t.Fatal("no server was created")
	}
	return reqs[0].UserData
}

func TestABuildVMsUserDataInstallsThePinnedBuildkitAndHoldsOnlyTheServerKey(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	vm, err := rig.vms.Provision(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ud := buildvmUserData(t, rig, vm)
	buildkit := pins.FileOf("buildkit")
	if buildkit.SHA256 == "" {
		t.Fatal("upstream-files.txt has no buildkit line for the VM to install")
	}
	p := vm.PKI
	for _, want := range []string{
		"echo \"" + buildkit.SHA256 + "  buildkit.tar.gz\" | sha256sum -c -",
		"curl -fsSL --retry 5 -o buildkit.tar.gz " + pins.StoreGeneric + "buildkit/" + buildkit.Version + "/" + buildkit.Name + "\n",
		"--addr tcp://0.0.0.0:1234 --tlscacert /etc/buildkit/ca.pem --tlscert /etc/buildkit/server-cert.pem --tlskey /etc/buildkit/server-key.pem --oci-worker-snapshotter=overlayfs",
		"bin/buildkit-runc",
		strings.TrimSpace(string(p.CACert)), strings.TrimSpace(string(p.ServerCert)), strings.TrimSpace(string(p.ServerKey)),
	} {
		if !strings.Contains(ud, want) {
			t.Errorf("user data lacks %q", want)
		}
	}
	if strings.Contains(ud, strings.TrimSpace(string(p.ClientKey))) || strings.Contains(ud, strings.TrimSpace(string(p.ClientCert))) {
		t.Error("user data carries the client pair")
	}
	if n := strings.Count(ud, "-----BEGIN"); n != 3 || strings.Count(ud, "-----BEGIN EC PRIVATE KEY") != 1 {
		t.Errorf("user data holds %d PEM blocks, want the CA, the server certificate and the server key", n)
	}
	if bash, err := exec.LookPath("bash"); err == nil {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(ud)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v: %s", err, out)
		}
	}
}

// Each upstream is denied by name in the connection's first bytes and by the
// exact bytes of its DNS query: every label length-prefixed, the root's zero
// byte after, written out here by hand.
func TestABuildVMsUserDataDeniesTheFileUpstreamsByNameAndByDNSQuery(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	vm, err := rig.vms.Provision(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ud := buildvmUserData(t, rig, vm)
	hosts := []string{"github.com", "nodejs.org", "code.forgejo.org", "www.postgresql.org"}
	wire := []string{
		`"|0667697468756203636f6d00|"`,
		`"|066e6f64656a73036f726700|"`,
		`"|04636f646507666f7267656a6f036f726700|"`,
		`"|037777770a706f737467726573716c036f726700|"`,
	}
	for _, want := range []string{
		"for host in " + strings.Join(hosts, " ") + "; do",
		"-m connbytes --connbytes 0:2048 --connbytes-mode bytes --connbytes-dir both",
		`-m string --string "$host" --algo bm -j REJECT --reject-with tcp-reset`,
		"for name in " + strings.Join(wire, " ") + "; do",
		`-m string --hex-string "$name" --algo bm -j REJECT`,
		"iptables -I OUTPUT 1 -p tcp --dport 853 -j REJECT",
	} {
		if !strings.Contains(ud, want) {
			t.Errorf("user data lacks %q", want)
		}
	}
	for _, host := range hosts {
		if strings.Contains(ud, "https://"+host+"/") {
			t.Errorf("user data reaches the upstream %s", host)
		}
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

// CI_BUILD_VM_SOURCES is a comma-separated list, spaces allowed.
func TestBuildVMsNormaliseSourcesToSingleAddressCIDRs(t *testing.T) {
	rig := newBuildvmRig(t, 2, func(c *factoryd.BuildVMConfig) {
		c.AllowedSources = strings.Split("198.51.100.1, 198.51.100.2/32", ",")
	})
	if _, err := rig.vms.Provision(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if got := buildvmBodies[hcloud.CreateFirewallRequest](rig.hz, "POST /firewalls")[0].Rules[0].SourceIPs; !reflect.DeepEqual(got, []string{"198.51.100.1/32", "198.51.100.2/32"}) {
		t.Fatalf("sources = %q", got)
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

// A location without capacity closes its server row and the create moves to
// the next; the row of the one that answers carries that location's price.
func TestProvisioningTriesTheNextLocationWhenOneHasNoCapacity(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	rig.hz.Fail("POST /servers", 412, "resource_unavailable", "no capacity in fsn1")
	rig.hz.Fail("POST /servers", 412, "resource_unavailable", "no capacity in nbg1")
	vm, err := rig.vms.Provision(context.Background(), 9)
	if err != nil {
		t.Fatal(err)
	}
	var locs []string
	for _, r := range buildvmBodies[hcloud.CreateServerRequest](rig.hz, "POST /servers") {
		locs = append(locs, r.Location)
	}
	if !reflect.DeepEqual(locs, []string{"fsn1", "nbg1", "hel1"}) || vm.IPv4 != "203.0.113.104" {
		t.Fatalf("creates in %v, vm %+v", locs, vm)
	}
	for id, want := range map[int64]string{2: cloudres.StateDeleted, 3: cloudres.StateDeleted, 4: cloudres.StateLive} {
		if r := buildvmRow(t, rig.reg, id); r.Kind != cloudres.KindServer || r.State != want {
			t.Fatalf("row %d = %+v, want a server row %s", id, r, want)
		}
	}
	// hel1 0.0091 plus its IPv4 0.0008
	if r := buildvmRow(t, rig.reg, 4); r.ProviderID != "102" || math.Abs(r.PricePerHourEUR-0.0099) > 1e-12 {
		t.Fatalf("hel1 server row = %+v, want provider 102 at 0.0099 EUR/h", r)
	}
}

func TestProvisioningFailsWithTheLastLocationsErrorAndFreesTheFirewall(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	for _, loc := range []string{"fsn1", "nbg1", "hel1"} {
		rig.hz.Fail("POST /servers", 412, "resource_unavailable", "no capacity in "+loc)
	}
	_, err := rig.vms.Provision(context.Background(), 9)
	if err == nil || errors.Is(err, factoryd.ErrNoBuildVMSlot) || !hcloud.IsCode(err, "resource_unavailable") {
		t.Fatalf("err = %v, want the resource_unavailable of the last location", err)
	}
	if got, want := buildvmChanges(rig.hz, 0), []string{"POST /firewalls", "POST /servers", "POST /servers", "POST /servers", "DELETE /firewalls/101"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if rows, _ := rig.reg.Open(context.Background(), "ci"); len(rows) != 0 {
		t.Fatalf("open rows = %+v", rows)
	}
}

func TestAServerErrorOtherThanCapacityDoesNotTryTheNextLocation(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	rig.hz.Fail("POST /servers", 500, "server_error", "down")
	if _, err := rig.vms.Provision(context.Background(), 9); err == nil {
		t.Fatal("want an error")
	}
	if n := buildvmReads(rig.hz, "POST /servers"); n != 1 {
		t.Fatalf("%d creates, want 1", n)
	}
}

func TestAnIPQuotaRefusalIsNoSlotAndReleasesTheFirewall(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	rig.hz.Fail("POST /servers", 403, "resource_limit_exceeded", "limit")
	ctx := context.Background()
	if _, err := rig.vms.Provision(ctx, 5); !errors.Is(err, factoryd.ErrNoBuildVMSlot) {
		t.Fatalf("err = %v, want ErrNoBuildVMSlot", err)
	}
	if got, want := buildvmChanges(rig.hz, 0), []string{"POST /firewalls", "POST /servers", "DELETE /firewalls/101"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if rows, _ := rig.reg.Open(ctx, "ci"); len(rows) != 0 {
		t.Fatalf("open rows = %+v", rows)
	}
	for id := int64(1); id <= 2; id++ {
		if r := buildvmRow(t, rig.reg, id); r.State != cloudres.StateDeleted || r.DeletedAt == nil {
			t.Fatalf("row %d = %+v", id, r)
		}
	}
}

func TestAServerWithoutAPublicIPv4FailsTheProvisionAndIsReleased(t *testing.T) {
	rig := newBuildvmRigWith(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		if r.Method == http.MethodPost && r.URL.Path == "/v1/servers" {
			var m map[string]any
			_ = json.Unmarshal(body, &m)
			m["server"].(map[string]any)["public_net"].(map[string]any)["ipv4"] = nil
			body, _ = json.Marshal(m)
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
	}, 2)
	ctx := context.Background()
	_, err := rig.vms.Provision(ctx, 5)
	if err == nil || !strings.Contains(err.Error(), "no public IPv4") {
		t.Fatalf("err = %v", err)
	}
	if got, want := buildvmChanges(rig.hz, 0), []string{"POST /firewalls", "POST /servers", "DELETE /servers/102", "DELETE /firewalls/101"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if rows, _ := rig.reg.Open(ctx, "ci"); len(rows) != 0 {
		t.Fatalf("open rows = %+v", rows)
	}
}

func TestReleasingDeletesTheServerFirstAndRetriesTheFirewallWhileInUse(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	ctx := context.Background()
	if _, err := rig.vms.Provision(ctx, 5); err != nil {
		t.Fatal(err)
	}
	other, err := rig.vms.Provision(ctx, 6)
	if err != nil {
		t.Fatal(err)
	}
	skip := len(rig.hz.Calls())
	rig.hz.Fail("DELETE /firewalls/{id}", 422, "resource_in_use", "in use")
	rig.hz.Fail("DELETE /firewalls/{id}", 422, "resource_in_use", "in use")
	if err := rig.vms.Release(ctx, 5); err != nil {
		t.Fatal(err)
	}
	want := []string{"DELETE /servers/102", "DELETE /firewalls/101", "DELETE /firewalls/101", "DELETE /firewalls/101"}
	if got := buildvmChanges(rig.hz, skip); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	rows, _ := rig.reg.Open(ctx, "ci")
	if len(rows) != 2 || rows[0].OwnerRef != "6" || rows[1].OwnerRef != "6" || other.IPv4 == "" {
		t.Fatalf("open rows = %+v", rows)
	}
	if err := rig.vms.Release(ctx, 5); err != nil {
		t.Fatalf("second release: %v", err)
	}
}

func TestReleasingFindsAServerCreatedBeforeItsIDWasRecordedByItsLabels(t *testing.T) {
	rig := newBuildvmRig(t, 2)
	ctx := context.Background()
	row, _ := rig.reg.Insert(ctx, cloudres.Resource{Project: "ci", Kind: cloudres.KindServer, OwnerRef: "9", LeaseExpires: time.Now().Add(time.Hour)})
	rig.hz.AddServer("orphan", row.Labels) // created; factoryd died before recording the id
	never, _ := rig.reg.Insert(ctx, cloudres.Resource{Project: "ci", Kind: cloudres.KindFirewall, OwnerRef: "9", LeaseExpires: time.Now().Add(time.Hour)})
	if err := rig.vms.Release(ctx, 9); err != nil {
		t.Fatal(err)
	}
	if got := buildvmChanges(rig.hz, 0); !reflect.DeepEqual(got, []string{"DELETE /servers/101"}) {
		t.Fatalf("calls = %v", got)
	}
	for _, id := range []int64{row.ID, never.ID} {
		if r := buildvmRow(t, rig.reg, id); r.State != cloudres.StateDeleted {
			t.Fatalf("row %d = %+v", id, r)
		}
	}
}

// The catalogue is read once an hour; a failed refresh keeps the last.
func TestThePriceCatalogueIsReadOnceAnHourAndAFailedRefreshKeepsTheLast(t *testing.T) {
	rig := newBuildvmRig(t, 1)
	buildvmBubble(t, func(t *testing.T) {
		ctx := context.Background()
		for job := int64(1); job <= 2; job++ {
			if _, err := rig.vms.Provision(ctx, job); err != nil {
				t.Fatal(err)
			}
			if err := rig.vms.Release(ctx, job); err != nil {
				t.Fatal(err)
			}
		}
		if n := buildvmReads(rig.hz, "GET /pricing"); n != 1 {
			t.Fatalf("pricing read %d times within the hour, want 1", n)
		}
		time.Sleep(time.Hour + time.Second)
		rig.hz.Fail("GET /pricing", 500, "server_error", "down")
		if _, err := rig.vms.Provision(ctx, 3); err != nil {
			t.Fatalf("provision with a failed refresh: %v", err)
		}
		if n := buildvmReads(rig.hz, "GET /pricing"); n != 2 {
			t.Fatalf("pricing read %d times, want a refresh after the hour", n)
		}
	})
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

type buildvmPoint struct {
	Count uint64
	Sum   float64
}

// buildvmPoints maps each attribute set ("k=v,k=v", sorted) of a histogram
// or a float sum to its count and sum.
func buildvmPoints(t *testing.T, reader *metric.ManualReader, name string) map[string]buildvmPoint {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]buildvmPoint{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					out[buildvmKey(dp.Attributes.ToSlice())] = buildvmPoint{dp.Count, dp.Sum}
				}
			case metricdata.Sum[float64]:
				for _, dp := range d.DataPoints {
					out[buildvmKey(dp.Attributes.ToSlice())] = buildvmPoint{1, dp.Value}
				}
			default:
				t.Fatalf("%s: unexpected %T", name, m.Data)
			}
		}
	}
	return out
}

// A closed build VM row yields its lifetime, its ready time and its cost:
// started hours times the row's hourly price (a cx23 with its IPv4,
// 0.0088 + 0.0008 = 0.0096 EUR an hour).
func TestAClosedBuildVMRowEmitsItsLifetimeReadyTimeAndCost(t *testing.T) {
	reader := metric.NewManualReader()
	m, err := telemetry.New(metric.NewMeterProvider(metric.WithReader(reader)).Meter("buildvm"))
	if err != nil {
		t.Fatal(err)
	}
	rig := newBuildvmRig(t, 2, func(c *factoryd.BuildVMConfig) { c.Metrics = m })
	buildvmBubble(t, func(t *testing.T) {
		rig.col.Deleted = rig.vms.Deleted
		ctx := context.Background()

		if _, err := rig.vms.Provision(ctx, 50); err != nil {
			t.Fatal(err)
		}
		// buildkitd answers 45 s after create; the job's own teardown comes
		// 7 minutes after create: one started hour
		time.Sleep(45 * time.Second)
		if err := rig.vms.SetReady(ctx, 50, time.Now()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(6*time.Minute + 15*time.Second)
		if err := rig.vms.Release(ctx, 50); err != nil {
			t.Fatal(err)
		}

		// the job dies with its VM before buildkitd answers: the collector
		// deletes it past its lease, 1 h 1 s after create, two started hours
		if _, err := rig.vms.Provision(ctx, 51); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour + time.Second)
		if err := rig.col.Collect(ctx); err != nil {
			t.Fatal(err)
		}
		// a ready time for a job whose rows are closed counts for nothing
		if err := rig.vms.SetReady(ctx, 50, time.Now()); err != nil {
			t.Fatal(err)
		}

		if got, want := buildvmPoints(t, reader, "factory.ci.buildvm.lifetime"), map[string]buildvmPoint{
			"deleted_by=teardown,server_type=cx23":  {1, 420},
			"deleted_by=collector,server_type=cx23": {1, 3601},
		}; !reflect.DeepEqual(got, want) {
			t.Fatalf("lifetimes %v, want %v", got, want)
		}
		if got, want := buildvmPoints(t, reader, "factory.ci.buildvm.ready"), map[string]buildvmPoint{
			"deleted_by=teardown,server_type=cx23": {1, 45},
		}; !reflect.DeepEqual(got, want) {
			t.Fatalf("ready %v, want %v", got, want)
		}
		costs := buildvmPoints(t, reader, "factory.ci.buildvm.cost")
		if len(costs) != 2 || math.Abs(costs["deleted_by=teardown,server_type=cx23"].Sum-0.0096) > 1e-12 ||
			math.Abs(costs["deleted_by=collector,server_type=cx23"].Sum-0.0192) > 1e-12 {
			t.Fatalf("costs %v", costs)
		}
	})
}

func buildvmKube(t *testing.T, s *kubetest.Server) *kube.InClusterKube {
	t.Helper()
	old := kube.SaDirForTest(s.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", s.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", s.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestACIJobIsDoneOnceItsNamespaceIsGone(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/api/v1/namespaces/factory-agents-ci-7", `{"metadata":{"labels":{"factory.ai/task":"ci-7"}}}`)
	done := factoryd.CIOwnerDone(buildvmKube(t, s))
	ctx := context.Background()
	if d, err := done(ctx, "7"); err != nil || d {
		t.Fatalf("job 7 = %v, %v, want live", d, err)
	}
	if d, err := done(ctx, "8"); err != nil || !d {
		t.Fatalf("job 8 = %v, %v, want done", d, err)
	}
	if _, err := done(ctx, "x"); err == nil {
		t.Fatal("want an error for a non-numeric owner")
	}
	s.Fail(kubetest.Status(500, "down"))
	if d, err := done(ctx, "7"); err == nil || d {
		t.Fatalf("with the cluster down = %v, %v, want an error and not done", d, err)
	}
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

func TestTheCISweepStopsAtAFailedListing(t *testing.T) {
	hz, _ := buildvmCISweepRig(t)
	hz.Fail("GET /servers", 500, "server_error", "down")
	err := factoryd.SweepCIMachines(context.Background(), buildvmClient(hz))
	if err == nil || !strings.Contains(err.Error(), "list servers") {
		t.Fatalf("err = %v", err)
	}
	if got := buildvmChanges(hz, 0); len(got) != 0 {
		t.Fatalf("calls after a failed listing = %v", got)
	}
}

func TestTheCISweepKeepsDeletingAfterAFailedDeleteAndReportsIt(t *testing.T) {
	hz, ids := buildvmCISweepRig(t)
	hz.Fail("DELETE /servers/{id}", 500, "server_error", "down")
	err := factoryd.SweepCIMachines(context.Background(), buildvmClient(hz))
	first, second := strconv.FormatInt(ids[0], 10), strconv.FormatInt(ids[1], 10)
	if err == nil || !strings.Contains(err.Error(), "delete server "+first) || strings.Contains(err.Error(), "server "+second) {
		t.Fatalf("err = %v", err)
	}
	if got := buildvmServerIDs(hz); !reflect.DeepEqual(got, []int64{ids[0], ids[2]}) {
		t.Fatalf("servers left = %v", got)
	}
}

func buildvmKey(attrs []attribute.KeyValue) string {
	parts := make([]string, len(attrs))
	for i, kv := range attrs {
		parts[i] = fmt.Sprintf("%s=%s", kv.Key, kv.Value.Emit())
	}
	return strings.Join(parts, ",")
}
