package gateway_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type logCapture struct {
	mu   sync.Mutex
	recs []sdklog.Record
}

func (c *logCapture) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }
func (c *logCapture) OnEmit(_ context.Context, r *sdklog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recs = append(c.recs, r.Clone())
	return nil
}
func (c *logCapture) Shutdown(context.Context) error   { return nil }
func (c *logCapture) ForceFlush(context.Context) error { return nil }

// attributes are each record's attributes as strings.
func (c *logCapture) attributes() []map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []map[string]string
	for _, r := range c.recs {
		m := map[string]string{"body": r.Body().String()}
		r.WalkAttributes(func(kv attribute.KeyValue) bool {
			m[string(kv.Key)] = kv.Value.String()
			return true
		})
		out = append(out, m)
	}
	return out
}

type telemetryRig struct {
	tel     *gateway.Telemetry
	spans   *tracetest.SpanRecorder
	metrics *sdkmetric.ManualReader
	logs    *logCapture
}

func newTelemetryRig(t *testing.T, secrets ...string) telemetryRig {
	t.Helper()
	r := telemetryRig{spans: tracetest.NewSpanRecorder(), metrics: sdkmetric.NewManualReader(), logs: &logCapture{}}
	var err error
	r.tel, err = gateway.NewTelemetry(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.spans)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(r.metrics)),
		sdklog.NewLoggerProvider(sdklog.WithProcessor(r.logs)), secrets...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// metric values by name and encoded attribute set: a counter's sum, a
// histogram's sample count.
func (r telemetryRig) collect(t *testing.T) map[string]map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.metrics.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			vals := map[string]float64{}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					vals[dp.Attributes.Encoded(attribute.DefaultEncoder())] = float64(dp.Value)
				}
			case metricdata.Sum[float64]:
				for _, dp := range d.DataPoints {
					vals[dp.Attributes.Encoded(attribute.DefaultEncoder())] = dp.Value
				}
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					vals[dp.Attributes.Encoded(attribute.DefaultEncoder())] = float64(dp.Count)
				}
			}
			out[m.Name] = vals
		}
	}
	return out
}

// Every audit row stored is also one log record: the row's columns as
// attributes, every string scrubbed, nil and empty columns left out. The
// store keeps the row as it was; a row the store refused is not emitted.
func TestAuditRowsGoToOTelScrubbed(t *testing.T) {
	rig := newTelemetryRig(t)
	store := newMemStore()
	audited := rig.tel.Audited(store)
	three, spend, hold, limit := int64(3), 0.25, 0.5, 2250
	rows := []gateway.AuditRow{
		{TaskID: "t1", Decision: "error_tool", Tool: policy.ToolReplicate, PolicyVersion: &three, SpendEUR: &spend, HoldEUR: &hold,
			Reason: `provider answered 401: {"detail":"Invalid token r8_0123456789abcdefghijABCDEFGHIJ"}`},
		{TaskID: "t1", Decision: "allowed", ModelAlias: "sk-sneaky-alias-0123", PolicyVersion: &three, SpendEUR: &spend,
			OutputLimit: &limit, HoldEUR: &hold, OverHold: "COST OVER HOLD: model x cost 0.6 EUR against a hold of 0.5 EUR; booked in full", Deployment: "deepseek/deepseek-flash"},
		{TaskID: "t1", Decision: "refused_budget", Reason: "task headroom 0.000000 EUR", ModelAlias: "small", PolicyVersion: &three},
		// a task id as long as a key stays whole: it is the join key
		{TaskID: "t-0123456789abcdef0123456789abcdef01", Decision: "escalated", Tool: policy.ToolEscalate},
		{TaskID: "t1", Kind: policy.PurposeReview, Decision: "allowed", ModelAlias: "big", PolicyVersion: &three, SpendEUR: &spend,
			OutputLimit: &limit, HoldEUR: &hold},
	}
	for _, row := range rows {
		if err := audited.InsertAudit(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.auditRows(); !reflect.DeepEqual(got, rows) {
		t.Fatalf("stored rows %+v, want them unchanged", got)
	}
	want := []map[string]string{
		{"body": "audit error_tool", "task.id": "t1", "audit.decision": "error_tool", "audit.kind": "agent", "audit.tool": policy.ToolReplicate,
			"audit.reason": "provider answered 401: [body dropped]", "audit.policy_version": "3", "audit.spend_eur": "0.25", "audit.hold_eur": "0.5"},
		{"body": "audit allowed", "task.id": "t1", "audit.decision": "allowed", "audit.kind": "agent", "audit.model_alias": "[redacted]",
			"audit.policy_version": "3", "audit.spend_eur": "0.25", "audit.output_limit": "2250", "audit.hold_eur": "0.5",
			"audit.over_hold": "COST OVER HOLD: model x cost 0.6 EUR against a hold of 0.5 EUR; booked in full", "audit.deployment": "deepseek/deepseek-flash"},
		{"body": "audit refused_budget", "task.id": "t1", "audit.decision": "refused_budget", "audit.kind": "agent", "audit.reason": "task headroom 0.000000 EUR",
			"audit.model_alias": "small", "audit.policy_version": "3"},
		{"body": "audit escalated", "task.id": "t-0123456789abcdef0123456789abcdef01", "audit.decision": "escalated", "audit.kind": "agent", "audit.tool": policy.ToolEscalate},
		{"body": "audit allowed", "task.id": "t1", "audit.decision": "allowed", "audit.kind": "review", "audit.model_alias": "big",
			"audit.policy_version": "3", "audit.spend_eur": "0.25", "audit.output_limit": "2250", "audit.hold_eur": "0.5"},
	}
	got := rig.logs.attributes()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("log records\n%v\nwant\n%v", got, want)
	}
	for _, rec := range got {
		for k, v := range rec {
			if strings.Contains(v, "r8_") || strings.Contains(v, "sk-") || strings.Contains(v, "Invalid token") {
				t.Fatalf("attribute %s = %q carries a key or a body", k, v)
			}
		}
	}
	if m := rig.collect(t)["gateway.refusals"]; !reflect.DeepEqual(m, map[string]float64{"reason=refused_budget": 1}) {
		t.Fatalf("gateway.refusals = %v", m)
	}

	failing := rig.tel.Audited(failingAudit{memStore: newMemStore()})
	if err := failing.InsertAudit(context.Background(), rows[0]); err == nil {
		t.Fatal("the store's error was swallowed")
	}
	if n := len(rig.logs.attributes()); n != len(want) {
		t.Fatalf("%d log records after a refused insert, want %d", n, len(want))
	}
}

type failingAudit struct{ *memStore }

func (failingAudit) InsertAudit(context.Context, gateway.AuditRow) error {
	return errors.New("database down")
}

// The server span of a call the upstream failed carries upstream.failed, so
// the alert on the gateway's own 5xx can leave it out: an upstream's 500,
// passed on as 500, and an upstream that does not answer, which the caller
// gets as 502. A 500 of the gateway's own (its store failed) and an
// upstream's 429 carry none, and neither does an answered call.
func TestTheServerSpanSaysWhenTheUpstreamFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		resp       *stubResp
		down       bool
		storeFails bool
		status     int
		failed     bool
	}{
		"upstream 500":          {resp: &stubResp{status: 500, body: `{"error":{"message":"no scripted answer"}}`}, status: 500, failed: true},
		"upstream unreachable":  {down: true, status: 502, failed: true},
		"the gateway's own 500": {storeFails: true, status: 500},
		"upstream 429":          {resp: &stubResp{status: 429, body: `{"error":{"message":"slow down"}}`}, status: 429},
		"answered":              {resp: &stubResp{status: 200, body: `{"choices":[]}`, headers: map[string]string{"x-litellm-response-cost": "0.01"}}, status: 200},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newTelemetryRig(t)
			stub := newStubUpstream(t)
			if tc.resp != nil {
				stub.setResp(*tc.resp)
			}
			url := stub.URL
			if tc.down {
				stub.Close()
			}
			store := newMemStore(gateway.Task{Classes: coder, ModelAlias: "small", ID: "42", BudgetEUR: 10, SpentEUR: 2, Status: "running"})
			if tc.storeFails {
				store.refuse = func(policy.HoldRequest) error { return errors.New("the database is gone") }
			}
			s := gateway.NewServer(gateway.ServerOptions{Auth: fakeAuth{id: gateway.Identity{TaskID: "42", SAUID: "u"}}, Store: store, Minter: &fakeMinter{},
				LiteLLMURL: url, Prices: testPrices, Telemetry: rig.tel, UnreachedWait: 50 * time.Millisecond, UnreachedEvery: 10 * time.Millisecond})
			if rr := doChat(t, s.Routes("test"), chatBody("small")); rr.Code != tc.status {
				t.Fatalf("status = %d %s, want %d", rr.Code, rr.Body, tc.status)
			}
			var server sdktrace.ReadOnlySpan
			for _, sp := range rig.spans.Ended() {
				if sp.Name() == "POST /v1/chat/completions" {
					server = sp
				}
			}
			if server == nil {
				t.Fatalf("no server span among %d", len(rig.spans.Ended()))
			}
			failed := false
			for _, a := range server.Attributes() {
				if a.Key == "upstream.failed" {
					failed = a.Value.AsBool()
				}
			}
			if failed != tc.failed {
				t.Fatalf("upstream.failed = %v, want %v", failed, tc.failed)
			}
		})
	}
}
