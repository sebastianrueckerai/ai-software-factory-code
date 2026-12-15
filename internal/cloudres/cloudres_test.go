package cloudres

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
)

// fakeProvider is an in-memory Hetzner project.
type fakeProvider struct {
	mu        sync.Mutex
	servers   map[int64]hcloud.Server
	firewalls map[int64]hcloud.Firewall
	volumes   map[int64]hcloud.Volume
	ips       map[int64]hcloud.PrimaryIP
	deleted   []string
	listLag   map[int64]bool // server ids missing from listings but present on GET

	// With clk set, every call takes callTook on it and a server delete
	// completes deleteTook after its call: until then the server exists,
	// holds its volumes and refuses their detach (locked), as Hetzner's.
	clk        *clock
	callTook   time.Duration
	deleteTook time.Duration
	goneAt     map[int64]time.Time
	calledAt   map[string]time.Time // delete calls by "kind/id"
	// detachRefusal answers a detach from a deleting server; nil = locked
	detachRefusal *hcloud.APIError
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{servers: map[int64]hcloud.Server{}, firewalls: map[int64]hcloud.Firewall{},
		volumes: map[int64]hcloud.Volume{}, ips: map[int64]hcloud.PrimaryIP{},
		listLag: map[int64]bool{}, goneAt: map[int64]time.Time{}, calledAt: map[string]time.Time{}}
}

// call models one API call's latency and completes due server deletes.
func (f *fakeProvider) call() {
	if f.clk == nil {
		return
	}
	f.clk.t = f.clk.t.Add(f.callTook)
	for id, at := range f.goneAt {
		if !f.clk.t.Before(at) {
			f.removeServer(id)
			delete(f.goneAt, id)
		}
	}
}

func (f *fakeProvider) did(name string) {
	f.deleted = append(f.deleted, name)
	if f.clk != nil {
		f.calledAt[name] = f.clk.t
	}
}

func (f *fakeProvider) Servers(ctx context.Context, sel string) ([]hcloud.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	var out []hcloud.Server
	for id, s := range f.servers {
		if !f.listLag[id] && selects(sel, s.Labels) {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b hcloud.Server) int { return cmp.Compare(a.ID, b.ID) }) // the API lists by id
	return out, nil
}

func (f *fakeProvider) Server(ctx context.Context, id int64) (hcloud.Server, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	s, ok := f.servers[id]
	if !ok {
		return s, &hcloud.APIError{Status: 404, Code: "not_found"}
	}
	return s, nil
}

// DeleteServer detaches the server's volumes and deletes the primary IPs
// assigned to it, as Hetzner does (auto_delete).
func (f *fakeProvider) DeleteServer(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	f.did("server/" + itoa(id))
	if f.deleteTook > 0 {
		f.goneAt[id] = f.clk.t.Add(f.deleteTook)
		return nil
	}
	f.removeServer(id)
	return nil
}

func (f *fakeProvider) removeServer(id int64) {
	delete(f.servers, id)
	for vid, v := range f.volumes {
		if v.Server != nil && *v.Server == id {
			v.Server = nil
			f.volumes[vid] = v
		}
	}
	for ipID, ip := range f.ips {
		if ip.AssigneeID != nil && *ip.AssigneeID == id {
			delete(f.ips, ipID)
		}
	}
}

func (f *fakeProvider) Volumes(ctx context.Context, sel string) ([]hcloud.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	var out []hcloud.Volume
	for _, v := range f.volumes {
		if selects(sel, v.Labels) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b hcloud.Volume) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fakeProvider) Volume(ctx context.Context, id int64) (hcloud.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	v, ok := f.volumes[id]
	if !ok {
		return v, &hcloud.APIError{Status: 404, Code: "not_found"}
	}
	return v, nil
}

func (f *fakeProvider) DetachVolume(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	v := f.volumes[id]
	if v.Server != nil {
		if _, deleting := f.goneAt[*v.Server]; deleting {
			if f.detachRefusal != nil {
				return f.detachRefusal
			}
			return &hcloud.APIError{Status: 423, Code: "locked"}
		}
	}
	v.Server = nil
	f.volumes[id] = v
	f.deleted = append(f.deleted, "detach/"+itoa(id))
	return nil
}

func (f *fakeProvider) DeleteVolume(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	if v, ok := f.volumes[id]; ok && v.Server != nil {
		return &hcloud.APIError{Status: 423, Code: "locked"}
	}
	delete(f.volumes, id)
	f.did("volume/" + itoa(id))
	return nil
}

func (f *fakeProvider) PrimaryIPs(ctx context.Context, sel string) ([]hcloud.PrimaryIP, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	out := slices.Collect(maps.Values(f.ips))
	slices.SortFunc(out, func(a, b hcloud.PrimaryIP) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fakeProvider) DeletePrimaryIP(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	delete(f.ips, id)
	f.did("primary_ip/" + itoa(id))
	return nil
}

func (f *fakeProvider) Firewalls(ctx context.Context, sel string) ([]hcloud.Firewall, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	var out []hcloud.Firewall
	for _, fw := range f.firewalls {
		if selects(sel, fw.Labels) {
			out = append(out, fw)
		}
	}
	slices.SortFunc(out, func(a, b hcloud.Firewall) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fakeProvider) Firewall(ctx context.Context, id int64) (hcloud.Firewall, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	fw, ok := f.firewalls[id]
	if !ok {
		return fw, &hcloud.APIError{Status: 404, Code: "not_found"}
	}
	return fw, nil
}

func (f *fakeProvider) DeleteFirewall(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call()
	delete(f.firewalls, id)
	f.did("firewall/" + itoa(id))
	return nil
}

// selects is a label selector of the one form the code sends: k=v.
func selects(sel string, labels map[string]string) bool {
	if sel == "" {
		return true
	}
	k, v, _ := strings.Cut(sel, "=")
	return labels[k] == v
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

var t0 = time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)

type harness struct {
	reg  *Memory
	prov *fakeProvider
	clk  *clock
	done map[string]bool
	col  *Collector
}

func newHarness() *harness {
	h := &harness{reg: NewMemory(), prov: newFakeProvider(), clk: &clock{t: t0}, done: map[string]bool{}}
	h.reg.Now = h.clk.now
	h.col = &Collector{Project: "ci", Registry: h.reg, Provider: h.prov, Now: h.clk.now, NodeIPs: testNodeIPs, RetryWait: time.Millisecond,
		OwnerDone: func(ctx context.Context, owner string) (bool, error) { return h.done[owner], nil }}
	return h
}

// create mimics the owner's create path: row first, then the provider
// resource carrying the row's labels, then the provider id.
func (h *harness) create(t *testing.T, kind, owner string, providerID int64, lease time.Duration) Resource {
	t.Helper()
	r, err := h.reg.Insert(context.Background(), Resource{Project: "ci", Kind: kind, Name: kind + "-" + owner,
		OwnerRef: owner, LeaseExpires: h.clk.t.Add(lease), Labels: map[string]string{"job": owner}})
	if err != nil {
		t.Fatal(err)
	}
	switch kind {
	case KindServer:
		h.prov.servers[providerID] = hcloud.Server{ID: providerID, Labels: r.Labels}
	case KindFirewall:
		h.prov.firewalls[providerID] = hcloud.Firewall{ID: providerID, Labels: r.Labels}
	case KindVolume:
		h.prov.volumes[providerID] = hcloud.Volume{ID: providerID, Labels: r.Labels}
	}
	if _, err := h.reg.SetLive(context.Background(), r.ID, itoa(providerID)); err != nil {
		t.Fatal(err)
	}
	r, _ = h.reg.Get(r.ID)
	return r
}

func (h *harness) state(t *testing.T, id int64) string {
	t.Helper()
	r, ok := h.reg.Get(id)
	if !ok {
		t.Fatalf("row %d missing", id)
	}
	return r.State
}

func testStateMachine(t *testing.T, reg Registry) {
	ctx := context.Background()
	insert := func() int64 {
		r, err := reg.Insert(ctx, Resource{Project: "ci", Kind: KindServer, Name: "s", OwnerRef: "1", LeaseExpires: t0})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	step := func(id int64, to string, want bool) {
		t.Helper()
		var got bool
		var err error
		if to == StateLive {
			got, err = reg.SetLive(ctx, id, "99")
		} else {
			got, err = reg.Transition(ctx, id, to)
		}
		if err != nil || got != want {
			t.Fatalf("row %d -> %s = %v, %v, want %v", id, to, got, err, want)
		}
	}

	a := insert() // the normal life: requested, live, deleting, deleted
	step(a, StateDeleted, true)
	step(a, StateLive, false)
	step(a, StateDeleting, false)
	step(a, StateDeleted, false)

	b := insert()
	step(b, StateLive, true)
	step(b, StateLive, false)
	step(b, StateDeleted, false) // a live resource is deleted through deleting
	step(b, StateDeleting, true)
	step(b, StateDeleting, false)
	step(b, StateDeleted, true)
	step(b, StateVanished, false)

	c := insert()
	step(c, StateLive, true)
	step(c, StateVanished, true)
	step(c, StateDeleting, false)

	if _, err := reg.Transition(ctx, c, "bogus"); err == nil {
		t.Fatal("want an error for an unknown state")
	}
	open, err := reg.Open(ctx, "ci")
	if err != nil || len(open) != 0 {
		t.Fatalf("open = %+v, %v, want none", open, err)
	}
	d := insert()
	step(d, StateLive, true)
	open, err = reg.OpenByOwner(ctx, "ci", "1")
	if err != nil || len(open) != 1 || open[0].ID != d || open[0].ProviderID != "99" || open[0].State != StateLive {
		t.Fatalf("open by owner = %+v, %v", open, err)
	}
	if other, _ := reg.OpenByOwner(ctx, "agent", "1"); len(other) != 0 {
		t.Fatalf("other project sees %+v", other)
	}
}

// The registry's states only move forward, on PG and on the Memory fake
// other packages' tests run on.
func TestRegistryStateMachine(t *testing.T) {
	t.Run("memory", func(t *testing.T) { testStateMachine(t, NewMemory()) })
	t.Run("postgres", func(t *testing.T) {
		db := agentDB(t)
		ctx := context.Background()
		reg := PG{DB: db}
		testStateMachine(t, reg)

		r, err := reg.Insert(ctx, Resource{Project: "ci", Kind: KindFirewall, Name: "fw", OwnerRef: "8",
			PricePerHourEUR: 0.0096, LeaseExpires: t0, Labels: map[string]string{"job": "8"}})
		if err != nil {
			t.Fatal(err)
		}
		got, ok, err := reg.Get(ctx, r.ID)
		if err != nil || !ok {
			t.Fatalf("get = %v, %v", ok, err)
		}
		if got.Labels["resource"] != itoa(r.ID) || got.Labels["factory"] != "ci" || got.Labels["job"] != "8" ||
			got.PricePerHourEUR != 0.0096 || !got.LeaseExpires.Equal(t0) || got.State != StateRequested || got.DeletedAt != nil {
			t.Fatalf("row = %+v", got)
		}
		if _, err := reg.Transition(ctx, r.ID, StateDeleted); err != nil {
			t.Fatal(err)
		}
		if got, _, _ = reg.Get(ctx, r.ID); got.DeletedAt == nil {
			t.Fatal("deleted_at not stamped")
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO cloud_resources (project, kind, name, owner_ref, lease_expires) VALUES ('other', 'server', 'x', '1', now())`); err == nil {
			t.Fatal("want the project check to refuse 'other'")
		}
	})
}

var testNodeIPs = []string{"198.51.100.10/32", "198.51.100.11/32"}

// A pass whose token opens the cluster's or another project's resources
// deletes nothing, not even what it would otherwise collect.
func TestCollectRefusesAPassOverTheWrongProject(t *testing.T) {
	foreign := map[string]string{"factory": "agent", "resource": "7"}
	for name, wrong := range map[string]func(h *harness){
		"a server on a node's IPv4": func(h *harness) {
			h.prov.servers[900] = serverAt(900, "198.51.100.10", map[string]string{"factory": "ci"})
		},
		"a server of another project":   func(h *harness) { h.prov.servers[900] = serverAt(900, "203.0.113.9", foreign) },
		"a firewall of another project": func(h *harness) { h.prov.firewalls[900] = hcloud.Firewall{ID: 900, Labels: foreign} },
		"a volume of another project":   func(h *harness) { h.prov.volumes[900] = hcloud.Volume{ID: 900, Labels: foreign} },
		"an address on a node":          func(h *harness) { h.prov.ips[900] = hcloud.PrimaryIP{ID: 900, IP: "198.51.100.11"} },
		"an address of another project": func(h *harness) {
			h.prov.ips[900] = hcloud.PrimaryIP{ID: 900, IP: "203.0.113.9", Labels: map[string]string{"factory": "agent"}}
		},
		"no node IPs to compare with": func(h *harness) { h.col.NodeIPs = nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness()
			wrong(h)
			h.prov.servers[300] = serverAt(300, "203.0.113.30", nil)        // hand-made: would be deleted
			h.prov.ips[901] = hcloud.PrimaryIP{ID: 901, IP: "203.0.113.10"} // loose: would be deleted
			expired := h.create(t, KindServer, "5", 301, time.Minute)
			ips := len(h.prov.ips)
			h.clk.t = t0.Add(time.Hour)
			if err := h.col.Collect(context.Background()); err == nil {
				t.Fatal("want the pass refused")
			}
			if len(h.prov.deleted) != 0 || len(h.prov.ips) != ips || h.state(t, expired.ID) != StateLive {
				t.Fatalf("deleted %v, addresses %v, expired row %s; want nothing touched", h.prov.deleted, h.prov.ips, h.state(t, expired.ID))
			}
		})
	}
}

// One pass over a mixed project deletes what ended or nobody knows, and keeps
// every resource still in use or not yet readable.
func TestCollectPass(t *testing.T) {
	ctx := context.Background()
	h := newHarness()
	h.col.OwnerDone = func(ctx context.Context, owner string) (bool, error) {
		if owner == "unreadable" {
			return false, errors.New("forgejo down")
		}
		return h.done[owner], nil
	}
	h.done["done"] = true
	insert := func(r Resource) Resource {
		r.Project, r.Kind = "ci", KindServer
		r, _ = h.reg.Insert(ctx, r)
		return r
	}

	leased := h.create(t, KindServer, "running", 101, time.Hour)
	finished := h.create(t, KindServer, "done", 102, time.Hour)
	expired := h.create(t, KindServer, "running", 103, time.Minute)
	unreadable := h.create(t, KindServer, "unreadable", 104, time.Hour)
	gone := h.create(t, KindServer, "running", 105, time.Hour)
	delete(h.prov.servers, 105)
	lagging := h.create(t, KindServer, "running", 106, time.Hour)
	h.prov.listLag[106] = true
	standing := insert(Resource{OwnerRef: "done", LeaseExpires: t0.Add(time.Minute), Lifetime: LifetimeStanding})
	h.prov.servers[107] = hcloud.Server{ID: 107, Labels: standing.Labels}
	h.reg.SetLive(ctx, standing.ID, "107")
	released := insert(Resource{OwnerRef: "done", LeaseExpires: t0.Add(time.Minute), Lifetime: LifetimeStanding, ReleasedBy: "sebastian"})
	h.prov.servers[108] = hcloud.Server{ID: 108, Labels: released.Labels}
	h.reg.SetLive(ctx, released.ID, "108")
	neverMade := insert(Resource{OwnerRef: "running", LeaseExpires: t0.Add(time.Hour)})
	late := insert(Resource{OwnerRef: "running", LeaseExpires: t0.Add(time.Hour)})
	h.reg.Transition(ctx, late.ID, StateDeleted)
	h.prov.servers[109] = hcloud.Server{ID: 109, Labels: late.Labels} // landed after its row was closed
	h.clk.t = t0.Add(5 * time.Minute)
	inFlight := insert(Resource{OwnerRef: "running", LeaseExpires: t0.Add(time.Hour)})
	byLabel := insert(Resource{OwnerRef: "running", LeaseExpires: t0.Add(time.Hour)})
	h.prov.servers[110] = hcloud.Server{ID: 110, Labels: byLabel.Labels} // created, provider id never recorded

	h.prov.servers[300] = hcloud.Server{ID: 300}                                                                   // hand-made
	h.prov.firewalls[301] = hcloud.Firewall{ID: 301, Labels: map[string]string{"factory": "ci", "resource": "42"}} // no such row
	h.prov.volumes[401] = hcloud.Volume{ID: 401, Server: ptr(101)}                                                 // hand-made, attached
	h.prov.ips[500] = hcloud.PrimaryIP{ID: 500, AssigneeID: ptr(101)}
	h.prov.ips[501] = hcloud.PrimaryIP{ID: 501}

	h.clk.t = t0.Add(11 * time.Minute)
	if err := h.col.Collect(ctx); err == nil {
		t.Fatal("want the unreadable owner and the attached volume reported")
	}
	h.col.Collect(ctx)

	deleted := slices.Sorted(slices.Values(h.prov.deleted))
	if want := "detach/401,firewall/301,primary_ip/501,server/102,server/103,server/108,server/109,server/300,volume/401"; strings.Join(deleted, ",") != want {
		t.Fatalf("deleted = %v, want %s", deleted, want)
	}
	for name, tc := range map[string]struct {
		row  Resource
		want string
	}{
		"leased": {leased, StateLive}, "finished": {finished, StateDeleted}, "expired": {expired, StateDeleted},
		"unreadable owner": {unreadable, StateLive}, "gone": {gone, StateVanished}, "lagging listing": {lagging, StateLive},
		"standing": {standing, StateLive}, "released standing": {released, StateDeleted}, "never made": {neverMade, StateVanished},
		"late create": {late, StateDeleted}, "in flight": {inFlight, StateRequested}, "found by label": {byLabel, StateLive},
	} {
		if got := h.state(t, tc.row.ID); got != tc.want {
			t.Errorf("%s row = %s, want %s", name, got, tc.want)
		}
	}
	if got, _ := h.reg.Get(late.ID); got.ProviderID != "109" {
		t.Errorf("late create row = %+v, want provider id 109 so its hours are billed", got)
	}
	if got, _ := h.reg.Get(byLabel.ID); got.ProviderID != "110" {
		t.Errorf("label-found row = %+v, want provider id 110", got)
	}
	if _, ok := h.prov.ips[500]; !ok {
		t.Error("the live server's own address was deleted")
	}
}

func serverAt(id int64, ip string, labels map[string]string) hcloud.Server {
	s := hcloud.Server{ID: id, Labels: labels}
	s.PublicNet.IPv4 = &struct {
		IP string `json:"ip"`
	}{IP: ip}
	return s
}

// A 60-minute lease is deleted on the last pass before the hour
// ends (lease end within one interval plus the margin), never after it.
func TestCollectEndsALeaseOnTheLastPassBeforeItsHour(t *testing.T) {
	h := newHarness()
	h.col.Interval = 2 * time.Minute
	s := h.create(t, KindServer, "5", 100, time.Hour)
	h.clk.t = t0.Add(56*time.Minute + 29*time.Second) // ends in 3m31s, over 2m + 90s: one more pass fits
	if err := h.col.Collect(context.Background()); err != nil || len(h.prov.deleted) != 0 {
		t.Fatalf("deleted early: %v, %v", h.prov.deleted, err)
	}
	h.clk.t = t0.Add(56*time.Minute + 30*time.Second) // ends in 3m30s: the next pass would be late
	if err := h.col.Collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(h.prov.deleted, ",") != "server/100" || h.state(t, s.ID) != StateDeleted {
		t.Fatalf("deleted = %v, state %s", h.prov.deleted, h.state(t, s.ID))
	}
	if got, _ := h.reg.Get(s.ID); got.DeletedAt == nil || got.DeletedAt.Sub(got.CreatedAt) >= time.Hour {
		t.Fatalf("lived %v", got.DeletedAt.Sub(got.CreatedAt))
	}
}

// The lease's last pass deletes the whole commission, the volume waiting for
// its server's delete to detach it, and both deletes are issued before the
// lease ends. The detach is refused as locked, or with the 500 Hetzner answered.
func TestCollectEndsACommissionWithAVolumeBeforeItsHour(t *testing.T) {
	for name, refusal := range map[string]*hcloud.APIError{
		"detach locked":    nil,
		"detach 500 error": {Status: 500, Code: "server_error", Message: "internal server error"},
	} {
		t.Run(name, func(t *testing.T) { testCommissionWithAVolumeEnds(t, refusal) })
	}
}

func testCommissionWithAVolumeEnds(t *testing.T, refusal *hcloud.APIError) {
	ctx := context.Background()
	h := newHarness()
	h.prov.detachRefusal = refusal
	h.col.Interval = 2 * time.Minute
	h.col.RetryWait = 3 * time.Second
	h.col.After = func(d time.Duration) <-chan time.Time {
		h.clk.t = h.clk.t.Add(d)
		ch := make(chan time.Time, 1)
		ch <- h.clk.t
		return ch
	}
	lease := t0.Add(time.Hour)
	row := func(kind string, providerID int64) Resource {
		r, err := h.reg.Insert(ctx, Resource{Project: "ci", Kind: kind, OwnerRef: "5", LeaseExpires: lease, HoldID: 7})
		if err != nil {
			t.Fatal(err)
		}
		h.reg.SetLive(ctx, r.ID, itoa(providerID))
		return r
	}
	fw, srv, vol := row(KindFirewall, 200), row(KindServer, 100), row(KindVolume, 400)
	h.prov.firewalls[200] = hcloud.Firewall{ID: 200, Labels: fw.Labels}
	h.prov.servers[100] = hcloud.Server{ID: 100, Labels: srv.Labels}
	h.prov.volumes[400] = hcloud.Volume{ID: 400, Labels: vol.Labels, Server: ptr(100)}
	h.prov.clk, h.prov.callTook, h.prov.deleteTook = h.clk, time.Second, 20*time.Second

	// 56:25 + four listings = 56:29: the lease ends in 3m31s, one more pass fits
	h.clk.t = t0.Add(56*time.Minute + 25*time.Second)
	if err := h.col.Collect(ctx); err != nil || len(h.prov.deleted) != 0 {
		t.Fatalf("deleted early: %v, %v", h.prov.deleted, err)
	}
	// 58:25 + four listings = 58:29 (ends in 1m31s): server delete at 58:30,
	// done at 58:50 and read gone at 58:51 after six 1 s polls with 3 s
	// waits; the volume, its server already gone, is read detached at 58:52
	// and deleted at 58:53; the firewall at 58:54.
	h.clk.t = t0.Add(58*time.Minute + 25*time.Second)
	if err := h.col.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(h.prov.deleted, ",") != "server/100,volume/400,firewall/200" {
		t.Fatalf("deleted = %v", h.prov.deleted)
	}
	for name, want := range map[string]time.Duration{
		"server/100":   58*time.Minute + 30*time.Second,
		"volume/400":   58*time.Minute + 53*time.Second,
		"firewall/200": 58*time.Minute + 54*time.Second,
	} {
		if got := h.prov.calledAt[name]; !got.Equal(t0.Add(want)) || !got.Before(lease) {
			t.Fatalf("%s deleted at %v, want %v", name, got.Sub(t0), want)
		}
	}
	for _, r := range []Resource{fw, srv, vol} {
		if h.state(t, r.ID) != StateDeleted {
			t.Fatalf("row %d = %s", r.ID, h.state(t, r.ID))
		}
	}
}

func TestReleaseServersFirstAndClosesNeverCreatedRows(t *testing.T) {
	h := newHarness()
	h.col.RetryWait = time.Millisecond
	f := h.create(t, KindFirewall, "5", 200, time.Hour)
	s := h.create(t, KindServer, "5", 100, time.Hour)
	v := h.create(t, KindVolume, "5", 400, time.Hour)
	h.prov.volumes[400] = hcloud.Volume{ID: 400, Labels: v.Labels, Server: ptr(100)}
	never, _ := h.reg.Insert(context.Background(), Resource{Project: "ci", Kind: KindServer, OwnerRef: "5", LeaseExpires: t0.Add(time.Hour)})
	byLabel, _ := h.reg.Insert(context.Background(), Resource{Project: "ci", Kind: KindFirewall, OwnerRef: "5", LeaseExpires: t0.Add(time.Hour)})
	h.prov.firewalls[201] = hcloud.Firewall{ID: 201, Labels: byLabel.Labels} // created, id never recorded
	rows, _ := h.reg.OpenByOwner(context.Background(), "ci", "5")
	if err := h.col.Release(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	if strings.Join(h.prov.deleted, ",") != "server/100,volume/400,firewall/200,firewall/201" {
		t.Fatalf("deleted = %v", h.prov.deleted)
	}
	for _, id := range []int64{f.ID, s.ID, v.ID, never.ID, byLabel.ID} {
		if h.state(t, id) != StateDeleted {
			t.Fatalf("row %d = %s", id, h.state(t, id))
		}
	}
	// the label-found one recorded its id, so its hours are billed
	if got, _ := h.reg.Get(byLabel.ID); got.ProviderID != "201" {
		t.Fatalf("label-found row = %+v", got)
	}
}

func ptr(v int64) *int64 { return &v }
