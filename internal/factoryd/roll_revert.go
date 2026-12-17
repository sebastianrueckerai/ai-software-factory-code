package factoryd

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// CountReverted counts a card of repository newly marked reverted, by the
// daily pass or a plan's group revert, in factory.task.reverted{project}.
func CountReverted(ctx context.Context, m *telemetry.Metrics, store ProjectLookup, repository string) {
	project, _ := projectLabels(ctx, store, repository)
	m.TaskReverted.Add(ctx, 1, metric.WithAttributes(attribute.String("project", project)))
}
