package chain_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// meters are factoryd's instruments on a reader the test collects.
func meters(t *testing.T) (*telemetry.Metrics, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	m, err := telemetry.New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	return m, reader
}

// point is one histogram series: how many values and their sum.
type point struct {
	count uint64
	sum   float64
}

// label is a series' attributes as "k=v,k=v", sorted by key.
func label(kvs []attribute.KeyValue) string {
	parts := make([]string, 0, len(kvs))
	for _, kv := range kvs {
		parts = append(parts, string(kv.Key)+"="+kv.Value.Emit())
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func collect(t *testing.T, reader *sdkmetric.ManualReader, name string) (metricdata.Aggregation, bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				return m.Data, true
			}
		}
	}
	return nil, false
}

// histograms are the series of the histogram name, by their attributes.
func histograms(t *testing.T, reader *sdkmetric.ManualReader, name string) map[string]point {
	t.Helper()
	out := map[string]point{}
	data, ok := collect(t, reader, name)
	if !ok {
		return out
	}
	for _, p := range data.(metricdata.Histogram[float64]).DataPoints {
		if p.Count > 0 {
			out[label(p.Attributes.ToSlice())] = point{p.Count, p.Sum}
		}
	}
	return out
}

// sums are the series of the counter name, by their attributes.
func sums(t *testing.T, reader *sdkmetric.ManualReader, name string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	data, ok := collect(t, reader, name)
	if !ok {
		return out
	}
	for _, p := range data.(metricdata.Sum[int64]).DataPoints {
		if p.Value != 0 {
			out[label(p.Attributes.ToSlice())] = p.Value
		}
	}
	return out
}
