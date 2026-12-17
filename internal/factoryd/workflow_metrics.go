package factoryd

import (
	"cmp"
	"context"
	"log"
	"slices"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// The kinds of factory.human.intervention.
const (
	InterventionApprove          = "approve"
	InterventionRequestChanges   = "request_changes"
	InterventionReject           = "reject"
	InterventionEscalationAnswer = "escalation_answer"
	InterventionPosterAnswer     = "poster_answer"
	InterventionExtraTime        = "extra_time"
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

// CountHumanEnd counts human card t's end (CountOutcome), each card once:
// a freeze card a re-arm opened again counted its end when the press
// closed it, which the close's record off its issue tells
// (ReopenFreezeCard), so its later end counts nothing.
func CountHumanEnd(ctx context.Context, m *telemetry.Metrics, store interface {
	ProjectLookup
	TaskReader
	IntakeEvents(context.Context, string) ([]kernel.IntakeEvent, error)
}, t kernel.Task, final string) {
	if t.Source == kernel.SourceFreezeCard {
		events, err := store.IntakeEvents(ctx, t.ID)
		if err != nil {
			log.Printf("metrics: the earlier ends of freeze card %s: %v", t.ID, err)
		}
		if slices.ContainsFunc(events, func(e kernel.IntakeEvent) bool { return e.Kind == cases.IntakeFactoryClosed && e.CommentID == 0 }) {
			return
		}
	}
	CountOutcome(ctx, m, store, t, final)
}
