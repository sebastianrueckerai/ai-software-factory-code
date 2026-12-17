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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// ProjectLookup finds the project a repository belongs to.
type ProjectLookup interface {
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
}

// projectLabels are the project name and merge rule a task's metrics
// carry: its repository's project row, else the repository and the
// default merge rule human.
func projectLabels(ctx context.Context, store ProjectLookup, repository string) (project, mergeRule string) {
	p, ok, err := store.ProjectByRepository(ctx, repository)
	if err != nil {
		log.Printf("metrics: project of %s: %v", repository, err)
	}
	if !ok {
		return repository, policy.MergeHuman
	}
	return p.Name, cmp.Or(p.MergeRule, policy.MergeHuman)
}

// TaskReader reads a task row.
type TaskReader interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}

// processTrack are the process and track a task's metrics carry, none
// where its row holds none: a report task carries its parent's.
func processTrack(ctx context.Context, store TaskReader, t kernel.Task) (process, track string) {
	if kernel.IsReport(t) {
		parent, ok, err := store.Task(ctx, t.Parent)
		if err != nil {
			log.Printf("metrics: parent %s of task %s: %v", t.Parent, t.ID, err)
		}
		if ok {
			t = parent
		}
	}
	return cmp.Or(t.Process, "none"), cmp.Or(t.Track, "none")
}

// CountOutcome records a finished task's outcome and cost; every path that
// ends a task calls it once, after the task turned final, so
// factory.task.outcome equals the final rows of tasks. merged is the cost
// outcome of a done task with a pull request, any other the final state; a
// task that ran no session (a roll, a human-lane task) has alias none.
func CountOutcome(ctx context.Context, m *telemetry.Metrics, store interface {
	ProjectLookup
	TaskReader
}, t kernel.Task, final string) {
	if m == nil {
		return
	}
	project, mergeRule := projectLabels(ctx, store, t.Repository)
	process, track := processTrack(ctx, store, t)
	alias := cmp.Or(t.ModelAlias, "none")
	m.TaskOutcome.Add(ctx, 1, metric.WithAttributes(attribute.String("project", project),
		attribute.String("state", final), attribute.String("model_alias", alias),
		attribute.Int("attempts", t.Usage.Attempts), attribute.String("merge_rule", mergeRule),
		attribute.String("process", process), attribute.String("track", track)))
	outcome := final
	if final == "done" && t.PRNumber != 0 {
		outcome = "merged"
	}
	m.TaskCost.Record(ctx, t.SpentEUR, metric.WithAttributes(attribute.String("model_alias", alias), attribute.String("outcome", outcome),
		attribute.String("process", process), attribute.String("track", track)))
}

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
