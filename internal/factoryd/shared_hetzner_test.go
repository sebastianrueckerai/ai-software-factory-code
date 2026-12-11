package factoryd

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
)

// fakeHetzner is an in-memory CI project.
type fakeHetzner struct {
	mu            sync.Mutex
	nextID        int64
	servers       map[int64]hcloud.Server
	firewalls     map[int64]hcloud.Firewall
	serverReqs    []hcloud.CreateServerRequest
	firewallReqs  []hcloud.CreateFirewallRequest
	calls         []string
	serverErr     error
	full          map[string]bool // CreateServer in these locations answers resource_unavailable
	fwInUseTimes  int             // DeleteFirewall answers resource_in_use this many times
	pricingCalled int
	pricingErr    error
}

func newFakeHetzner() *fakeHetzner {
	return &fakeHetzner{nextID: 100, servers: map[int64]hcloud.Server{}, firewalls: map[int64]hcloud.Firewall{}}
}

func (f *fakeHetzner) record(c string) { f.calls = append(f.calls, c) }

func (f *fakeHetzner) Pricing(ctx context.Context) (hcloud.Pricing, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pricingCalled++
	if f.pricingErr != nil {
		return hcloud.Pricing{}, f.pricingErr
	}
	var p hcloud.Pricing
	err := json.Unmarshal([]byte(`{"server_types":[{"name":"cx23","prices":[{"location":"fsn1","price_hourly":{"net":"0.0088"}},
			{"location":"nbg1","price_hourly":{"net":"0.0088"}},{"location":"hel1","price_hourly":{"net":"0.0090"}}]}],
		"primary_ips":[{"type":"ipv4","prices":[{"location":"fsn1","price_hourly":{"net":"0.0008"}},
			{"location":"nbg1","price_hourly":{"net":"0.0008"}},{"location":"hel1","price_hourly":{"net":"0.0009"}}]}]}`), &p)
	return p, err
}

func (f *fakeHetzner) CreateFirewall(ctx context.Context, r hcloud.CreateFirewallRequest) (hcloud.Firewall, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.firewallReqs = append(f.firewallReqs, r)
	fw := hcloud.Firewall{ID: f.nextID, Name: r.Name, Labels: r.Labels}
	f.firewalls[fw.ID] = fw
	f.record("create firewall/" + strconv.FormatInt(fw.ID, 10))
	return fw, nil
}

func (f *fakeHetzner) CreateServer(ctx context.Context, r hcloud.CreateServerRequest) (hcloud.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serverReqs = append(f.serverReqs, r)
	if f.serverErr != nil {
		return hcloud.Server{}, f.serverErr
	}
	if f.full[r.Location] {
		return hcloud.Server{}, &hcloud.APIError{Status: 412, Code: "resource_unavailable", Message: "error during placement"}
	}
	f.nextID++
	var s hcloud.Server
	if err := json.Unmarshal([]byte(`{"public_net":{"ipv4":{"ip":"203.0.113.`+strconv.FormatInt(f.nextID%250, 10)+`"}}}`), &s); err != nil {
		return s, err
	}
	s.ID, s.Name, s.Labels = f.nextID, r.Name, r.Labels
	f.servers[s.ID] = s
	f.record("create server/" + strconv.FormatInt(s.ID, 10))
	return s, nil
}

func matchSelector(labels map[string]string, sel string) bool {
	if sel == "" {
		return true
	}
	k, v, _ := strings.Cut(sel, "=")
	return labels[k] == v
}

func (f *fakeHetzner) Servers(ctx context.Context, sel string) ([]hcloud.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []hcloud.Server
	for _, s := range f.servers {
		if matchSelector(s.Labels, sel) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeHetzner) Server(ctx context.Context, id int64) (hcloud.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.servers[id]; ok {
		return s, nil
	}
	return hcloud.Server{}, &hcloud.APIError{Status: 404}
}

func (f *fakeHetzner) DeleteServer(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.servers, id)
	f.record("delete server/" + strconv.FormatInt(id, 10))
	return nil
}

func (f *fakeHetzner) Firewalls(ctx context.Context, sel string) ([]hcloud.Firewall, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []hcloud.Firewall
	for _, fw := range f.firewalls {
		if matchSelector(fw.Labels, sel) {
			out = append(out, fw)
		}
	}
	return out, nil
}

func (f *fakeHetzner) Firewall(ctx context.Context, id int64) (hcloud.Firewall, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fw, ok := f.firewalls[id]; ok {
		return fw, nil
	}
	return hcloud.Firewall{}, &hcloud.APIError{Status: 404}
}

func (f *fakeHetzner) DeleteFirewall(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fwInUseTimes > 0 {
		f.fwInUseTimes--
		f.record("in use firewall/" + strconv.FormatInt(id, 10))
		return &hcloud.APIError{Status: 409, Code: "resource_in_use"}
	}
	delete(f.firewalls, id)
	f.record("delete firewall/" + strconv.FormatInt(id, 10))
	return nil
}

// The CI project holds no volumes or loose addresses in these tests.
func (f *fakeHetzner) Volumes(ctx context.Context, sel string) ([]hcloud.Volume, error) {
	return nil, nil
}

func (f *fakeHetzner) Volume(ctx context.Context, id int64) (hcloud.Volume, error) {
	return hcloud.Volume{}, &hcloud.APIError{Status: 404}
}

func (f *fakeHetzner) DetachVolume(ctx context.Context, id int64) error { return nil }

func (f *fakeHetzner) DeleteVolume(ctx context.Context, id int64) error { return nil }

func (f *fakeHetzner) PrimaryIPs(ctx context.Context, sel string) ([]hcloud.PrimaryIP, error) {
	return nil, nil
}

func (f *fakeHetzner) DeletePrimaryIP(ctx context.Context, id int64) error { return nil }

var buildVMNow = time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)

func newTestBuildVMs(t *testing.T, max int) (*BuildVMs, *fakeHetzner, *cloudres.Memory) {
	t.Helper()
	hz, reg := newFakeHetzner(), cloudres.NewMemory()
	col := &cloudres.Collector{Project: "ci", Registry: reg, Provider: hz, RetryWait: time.Nanosecond, NodeIPs: []string{"198.51.100.1/32"}}
	b, err := NewBuildVMs(BuildVMConfig{Max: max, ServerType: "cx23", AllowedSources: []string{"198.51.100.1", "198.51.100.2/32"}, Lease: time.Hour}, hz, reg, col)
	if err != nil {
		t.Fatal(err)
	}
	b.now = func() time.Time { return buildVMNow }
	return b, hz, reg
}
