package freeze_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// outcomes is the sum of factory.task.outcome over every label.
func outcomes(t *testing.T, reader *metric.ManualReader) float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	n := 0.0
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "factory.task.outcome" {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					n += float64(dp.Value)
				}
			case metricdata.Sum[float64]:
				for _, dp := range d.DataPoints {
					n += dp.Value
				}
			}
		}
	}
	return n
}

// logged runs fn and returns what the standard logger said.
func logged(fn func()) string {
	var b bytes.Buffer
	log.SetOutput(&b)
	defer log.SetOutput(os.Stderr)
	fn()
	return b.String()
}

// Each freeze card is counted once in factory.task.outcome, however its end comes: the press, a
// self-resume close or a human's close. A card the press closed and a refusal reopened counts its later
// end no second time.
func TestAFreezeCardsEndIsCountedOnceHoweverItComes(t *testing.T) {
	r := newRig(t, "sf/acme")
	reader := metric.NewManualReader()
	m, err := telemetry.New(metric.NewMeterProvider(metric.WithReader(reader)).Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	r.w.Metrics = m
	for _, c := range []string{"big", "small", "plain", "premium"} {
		r.frozen("sf/acme", c, 5*time.Hour)
	}
	r.check()
	r.press("sf/acme", "big", "sebastian")
	r.press("sf/acme", "small", "sebastian")
	if got := outcomes(t, reader); got != 2 {
		t.Fatalf("after two presses %v ends counted, want 2", got)
	}
	r.at(10 * time.Minute)
	r.frozen("sf/acme", "big", 6*time.Hour)
	r.frozen("sf/acme", "small", 6*time.Hour)
	r.resumed("sf/acme", "big")
	r.check()
	r.at(16 * time.Minute)
	r.check()
	if got := outcomes(t, reader); got != 2 {
		t.Fatalf("after the reopened card's self-resume close %v ends counted, want 2: it counted at its press", got)
	}
	r.resumed("sf/acme", "plain")
	r.check()
	r.at(22 * time.Minute)
	r.check()
	premium := r.cardOf("sf/acme", "premium")
	r.humanCloses(premium, "sebastian closed this card.", false)
	r.at(26 * time.Minute)
	r.check()
	if got := outcomes(t, reader); got != 4 {
		t.Fatalf("after a self-resume and a human's close %v ends counted, want 4", got)
	}
}

// The line a refused filing logs names the status and what follows: a 401 and a 403 name the bot's
// credential or rights, a 400 and a 423 say Forgejo will not take the request, and a 422 says it cannot
// process the filing as factoryd sends it.
func TestARefusedFilingLogsItsStatusAndWhatAHumanFixes(t *testing.T) {
	for code, want := range map[int]string{
		401: "a human fixes the bot's credential or its rights",
		403: "a human fixes the bot's credential or its rights",
		400: "Forgejo will not take the request with status 400: a human reads its answer above and restores what it names",
		423: "Forgejo will not take the request with status 423: a human reads its answer above and restores what it names",
		404: "a human restores the repository or the bot's access to it, and the class's next arm files the card",
		422: "Forgejo cannot process the filing as factoryd sends it",
	} {
		r := newRig(t, "sf/acme")
		r.fault.set(code, on("POST", "/issues"))
		r.frozen("sf/acme", "big", 5*time.Hour)
		if got := logged(func() { _ = r.pass() }); !strings.Contains(got, want) || !strings.Contains(got, "sf/acme") || !strings.Contains(got, "big") {
			t.Errorf("status %d logged\n%s\nwant %q", code, got, want)
		}
	}
}
