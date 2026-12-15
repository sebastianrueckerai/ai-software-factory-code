package gateway

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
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
	tel     *Telemetry
	spans   *tracetest.SpanRecorder
	metrics *sdkmetric.ManualReader
	logs    *logCapture
}

func newTelemetryRig(t *testing.T, secrets ...string) telemetryRig {
	t.Helper()
	r := telemetryRig{spans: tracetest.NewSpanRecorder(), metrics: sdkmetric.NewManualReader(), logs: &logCapture{}}
	var err error
	r.tel, err = NewTelemetry(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.spans)),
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

// The gateway drops an upstream error's body before the shared rules
// (internal/redact) and keeps its booking note.
func TestScrubDropsUpstreamBodies(t *testing.T) {
	tel := &Telemetry{redact: redact.New("hunter2-master")}
	for in, want := range map[string]string{
		`provider answered 402: {"error":"Insufficient credits","key":"fc-123"}; cost not reported, booked the hold 0.005000 EUR`:  "provider answered 402: [body dropped]; cost not reported, booked the hold 0.005000 EUR",
		`provider answered 500: {"error":"stub failure"}`:                                                                          "provider answered 500: [body dropped]",
		`key generate: status 500: {"error":{"message":"db down"}}`:                                                                "key generate: status 500: [body dropped]",
		`key block: status 404: {"detail":"key sk-x not found"}`:                                                                   "key block: status 404: [body dropped]",
		"upstream 429: Usage limit reached for 5 hour. Your limit will reset at 2026-11-15 01:04:50":                               "upstream 429: [body dropped]",
		"replicate: unreadable prediction: <html><body>Bad gateway</body></html>; cost not reported, booked the hold 0.009000 EUR": "replicate: unreadable prediction: [body dropped]; cost not reported, booked the hold 0.009000 EUR",
		"the master key hunter2-master is in use":                                                                                  "the master key [redacted] is in use",
	} {
		if got := tel.scrub(in); got != want {
			t.Errorf("scrub(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every audit row stored is also one log record: the row's columns as
// attributes, every string scrubbed, nil and empty columns left out. The
// store keeps the row as it was; a row the store refused is not emitted.
func TestAuditRowsGoToOTelScrubbed(t *testing.T) {
	rig := newTelemetryRig(t)
	store := newMemStore()
	audited := rig.tel.Audited(store)
	three, spend, hold, limit := int64(3), 0.25, 0.5, 2250
	rows := []AuditRow{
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

func (failingAudit) InsertAudit(context.Context, AuditRow) error { return errors.New("database down") }
