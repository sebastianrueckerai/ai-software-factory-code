package cloudres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/hcloud"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// livePricing is GET /v1/pricing for fsn1 as the agent project read it on
// 2026-09-28 (net EUR).
func livePricing(t *testing.T) hcloud.Pricing {
	t.Helper()
	var p hcloud.Pricing
	if err := json.Unmarshal([]byte(`{"currency":"EUR","volume":{"price_per_gb_month":{"net":"0.0572000000"}},
		"primary_ips":[{"type":"ipv4","prices":[{"location":"fsn1","price_hourly":{"net":"0.0008000000"},"price_monthly":{"net":"0.5000000000"}}]}],
		"server_types":[
		  {"name":"cx23","prices":[{"location":"fsn1","price_hourly":{"net":"0.0088000000"},"price_monthly":{"net":"5.4900000000"}}]},
		  {"name":"cx33","prices":[{"location":"fsn1","price_hourly":{"net":"0.0136000000"},"price_monthly":{"net":"8.4900000000"}}]}]}`), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestPriceCommission(t *testing.T) {
	p := livePricing(t)
	for _, tc := range []struct {
		name                 string
		typ                  string
		minutes, gb          int
		hours                int
		hourly, volume       float64
		reservation, monthly float64
	}{
		// one started hour: 0.0088 + 0.0008
		{"a minute is a started hour", "cx23", 1, 0, 1, 0.0096, 0, 0.0096, 5.99},
		{"61 minutes are two", "cx23", 61, 0, 2, 0.0096, 0, 0.0192, 5.99},
		// 20 GB x 0.0572 = 1.144 EUR/month, / 730 h = 0.00156712328767/h;
		// 2 h x (0.0096 + 0.00156712328767) = 0.02233424657534
		{"with a volume", "cx23", 90, 20, 2, 0.0096, 1.144 / 730, 0.0192 + 2*1.144/730, 5.99 + 1.144},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, err := cloudres.PriceCommission(p, "fsn1", tc.typ, tc.minutes, tc.gb)
			if err != nil {
				t.Fatal(err)
			}
			if q.Hours != tc.hours || !near(q.ServerHourly, tc.hourly) || !near(q.VolumeHourly, tc.volume) ||
				!near(q.ReservationEUR, tc.reservation) || !near(q.MonthlyEUR, tc.monthly) {
				t.Fatalf("quote = %+v", q)
			}
		})
	}
	if _, err := cloudres.PriceCommission(p, "fsn1", "cx99", 60, 0); err == nil {
		t.Fatal("want an error for an unpriced type")
	}
	if _, err := cloudres.PriceCommission(p, "fsn1", "cx23", 0, 0); err == nil {
		t.Fatal("want an error for a zero lease")
	}
}

var testEnvelope = policy.Envelope{MonthlyEUR: 10, ServerTypes: []string{"cx23", "cx33"}, MaxCount: 2, MaxLeaseHours: 4, VolumeMaxGB: 20,
	Standing: policy.Standing{MonthlyEUR: 20, ServerTypes: []string{"cx23", "cx33"}, MaxCount: 2}}

// standingOf is every repository's standing block: testEnvelope's.
func standingOf(string) policy.Standing { return testEnvelope.Standing }

func TestEnvelopeViolations(t *testing.T) {
	if v := cloudres.EnvelopeViolations(testEnvelope, cloudres.EnvelopeUse{OpenServers: 1, MonthEUR: 9.99}, "cx23", 240, 20, 0.01); len(v) != 0 {
		t.Fatalf("at every limit: %v", v)
	}
	for name, tc := range map[string]struct {
		use     cloudres.EnvelopeUse
		typ     string
		minutes int
		gb      int
		res     float64
	}{
		"type":   {cloudres.EnvelopeUse{}, "cx53", 60, 0, 0.01},
		"lease":  {cloudres.EnvelopeUse{}, "cx23", 241, 0, 0.01},
		"volume": {cloudres.EnvelopeUse{}, "cx23", 60, 21, 0.01},
		"count":  {cloudres.EnvelopeUse{OpenServers: 2}, "cx23", 60, 0, 0.01},
		"month":  {cloudres.EnvelopeUse{MonthEUR: 9.995}, "cx23", 60, 0, 0.0096},
	} {
		if v := cloudres.EnvelopeViolations(testEnvelope, tc.use, tc.typ, tc.minutes, tc.gb, tc.res); len(v) != 1 || v[0].Kind != name {
			t.Errorf("%s: %v, want one violation of that kind", name, v)
		}
	}
}

// agentDB is the package's emptied database.
func agentDB(t *testing.T) *sql.DB {
	t.Helper()
	_, db := schematest.Empty(t, "cloudres")
	return db
}

func seedTask(t *testing.T, db *sql.DB, id string, budget float64) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, track) VALUES ($1, $2, 0, 'running', 'sf/app', 'direct')`, id, budget); err != nil {
		t.Fatal(err)
	}
}

func commissionReq(t *testing.T, task, typ string, minutes, gb int) cloudres.CommissionRequest {
	t.Helper()
	q, err := cloudres.PriceCommission(livePricing(t), "fsn1", typ, minutes, gb)
	if err != nil {
		t.Fatal(err)
	}
	return cloudres.CommissionRequest{TaskID: task, Repo: "sf/app", Session: "s-1", ServerType: typ, Purpose: "load test",
		LeaseMinutes: minutes, VolumeGB: gb, Location: "fsn1", Quote: q, Envelope: testEnvelope, DayEUR: 20, MonthEUR: 50, ProjectEUR: math.Inf(1), Now: time.Now()}
}

func scalar[T any](t *testing.T, db *sql.DB, q string, args ...any) T {
	t.Helper()
	var v T
	if err := db.QueryRowContext(context.Background(), q, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return v
}

func TestReserveWithinEnvelope(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	seedTask(t, db, "t1", 1)
	a := cloudres.AgentStore{DB: db}
	c, err := a.Reserve(ctx, commissionReq(t, "t1", "cx23", 90, 20))
	if err != nil || c.Status != cloudres.Reserved {
		t.Fatalf("reserve = %+v, %v", c, err)
	}
	// the reservation: 2 h x (0.0096 + 20 x 0.0572 / 730)
	if held := scalar[float64](t, db, `SELECT eur::float8 FROM holds WHERE id = $1 AND kind = 'resource' AND task_id = 't1'`, c.Hold.ID); !near(held, 0.0192+2*1.144/730) {
		t.Fatalf("held = %v", held)
	}
	// the hold's expiry is the lease's (informational: the sweep skips it)
	if d := scalar[float64](t, db, `SELECT extract(epoch FROM expires_at - now())::float8 FROM holds WHERE id = $1`, c.Hold.ID); d < (90*time.Minute).Seconds()-30 || d > (90*time.Minute).Seconds()+30 {
		t.Fatalf("hold expires in %v s", d)
	}
	kinds := []string{}
	for _, r := range c.Rows {
		kinds = append(kinds, r.Kind+":"+r.Size)
		if r.State != cloudres.StateRequested || r.HoldID != c.Hold.ID || r.OwnerRef != "t1" || r.Repo != "sf/app" || r.SessionRef != "s-1" ||
			r.Labels["task"] != "t1" || r.Labels["project"] != "sf--app" || r.Labels["factory"] != "agent" || r.Labels["resource"] == "" {
			t.Fatalf("row = %+v", r)
		}
	}
	if strings.Join(kinds, ",") != "firewall:,server:cx23,volume:20GB" {
		t.Fatalf("rows = %v", kinds)
	}
	if !near(c.Rows[1].PricePerHourEUR, 0.0096) || !near(c.Rows[2].PricePerHourEUR, 1.144/730) {
		t.Fatalf("prices = %v %v", c.Rows[1].PricePerHourEUR, c.Rows[2].PricePerHourEUR)
	}
	// each row's share of the reservation and its catalogue month, as stored:
	// server 2 x 0.0096 and 5.49 + 0.50, volume 2 x 1.144/730 and 20 x 0.0572
	stored, _ := a.Owned(ctx, "t1")
	if len(stored) != 3 || stored[0].ReservedEUR != 0 || stored[0].MonthlyEUR != 0 ||
		!near(stored[1].ReservedEUR, 0.0192) || !near(stored[1].MonthlyEUR, 5.99) ||
		!near(stored[2].ReservedEUR, 2*1.144/730) || !near(stored[2].MonthlyEUR, 1.144) {
		t.Fatalf("stored rows = %+v", stored)
	}
	use, err := a.Use(ctx, "sf/app")
	if err != nil || use.OpenServers != 1 || !near(use.MonthEUR, 0.0192+2*1.144/730) {
		t.Fatalf("use = %+v, %v", use, err)
	}
}

// A commission past the task's budget, the card's gate reserve or the
// project's month cap summed over its tasks is refused, and nothing is written.
func TestReserveRefusesPastAMoneyLine(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	a := cloudres.AgentStore{DB: db}
	seedTask(t, db, "first", 20)
	first := commissionReq(t, "first", "cx23", 120, 0) // holds 2 x 0.0096
	first.Project, first.ProjectEUR = "app", 0.03
	if c, err := a.Reserve(ctx, first); err != nil || c.Status != cloudres.Reserved {
		t.Fatalf("first = %+v, %v", c, err)
	}
	for _, tc := range []struct {
		task   string
		budget float64
		edit   func(r *cloudres.CommissionRequest)
		want   string
	}{
		{"poor", 0.005, func(r *cloudres.CommissionRequest) {}, "refused_budget"},
		{"reserved", 0.5, func(r *cloudres.CommissionRequest) { r.ReserveEUR = 0.5 }, "refused_budget"},
		// 0.03 - 0.0192 leaves 0.0108 of the project's month for 0.0192
		{"capped", 20, func(r *cloudres.CommissionRequest) { r.Project, r.ProjectEUR = "app", 0.03 }, policy.RefusedProjectCap},
	} {
		seedTask(t, db, tc.task, tc.budget)
		req := commissionReq(t, tc.task, "cx23", 120, 0)
		tc.edit(&req)
		_, err := a.Reserve(ctx, req)
		var ref *policy.Refusal
		if !errors.As(err, &ref) || ref.Decision != tc.want {
			t.Errorf("%s: err = %v, want %s", tc.task, err, tc.want)
		}
		if n := scalar[int](t, db, `SELECT count(*) FROM cloud_resources WHERE owner_ref = $1`, tc.task); n != 0 {
			t.Errorf("%s: %d rows for a refused commission", tc.task, n)
		}
	}
}

func TestReserveBeyondEnvelopeAsksAHuman(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	seedTask(t, db, "t1", 1)
	a := cloudres.AgentStore{DB: db}
	// cx33 beyond the lease: 300 minutes > 4 h
	req := commissionReq(t, "t1", "cx33", 300, 0)
	c, err := a.Reserve(ctx, req)
	if err != nil || c.Status != cloudres.Pending || c.ApprovalID == 0 || len(c.Violations) != 1 {
		t.Fatalf("beyond = %+v, %v", c, err)
	}
	var kind, project, reason, spec string
	var monthly float64
	if err := db.QueryRowContext(ctx, `SELECT kind, project, reason, spec::text, monthly_eur::float8 FROM approval_requests WHERE id = $1`, c.ApprovalID).
		Scan(&kind, &project, &reason, &spec, &monthly); err != nil {
		t.Fatal(err)
	}
	if kind != "resource" || project != "sf/app" || !strings.Contains(reason, "load test") || !strings.Contains(reason, "300 minutes") ||
		!strings.Contains(spec, `"server_type": "cx33"`) || !strings.Contains(spec, `"lease_minutes": 300`) || !near(monthly, 8.99) {
		t.Fatalf("request = %s %s %q %s %v", kind, project, reason, spec, monthly)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM holds`); n != 0 {
		t.Fatalf("holds = %d", n)
	}
	// asking again finds the same pending request
	again, err := a.Reserve(ctx, req)
	if err != nil || again.Status != cloudres.Pending || again.ApprovalID != c.ApprovalID {
		t.Fatalf("again = %+v, %v", again, err)
	}
	ap, ok, err := a.Approval(ctx, c.ApprovalID, "t1")
	if err != nil || !ok || ap.Status != "pending" || ap.Spec.ServerType != "cx33" {
		t.Fatalf("approval = %+v, %v, %v", ap, ok, err)
	}
	if _, ok, _ := a.Approval(ctx, c.ApprovalID, "other"); ok {
		t.Fatal("another task reads the request")
	}

	// denied: the retry says so and asks nobody again
	db.ExecContext(ctx, `UPDATE approval_requests SET status = 'denied', decision_note = 'too long' WHERE id = $1`, c.ApprovalID)
	d, err := a.Reserve(ctx, req)
	if err != nil || d.Status != cloudres.Denied || d.Note != "too long" || d.ApprovalID != c.ApprovalID {
		t.Fatalf("denied = %+v, %v", d, err)
	}

	// approved: the retry of the same (or a smaller) spec is reserved once
	db.ExecContext(ctx, `UPDATE approval_requests SET status = 'approved' WHERE id = $1`, c.ApprovalID)
	smaller := commissionReq(t, "t1", "cx33", 280, 0)
	ok1, err := a.Reserve(ctx, smaller)
	if err != nil || ok1.Status != cloudres.Reserved || ok1.ApprovalID != c.ApprovalID || ok1.Rows[1].ApprovalID != c.ApprovalID {
		t.Fatalf("approved = %+v, %v", ok1, err)
	}
	// consumed: the next one beyond the envelope is a new request
	next, err := a.Reserve(ctx, req)
	if err != nil || next.Status != cloudres.Pending || next.ApprovalID == c.ApprovalID {
		t.Fatalf("after consumption = %+v, %v", next, err)
	}
}

func TestAccrueBooksStartedHoursAndReturnsTheRest(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	seedTask(t, db, "t1", 1)
	a := cloudres.AgentStore{DB: db}
	reg := cloudres.PG{DB: db}
	// 3 h lease of cx23 with 20 GB: reservation 3 x (0.0096 + 1.144/730)
	c, err := a.Reserve(ctx, commissionReq(t, "t1", "cx23", 180, 20))
	if err != nil || c.Status != cloudres.Reserved {
		t.Fatalf("reserve = %+v, %v", c, err)
	}
	fw, srv, vol := c.Rows[0], c.Rows[1], c.Rows[2]
	for i, r := range c.Rows {
		if _, err := reg.SetLive(ctx, r.ID, itoa(int64(900+i))); err != nil {
			t.Fatal(err)
		}
	}
	// the live server reaches its task's timeline once
	if cs, err := a.ClaimCommissioned(ctx); err != nil || len(cs) != 1 || cs[0].ID != srv.ID || cs[0].TaskID != "t1" || cs[0].ServerType != "cx23" {
		t.Fatalf("claimed %+v, %v; want the server", cs, err)
	}
	if cs, _ := a.ClaimCommissioned(ctx); len(cs) != 0 {
		t.Fatalf("claimed again %+v", cs)
	}
	if g, err := a.Group(ctx, c.Hold.ID); err != nil || len(g) != 3 {
		t.Fatalf("group = %+v, %v; want the commission's three rows", g, err)
	}
	// created 70 minutes ago: two started hours
	db.ExecContext(ctx, `UPDATE cloud_resources SET created_at = now() - interval '70 minutes' WHERE hold_id = $1`, c.Hold.ID)
	acc, err := a.Accrue(ctx)
	wantServer, wantVolume := 2*0.0096, 2*1.144/730
	if err != nil || !near(acc.EUR, wantServer+wantVolume) || len(acc.Overruns) != 0 {
		t.Fatalf("accrued %+v, %v", acc, err)
	}
	if again, _ := a.Accrue(ctx); again.EUR != 0 {
		t.Fatalf("second pass booked %v", again)
	}
	reservation := 3 * (0.0096 + 1.144/730)
	if held := scalar[float64](t, db, `SELECT eur::float8 FROM holds WHERE id = $1`, c.Hold.ID); !near(held, reservation-wantServer-wantVolume) {
		t.Fatalf("held = %v", held)
	}
	if spent := scalar[float64](t, db, `SELECT spent_eur::float8 FROM tasks WHERE id = 't1'`); !near(spent, wantServer+wantVolume) {
		t.Fatalf("spent = %v", spent)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM ledger WHERE task_id = 't1' AND kind = 'resource' AND ref IN ($1, $2)`,
		"resource/"+itoa(srv.ID), "resource/"+itoa(vol.ID)); n != 2 {
		t.Fatalf("ledger rows = %d", n)
	}
	// the task's, the day's and the project's figures see booked + held = the reservation
	use, _ := a.Use(ctx, "sf/app")
	if !near(use.MonthEUR, reservation) {
		t.Fatalf("month use = %v, want %v", use.MonthEUR, reservation)
	}

	// released after 70 minutes: nothing more to book, the rest returns
	for _, r := range []cloudres.Resource{srv, fw, vol} {
		reg.Transition(ctx, r.ID, cloudres.StateDeleting)
		reg.Transition(ctx, r.ID, cloudres.StateDeleted)
	}
	db.ExecContext(ctx, `UPDATE cloud_resources SET deleted_at = created_at + interval '70 minutes' WHERE hold_id = $1`, c.Hold.ID)
	if acc, err := a.Accrue(ctx); err != nil || acc.EUR != 0 {
		t.Fatalf("final pass %+v, %v", acc, err)
	}
	if g, _ := a.Group(ctx, c.Hold.ID); len(g) != 0 {
		t.Fatalf("group after the release = %+v", g)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM holds`); n != 0 {
		t.Fatalf("reservation left: %d", n)
	}
	rows, _ := a.Owned(ctx, "t1")
	if len(rows) != 3 || rows[1].AccruedHours != 2 || !near(rows[1].AccruedEUR, wantServer) {
		t.Fatalf("owned = %+v", rows)
	}
}

// A create that failed leaves its requested row; the collector closes it
// (vanished, no provider id), and accrual books nothing for it and drops
// the reservation. A create that lands after that is deleted, booked and
// reported as an overrun: nothing was reserved for it.
func TestFailedCreateRowIsClosedAndCostsNothing(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	seedTask(t, db, "t1", 1)
	a := cloudres.AgentStore{DB: db}
	c, err := a.Reserve(ctx, commissionReq(t, "t1", "cx23", 60, 0))
	if err != nil {
		t.Fatal(err)
	}
	db.ExecContext(ctx, `UPDATE cloud_resources SET created_at = now() - interval '11 minutes' WHERE hold_id = $1`, c.Hold.ID)
	col := &cloudres.Collector{Project: cloudres.AgentProject, Registry: cloudres.PG{DB: db}, Provider: newFakeProvider(), NodeIPs: testNodeIPs}
	if err := col.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM cloud_resources WHERE hold_id = $1 AND state = 'vanished'`, c.Hold.ID); n != len(c.Rows) {
		t.Fatalf("%d of the %d rows vanished", n, len(c.Rows))
	}
	if acc, err := a.Accrue(ctx); err != nil || acc.EUR != 0 {
		t.Fatalf("accrued %+v, %v", acc, err)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM holds`); n != 0 {
		t.Fatalf("holds = %d", n)
	}
	if spent := scalar[float64](t, db, `SELECT spent_eur::float8 FROM tasks WHERE id = 't1'`); spent != 0 {
		t.Fatalf("spent = %v", spent)
	}

	srv := c.Rows[1]
	col.Provider.(*fakeProvider).servers[700] = hcloud.Server{ID: 700, Labels: srv.Labels}
	if err := col.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	acc, err := a.Accrue(ctx)
	if err != nil || !near(acc.EUR, 0.0096) || len(acc.Overruns) != 1 {
		t.Fatalf("late create accrued %+v, %v; want its one hour, 0.0096, reported", acc, err)
	}
	if o := acc.Overruns[0]; o.ResourceID != srv.ID || !near(o.EUR, 0.0096) || o.HeldEUR != 0 {
		t.Fatalf("overrun = %+v", o)
	}
}

// A resource that outlives what its reservation paid for is
// booked in full and reported as an overrun, never clamped.
func TestAccrualPastTheReservationIsBookedAndReported(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	seedTask(t, db, "t1", 1)
	a := cloudres.AgentStore{DB: db}
	c, err := a.Reserve(ctx, commissionReq(t, "t1", "cx23", 60, 0)) // reserves 1 h: 0.0096
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range c.Rows {
		(cloudres.PG{DB: db}).SetLive(ctx, r.ID, itoa(int64(900+i)))
	}
	db.ExecContext(ctx, `UPDATE cloud_resources SET created_at = now() - interval '70 minutes' WHERE hold_id = $1`, c.Hold.ID)
	acc, err := a.Accrue(ctx)
	srv := c.Rows[1]
	if err != nil || !near(acc.EUR, 0.0192) || len(acc.Overruns) != 1 {
		t.Fatalf("accrual = %+v, %v", acc, err)
	}
	if o := acc.Overruns[0]; o.TaskID != "t1" || o.ResourceID != srv.ID || !near(o.EUR, 0.0192) || !near(o.HeldEUR, 0.0096) {
		t.Fatalf("overrun = %+v", o)
	}
	if spent := scalar[float64](t, db, `SELECT spent_eur::float8 FROM tasks WHERE id = 't1'`); !near(spent, 0.0192) {
		t.Fatalf("spent = %v", spent)
	}
	if held := scalar[float64](t, db, `SELECT eur::float8 FROM holds WHERE id = $1`, c.Hold.ID); held != 0 {
		t.Fatalf("held = %v", held)
	}
	// promoted: no reservation, never an overrun
	db.ExecContext(ctx, `UPDATE cloud_resources SET lifetime = 'standing', created_at = now() - interval '130 minutes' WHERE id = $1`, srv.ID)
	if acc, err := a.Accrue(ctx); err != nil || !near(acc.EUR, 0.0096) || len(acc.Overruns) != 0 {
		t.Fatalf("promoted accrual = %+v, %v", acc, err)
	}
	// the standing hour is the project's line, not the task's spend
	if spent := scalar[float64](t, db, `SELECT spent_eur::float8 FROM tasks WHERE id = 't1'`); !near(spent, 0.0192) {
		t.Fatalf("spent after a standing hour = %v, want the leased hours only", spent)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM ledger WHERE task_id = 'standing:sf/app' AND kind = 'standing' AND ref = $1`, "resource/"+itoa(srv.ID)); n != 1 {
		t.Fatalf("standing ledger rows = %d", n)
	}
}

// The egress admits a lease's address once it is recorded, drops it at the
// collector's cutoff, and a standing server never has one.
func TestLiveAddressesEndAtTheCutoff(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	seedTask(t, db, "t1", 1)
	a := cloudres.AgentStore{DB: db}
	c, err := a.Reserve(ctx, commissionReq(t, "t1", "cx23", 60, 0))
	if err != nil {
		t.Fatal(err)
	}
	srv := c.Rows[1]
	(cloudres.PG{DB: db}).SetLive(ctx, srv.ID, "900")
	if addrs, _ := a.LiveAddresses(ctx); len(addrs["t1"]) != 0 {
		t.Fatalf("addresses = %v, want none before the server's address is recorded", addrs)
	}
	a.SetAddress(ctx, srv.ID, "203.0.113.7")
	for _, tc := range []struct {
		left string
		want int
	}{{"211 seconds", 1}, {"209 seconds", 0}} { // the cutoff: 2 min + 90 s = 210 s
		db.ExecContext(ctx, `UPDATE cloud_resources SET lease_expires = now() + $2::interval WHERE id = $1`, srv.ID, tc.left)
		if addrs, _ := a.LiveAddresses(ctx); len(addrs["t1"]) != tc.want {
			t.Fatalf("lease ending in %s: addresses %v", tc.left, addrs)
		}
	}
	db.ExecContext(ctx, `UPDATE cloud_resources SET lease_expires = now() + interval '1 hour' WHERE id = $1`, srv.ID)
	if err := a.Promote(ctx, srv.ID, "sebastian", standingOf); err != nil {
		t.Fatal(err)
	}
	if addrs, _ := a.LiveAddresses(ctx); len(addrs["t1"]) != 0 {
		t.Fatalf("addresses = %v, want none for a standing server", addrs)
	}
}

// An approval covers only the ways it was beyond and is preferred over a
// pending request that covers the same; a task has at most
// MaxPendingRequests pending.
func TestApprovalCoversItsOwnViolationsAndPendingIsCapped(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	seedTask(t, db, "t1", 5)
	a := cloudres.AgentStore{DB: db}
	long := commissionReq(t, "t1", "cx33", 300, 0) // lease beyond
	c, err := a.Reserve(ctx, long)
	if err != nil || c.Status != cloudres.Pending {
		t.Fatalf("first = %+v, %v", c, err)
	}
	if k := scalar[string](t, db, `SELECT spec->>'beyond_kinds' FROM approval_requests WHERE id = $1`, c.ApprovalID); k != `["lease"]` {
		t.Fatalf("beyond_kinds = %s", k)
	}
	db.ExecContext(ctx, `UPDATE approval_requests SET status = 'approved' WHERE id = $1`, c.ApprovalID)
	// meanwhile the project fills its two servers: the approval covered
	// the lease only, so the count is a new request
	seedTask(t, db, "t2", 5)
	for range 2 {
		if r, err := a.Reserve(ctx, commissionReq(t, "t2", "cx23", 60, 0)); err != nil || r.Status != cloudres.Reserved {
			t.Fatalf("filler = %+v, %v", r, err)
		}
	}
	again, err := a.Reserve(ctx, long)
	if err != nil || again.Status != cloudres.Pending || again.ApprovalID == c.ApprovalID {
		t.Fatalf("after the count grew = %+v, %v", again, err)
	}
	// two more distinct requests reach the cap of 3 pending; a fourth is refused
	for _, m := range []int{310, 400} {
		if r, err := a.Reserve(ctx, commissionReq(t, "t1", "cx23", m, 0)); err != nil || r.Status != cloudres.Pending {
			t.Fatalf("pending %d = %+v, %v", m, r, err)
		}
	}
	_, err = a.Reserve(ctx, commissionReq(t, "t1", "cx23", 500, 0))
	var ref *policy.Refusal
	if !errors.As(err, &ref) || ref.Decision != "refused_approvals" || !strings.Contains(ref.Reason, "3 pending resource requests (at most 3)") {
		t.Fatalf("fourth = %v", err)
	}
	// a request a pending one covers is still answered with it at the cap
	if r, err := a.Reserve(ctx, commissionReq(t, "t1", "cx33", 60, 0)); err != nil || r.Status != cloudres.Pending || r.ApprovalID != again.ApprovalID {
		t.Fatalf("repeat = %+v, %v", r, err)
	}
	// once approved, it answers a request that a newer pending one covers too
	db.ExecContext(ctx, `UPDATE approval_requests SET status = 'approved' WHERE id = $1`, again.ApprovalID)
	newer, err := a.Reserve(ctx, commissionReq(t, "t1", "cx33", 400, 0))
	if err != nil || newer.Status != cloudres.Pending || newer.ApprovalID <= again.ApprovalID {
		t.Fatalf("newer = %+v, %v", newer, err)
	}
	if r, err := a.Reserve(ctx, commissionReq(t, "t1", "cx33", 60, 0)); err != nil || r.Status != cloudres.Reserved || r.ApprovalID != again.ApprovalID {
		t.Fatalf("covered by the approval and the newer pending request = %+v, %v; want reserved on the approval", r, err)
	}
}

// A commission becomes standing whole, only within the project's standing
// block and only while its lease runs; ending its lease ends the commission.
func TestPromote(t *testing.T) {
	db := agentDB(t)
	ctx := context.Background()
	seedTask(t, db, "t1", 5)
	a := cloudres.AgentStore{DB: db}
	first, err := a.Reserve(ctx, commissionReq(t, "t1", "cx23", 60, 0))
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.Reserve(ctx, commissionReq(t, "t1", "cx23", 60, 0))
	if err != nil {
		t.Fatal(err)
	}
	monthly := first.Rows[1].MonthlyEUR + first.Rows[0].MonthlyEUR
	block := policy.Standing{ServerTypes: []string{}}
	of := func(repo string) policy.Standing {
		if repo != "sf/app" {
			t.Errorf("the standing block of %s", repo)
		}
		return block
	}
	if err := a.Promote(ctx, first.Rows[1].ID, "sebastian", of); !errors.Is(err, cloudres.ErrBeyondStanding) {
		t.Fatalf("promote with a closed standing block = %v, want cloudres.ErrBeyondStanding", err)
	}
	block = policy.Standing{MonthlyEUR: monthly, ServerTypes: []string{"cx33"}, MaxCount: 2}
	if err := a.Promote(ctx, first.Rows[1].ID, "sebastian", of); !errors.Is(err, cloudres.ErrBeyondStanding) {
		t.Fatalf("promote of a type outside the block = %v, want cloudres.ErrBeyondStanding", err)
	}
	block.ServerTypes = []string{"cx23"}
	if err := a.Promote(ctx, first.Rows[1].ID, "sebastian", of); err != nil {
		t.Fatalf("promote within the block: %v", err)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM cloud_resources WHERE hold_id = $1 AND lifetime = 'standing'`, first.Hold.ID); n != 2 {
		t.Fatalf("promoted rows = %d, want the server and its firewall", n)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM holds WHERE id = $1`, first.Hold.ID); n != 0 {
		t.Fatal("reservation kept after promotion")
	}
	if err := a.Promote(ctx, second.Rows[1].ID, "sebastian", of); !errors.Is(err, cloudres.ErrBeyondStanding) {
		t.Fatalf("promote past the monthly line = %v, want cloudres.ErrBeyondStanding", err)
	}
	if u, err := a.Standing(ctx, "sf/app"); err != nil || u.Count != 1 || math.Abs(u.MonthlyEUR-monthly) > 1e-9 {
		t.Fatalf("standing use = %+v, %v; want one standing server at %.4f EUR a month", u, err, monthly)
	}

	if err := a.EndLease(ctx, first.Rows[0].ID, "sebastian"); err != nil {
		t.Fatal(err)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM cloud_resources WHERE hold_id = $1 AND released_by <> '' AND lease_expires <= now()`, first.Hold.ID); n != 2 {
		t.Fatalf("ended rows = %d, want the whole commission", n)
	}
	if err := a.Promote(ctx, first.Rows[1].ID, "sebastian", standingOf); !errors.Is(err, cloudres.ErrLeaseEnded) {
		t.Fatalf("promote after release = %v, want cloudres.ErrLeaseEnded", err)
	}
	db.ExecContext(ctx, `UPDATE cloud_resources SET lease_expires = now() - interval '1 minute' WHERE hold_id = $1`, second.Hold.ID)
	if err := a.Promote(ctx, second.Rows[1].ID, "sebastian", standingOf); !errors.Is(err, cloudres.ErrLeaseEnded) {
		t.Fatalf("promote after the lease ended = %v, want cloudres.ErrLeaseEnded", err)
	}
}
