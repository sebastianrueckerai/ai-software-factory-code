package factoryd

import (
	"cmp"
	"context"
	"log"
	"net/url"
	"slices"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// CIRunRecorder appends a finished run to the durable ci_runs table.
type CIRunRecorder interface {
	RecordCIRun(ctx context.Context, repository, commit string, pushedAt time.Time, durationMS int64) error
}

// CIRuns turns the factory's own repository's actions/tasks into
// factory.ci.job.duration once per finished job, and its actions/runs into
// factory.ci.run.duration once per finished run. It keeps what it emitted
// in memory: after a restart it starts from the newest page, and what
// finished while it was down is lost.
type CIRuns struct {
	Forgejo     *forge.Forgejo
	Owner, Repo string
	Token       string // reads the repository's Actions
	Metrics     *telemetry.Metrics
	Runs        CIRunRecorder // nil: no durable rows
	lastErr     string        // logged once until the next success

	jobs, runs idFloor
}

const (
	ciRunsInterval = time.Minute
	// ciRunsPages bounds one poll's read; older entries count as handled.
	ciRunsPages = 10
)

// idFloor remembers which entries of a newest-first list were handled:
// every id at or below floor, and the finished ones above it in emitted.
// Entries finish out of order, so the floor stops below the oldest one
// still open.
type idFloor struct {
	started bool
	floor   int64
	emitted map[int64]bool
}

// readPages reads a newest-first list down to the floor; the first read
// takes the newest page only.
func readPages[T any](ctx context.Context, f *idFloor, fetch func(ctx context.Context, page int) ([]T, error), id func(T) int64) ([]T, error) {
	var all []T
	for page := 1; page <= ciRunsPages; page++ {
		items, err := fetch(ctx, page)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if !f.started || len(items) == 0 || id(items[len(items)-1]) <= f.floor {
			break
		}
	}
	return all, nil
}

// fresh returns the entries of one read that finished since the last,
// oldest first; at the first read what already finished is history.
func fresh[T any](f *idFloor, items []T, id func(T) int64, finished func(T) bool) []T {
	if f.emitted == nil {
		f.emitted = map[int64]bool{}
	}
	items = slices.DeleteFunc(slices.Clone(items), func(t T) bool { return id(t) <= f.floor })
	slices.SortFunc(items, func(a, b T) int { return cmp.Compare(id(a), id(b)) })
	boot := !f.started
	f.started = true
	var out []T
	floor, open := f.floor, false
	for _, t := range items {
		if !finished(t) {
			if !open {
				floor, open = id(t)-1, true
			}
			continue
		}
		if !open {
			floor = id(t)
		}
		if f.emitted[id(t)] {
			continue
		}
		f.emitted[id(t)] = true
		if !boot {
			out = append(out, t)
		}
	}
	f.floor = floor
	for i := range f.emitted {
		if i <= floor {
			delete(f.emitted, i)
		}
	}
	return out
}

// Run polls until ctx ends; a failed poll logs and waits for the next.
func (c *CIRuns) Run(ctx context.Context) {
	for {
		c.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(ciRunsInterval):
		}
	}
}

func (c *CIRuns) poll(ctx context.Context) {
	err := c.pollJobs(ctx)
	if err == nil {
		err = c.pollRuns(ctx)
	}
	switch {
	case err == nil:
		c.lastErr = ""
	case err.Error() != c.lastErr:
		log.Printf("ci metrics: %v", err)
		c.lastErr = err.Error()
	}
}

func (c *CIRuns) pollJobs(ctx context.Context) error {
	taskID := func(t forge.ActionTask) int64 { return t.ID }
	tasks, err := readPages(ctx, &c.jobs, func(ctx context.Context, page int) ([]forge.ActionTask, error) {
		return c.Forgejo.ActionTasks(ctx, c.Token, c.Owner, c.Repo, page)
	}, taskID)
	if err != nil {
		return err
	}
	for _, t := range fresh(&c.jobs, tasks, taskID, forge.ActionTask.Finished) {
		c.Metrics.CIJobDuration.Record(ctx, t.RunSeconds(), metric.WithAttributes(
			attribute.String("job", t.Name), attribute.String("event", t.Event), attribute.String("status", t.Status)))
	}
	return nil
}

// pollRuns emits each finished run's wall time, from the event that
// created it (the push) to its last job's finish: queue time included.
func (c *CIRuns) pollRuns(ctx context.Context) error {
	runID := func(r forge.ActionRun) int64 { return r.ID }
	runs, err := readPages(ctx, &c.runs, func(ctx context.Context, page int) ([]forge.ActionRun, error) {
		return c.Forgejo.ActionRuns(ctx, c.Token, c.Owner, c.Repo, url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(runsPage)}})
	}, runID)
	if err != nil {
		return err
	}
	for _, r := range fresh(&c.runs, runs, runID, forge.ActionRun.Finished) {
		c.Metrics.CIRunDuration.Record(ctx, r.Stopped.Sub(r.Created).Seconds(), metric.WithAttributes(
			attribute.String("event", r.Event), attribute.String("status", r.Status)))
		if c.Runs != nil && r.CommitSHA != "" {
			if err := c.Runs.RecordCIRun(context.WithoutCancel(ctx), c.Owner+"/"+c.Repo, r.CommitSHA, r.Created, r.Stopped.Sub(r.Created).Milliseconds()); err != nil {
				log.Printf("ci metrics: record run %d: %v", r.ID, err)
			}
		}
	}
	return nil
}

// ciJobsPages bounds the search for a head's jobs, newest first.
const ciJobsPages = 3

// CIJobsOf lists the finished jobs of the runs on sha, oldest first: name,
// status, queue seconds where the queue measured them and run seconds.
func CIJobsOf(ctx context.Context, f *forge.Forgejo, token, owner, repo, sha string, queue *CIQueue) ([]map[string]any, error) {
	var matched []forge.ActionTask
	for page := 1; page <= ciJobsPages; page++ {
		items, err := f.ActionTasks(ctx, token, owner, repo, page)
		if err != nil {
			return nil, err
		}
		before := len(matched)
		for _, t := range items {
			if t.HeadSHA == sha && t.Finished() {
				matched = append(matched, t)
			}
		}
		if len(items) == 0 || (before > 0 && len(matched) == before) {
			break
		}
	}
	slices.SortFunc(matched, func(a, b forge.ActionTask) int { return cmp.Compare(a.ID, b.ID) })
	jobs := make([]map[string]any, 0, len(matched))
	for _, t := range matched {
		j := map[string]any{"name": t.Name, "status": t.Status, "run_s": t.RunSeconds()}
		if s, ok := queue.Seconds(t.ID); ok {
			j["queue_s"] = s
		}
		jobs = append(jobs, j)
	}
	return jobs, nil
}
