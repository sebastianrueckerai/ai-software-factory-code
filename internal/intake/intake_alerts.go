package intake

import (
	"context"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// alertKinds are the alerts table's kinds, reported by
// factory.alert.count with every verdict.
var alertKinds = []string{alerts.AlertGateBound, alerts.AlertSupervisorTrip, alerts.AlertInfoRequest, alerts.AlertSigNoz, alerts.AlertScreening, alerts.AlertMonthCap, alerts.AlertChainRed, alerts.AlertChainStalled, alerts.AlertChainUncarried, alerts.AlertImage}

// RegisterAlertCount exports factory.alert.count{kind,verdict}, read from
// the alerts table at each export: every kind and verdict, 0 when the table
// has none, so a count whose rows moved on (open to real) drops to 0
// rather than standing at its last value.
func RegisterAlertCount(meter metric.Meter, counts func(context.Context) ([]factoryd.AlertCount, error)) error {
	_, err := meter.Int64ObservableUpDownCounter("factory.alert.count",
		metric.WithDescription("alerts per kind and verdict (open until one is set)"),
		metric.WithInt64Callback(func(ctx context.Context, obs metric.Int64Observer) error {
			rows, err := counts(ctx)
			if err != nil {
				return err
			}
			n := map[[2]string]int64{}
			for _, k := range alertKinds {
				for _, v := range []string{alerts.VerdictReal, alerts.VerdictNoise, alerts.VerdictUnjudged, alerts.VerdictSameCause, "open"} {
					n[[2]string{k, v}] = 0
				}
			}
			for _, r := range rows {
				n[[2]string{r.Kind, r.Verdict}] = r.N
			}
			for kv, c := range n {
				obs.Observe(c, metric.WithAttributes(attribute.String("kind", kv[0]), attribute.String("verdict", kv[1])))
			}
			return nil
		}))
	return err
}
