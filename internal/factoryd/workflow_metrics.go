package factoryd

import (
	"cmp"
	"context"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// The kinds of factory.human.intervention.
const (
	InterventionExtraTime = "extra_time"
)

// countReview records one review answer of a task in process and track:
// none when the call gave no verdict, strict_improvement unset when the
// answer left it out.
func (r *metricsRun) countReview(ctx context.Context, rv gateresults.Review, round int, process, track string) {
	strict := "unset"
	if rv.StrictImprovement != nil {
		strict = strconv.FormatBool(*rv.StrictImprovement)
	}
	r.cfg.Metrics.ReviewVerdict.Add(ctx, 1, metric.WithAttributes(attribute.String("verdict", cmp.Or(rv.Verdict, "none")),
		attribute.String("strict_improvement", strict), attribute.Int("round", round),
		attribute.String("process", process), attribute.String("track", track)))
}
