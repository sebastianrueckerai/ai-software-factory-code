package factoryd

import (
	"context"
	"encoding/json"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const alertColumns = `id, kind, source, COALESCE(task_id, ''), raised_at, COALESCE(bound_s, 0), resolved_at,
	COALESCE(verdict, ''), COALESCE(resolved_by, ''), COALESCE(fingerprint, ''), detail`

func scanAlert(row interface{ Scan(...any) error }) (alerts.Alert, error) {
	var a alerts.Alert
	var detail []byte
	if err := row.Scan(&a.ID, &a.Kind, &a.Source, &a.TaskID, &a.RaisedAt, &a.BoundS, &a.ResolvedAt,
		&a.Verdict, &a.ResolvedBy, &a.Fingerprint, &detail); err != nil {
		return alerts.Alert{}, err
	}
	return a, json.Unmarshal(detail, &a.Detail)
}

// detailJSON is detail as the JSON object a write merges into a row's
// detail: no detail merges as {}, where JSON null would turn the row's
// object into an array.
func detailJSON(detail map[string]any) ([]byte, error) {
	if detail == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(detail)
}

const resolveAlertSQL = `UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now(), detail = detail || $4::jsonb
	WHERE id = $1 AND kind = $5 AND verdict IS NULL`

// AlertCount is the number of alerts of one kind and verdict ("open" for
// none yet).
type AlertCount struct {
	Kind, Verdict string
	N             int64
}

// alertKinds are the alerts table's kinds, reported by
// factory.alert.count with every verdict.
var alertKinds = []string{alerts.AlertGateBound, alerts.AlertSupervisorTrip, alerts.AlertInfoRequest, alerts.AlertSigNoz, alerts.AlertScreening, alerts.AlertMonthCap, alerts.AlertChainRed, alerts.AlertChainStalled, alerts.AlertChainUncarried, alerts.AlertImage}

// RegisterAlertCount exports factory.alert.count{kind,verdict}, read from
// the alerts table at each export: every kind and verdict, 0 when the table
// has none, so a count whose rows moved on (open to real) drops to 0
// rather than standing at its last value.
func RegisterAlertCount(meter metric.Meter, counts func(context.Context) ([]AlertCount, error)) error {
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
