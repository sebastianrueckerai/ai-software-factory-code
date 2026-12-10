package metrics_test

import (
	"context"
	"errors"
	"maps"
	"testing"

	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Every kind and verdict is reported, 0 when the table has none, so a series whose rows moved on reads 0 at once.
func TestAlertCountReportsEveryKindAndVerdictAtExport(t *testing.T) {
	m, reader := meter(t)
	rows := []factoryd.AlertCount{{Kind: "gate_bound", Verdict: "open", N: 2}, {Kind: "supervisor_trip", Verdict: "noise", N: 1}}
	if err := factoryd.RegisterAlertCount(m, func(context.Context) ([]factoryd.AlertCount, error) { return rows, nil }); err != nil {
		t.Fatal(err)
	}
	kinds := []string{factoryd.AlertGateBound, factoryd.AlertSupervisorTrip, factoryd.AlertInfoRequest, factoryd.AlertSigNoz, factoryd.AlertScreening,
		factoryd.AlertMonthCap, factoryd.AlertChainRed, factoryd.AlertChainStalled, factoryd.AlertChainUncarried, factoryd.AlertImage}
	want := map[string]float64{}
	for _, k := range kinds {
		for _, v := range []string{factoryd.VerdictReal, factoryd.VerdictNoise, factoryd.VerdictUnjudged, factoryd.VerdictSameCause, "open"} {
			want["kind="+k+",verdict="+v] = 0
		}
	}
	want["kind=gate_bound,verdict=open"], want["kind=supervisor_trip,verdict=noise"] = 2, 1
	got := values(t, reader, "factory.alert.count")
	if !maps.Equal(got, want) {
		t.Fatalf("alert counts %v, want %v", got, want)
	}

	rows = nil
	if got := values(t, reader, "factory.alert.count"); got["kind=gate_bound,verdict=open"] != 0 || len(got) != len(want) {
		t.Fatalf("after the rows moved on: %v, want every series at 0", got)
	}
}

func TestAlertCountExportFailsWhenTheTableReadFails(t *testing.T) {
	m, reader := meter(t)
	if err := factoryd.RegisterAlertCount(m, func(context.Context) ([]factoryd.AlertCount, error) { return nil, errors.New("down") }); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err == nil {
		t.Fatal("Collect succeeded after the table read failed, want the read's error")
	}
}
