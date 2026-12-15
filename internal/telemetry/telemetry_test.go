package telemetry_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	logcol "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metriccol "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	tracecol "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// One endpoint carries all three signals, each stamped with the binary's service.name; the
// environment's OTEL_SERVICE_NAME does not override it. The task analytics go out as deltas,
// so SigNoz counts a series' first increment and a restart's; the older instruments stay
// cumulative.
func TestEndpointExportsEverySignal(t *testing.T) {
	var mu sync.Mutex
	names := map[string]string{}
	temporality := map[string]metricpb.AggregationTemporality{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var res []*resourcepb.Resource
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/traces":
			var req tracecol.ExportTraceServiceRequest
			if proto.Unmarshal(body, &req) == nil {
				for _, rs := range req.ResourceSpans {
					res = append(res, rs.Resource)
				}
			}
		case "/v1/logs":
			var req logcol.ExportLogsServiceRequest
			if proto.Unmarshal(body, &req) == nil {
				for _, rl := range req.ResourceLogs {
					res = append(res, rl.Resource)
				}
			}
		case "/v1/metrics":
			var req metriccol.ExportMetricsServiceRequest
			if proto.Unmarshal(body, &req) == nil {
				for _, rm := range req.ResourceMetrics {
					res = append(res, rm.Resource)
					for _, sm := range rm.ScopeMetrics {
						for _, m := range sm.Metrics {
							switch d := m.Data.(type) {
							case *metricpb.Metric_Sum:
								temporality[m.Name] = d.Sum.AggregationTemporality
							case *metricpb.Metric_Histogram:
								temporality[m.Name] = d.Histogram.AggregationTemporality
							}
						}
					}
				}
			}
		}
		for _, one := range res {
			for _, kv := range one.GetAttributes() {
				if kv.Key == "service.name" {
					names[r.URL.Path] = kv.Value.GetStringValue()
				}
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	t.Setenv("OTEL_SERVICE_NAME", "someone-else")
	p, err := telemetry.Setup(context.Background(), "factoryd")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, span := p.Tracer.Tracer("t").Start(ctx, "call")
	span.End()
	var rec otellog.Record
	rec.SetBody(attribute.StringValue("audit"))
	p.Logger.Logger("t").Emit(ctx, rec)
	m, err := telemetry.New(p.Meter.Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Tasks(p.Analytics.Meter("factoryd")); err != nil {
		t.Fatal(err)
	}
	m.TaskOutcome.Add(ctx, 1)
	m.TaskCost.Record(ctx, 0.2)
	m.Intervened(ctx, "approve", "none", "none")
	m.BuildVMCost.Add(ctx, 0.01)
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := p.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]string{"/v1/traces": "factoryd", "/v1/logs": "factoryd", "/v1/metrics": "factoryd"}; !reflect.DeepEqual(names, want) {
		t.Errorf("service.name per path = %v, want %v", names, want)
	}
	delta, cumulative := metricpb.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA, metricpb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE
	want := map[string]metricpb.AggregationTemporality{"factory.task.outcome": delta, "factory.task.cost": delta,
		"factory.human.intervention": delta, "factory.ci.buildvm.cost": cumulative}
	if !reflect.DeepEqual(temporality, want) {
		t.Errorf("temporality = %v, want %v", temporality, want)
	}
}

// Nothing listens: the shutdown still returns, the export error is only
// logged.
func TestAnUnreachableEndpointBlocksNothing(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	p, err := telemetry.Setup(context.Background(), "agent-worker")
	if err != nil {
		t.Fatal(err)
	}
	_, span := p.Tracer.Tracer("t").Start(context.Background(), "x")
	span.End()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.Shutdown(ctx) // #nosec G104 -- nothing listens; only that it returns
	if ctx.Err() != nil {
		t.Fatal("shutdown ran into its deadline")
	}
}

// Every request but the probes is a server span named by its route
// pattern (no task id, no scanner's path) with its status code: what a service's 5xx-rate alert rule counts.
func TestHandlerTracesEveryRequestButTheProbes(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "store down", http.StatusInternalServerError)
	})
	mux.HandleFunc("/", func(http.ResponseWriter, *http.Request) {})
	h := telemetry.Handler(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)), "factoryd", mux)
	for _, path := range []string{"/tasks/t-1", "/healthz", "/readyz", "/a/scanner/path"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	var got []string
	for _, s := range spans.Ended() {
		code := ""
		for _, a := range s.Attributes() {
			if a.Key == attribute.Key("http.response.status_code") {
				code = a.Value.String()
			}
		}
		got = append(got, s.Name()+" "+s.SpanKind().String()+" "+code)
	}
	if want := []string{"GET /tasks/{id} " + trace.SpanKindServer.String() + " 500", "GET / server 200"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("spans %q, want %q", got, want)
	}
}
