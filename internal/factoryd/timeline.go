package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// Timeline is the task-level record sessions/<task-id>/timeline.jsonl: one
// JSON line per lifecycle step (intake, sessions, pushes, PR, checks,
// signals, final state), next to the per-session histories. race() runs
// two activities of one task side by side and both record, so the
// read-append-write is serialized per task (one factoryd whose
// work runs: the work lock). A task's lock lives while an append holds or awaits
// it.
type Timeline struct {
	Objects objects.ObjectStore
	// Events receives a row beside every event timeline line (the store);
	// nil records none.
	Events eventRecorder
	// Store reads the task of an event, for its repository and issue; nil
	// (or no task) leaves no row.
	Store Store
	// Metrics receives factory.task.gate.duration for every step that
	// carries started; nil = none.
	Metrics *telemetry.Metrics
	now     func() time.Time
	mu      sync.Mutex
	locks   map[string]*taskLock
}

type taskLock struct {
	sync.Mutex
	users int // appends holding or awaiting it
}

// lock takes taskID's lock and returns its release.
func (tl *Timeline) lock(taskID string) (unlock func()) {
	tl.mu.Lock()
	l := tl.locks[taskID]
	if l == nil {
		if tl.locks == nil {
			tl.locks = map[string]*taskLock{}
		}
		l = &taskLock{}
		tl.locks[taskID] = l
	}
	l.users++
	tl.mu.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		tl.mu.Lock()
		if l.users--; l.users == 0 {
			delete(tl.locks, taskID)
		}
		tl.mu.Unlock()
	}
}

func (tl *Timeline) Append(ctx context.Context, taskID, step string, detail map[string]any) error {
	defer tl.lock(taskID)()
	_, err := tl.append(ctx, taskID, step, detail, nil)
	return err
}

// AppendOnce appends the step unless the timeline holds one already, the
// check and the write under one lock; it tells whether it wrote.
func (tl *Timeline) AppendOnce(ctx context.Context, taskID, step string, detail map[string]any) (bool, error) {
	defer tl.lock(taskID)()
	return tl.append(ctx, taskID, step, detail, func(prev []byte) bool { return LastStep(prev, step) != nil })
}

// AppendOnceFor appends the step unless the timeline's last one of its
// name is of revision and none of closers follows it, the check and the
// write under one lock; it tells whether it wrote.
func (tl *Timeline) AppendOnceFor(ctx context.Context, taskID, step string, revision int, detail map[string]any, closers ...string) (bool, error) {
	defer tl.lock(taskID)()
	return tl.append(ctx, taskID, step, detail, func(prev []byte) bool {
		n, ok := openRevision(prev, step, closers...)
		return ok && n == revision
	})
}

// openRevision is the revision of the timeline's last step of its name
// when none of closers follows it (openStep).
func openRevision(timeline []byte, step string, closers ...string) (int, bool) {
	var m struct {
		Revision *int `json:"revision"`
	}
	line := openStep(timeline, step, closers...)
	if line == nil || json.Unmarshal(line, &m) != nil || m.Revision == nil {
		return 0, false
	}
	return *m.Revision, true
}

// AppendUnlessPending appends the step unless the timeline's last one of
// its name has none of closers after it, the check and the write under
// one lock; it tells whether it wrote.
func (tl *Timeline) AppendUnlessPending(ctx context.Context, taskID, step string, detail map[string]any, closers ...string) (bool, error) {
	defer tl.lock(taskID)()
	return tl.append(ctx, taskID, step, detail, func(prev []byte) bool { return openStep(prev, step, closers...) != nil })
}

// openStep is the timeline's last line of step when none of closers
// follows it, nil when there is none.
func openStep(timeline []byte, step string, closers ...string) []byte {
	var open []byte
	for line := range bytes.SplitSeq(timeline, []byte("\n")) {
		var m struct {
			Step string `json:"step"`
		}
		switch {
		case json.Unmarshal(line, &m) != nil:
		case m.Step == step:
			open = line
		case slices.Contains(closers, m.Step):
			open = nil
		}
	}
	return open
}

// append writes the step unless skip, given the timeline so far, says no.
func (tl *Timeline) append(ctx context.Context, taskID, step string, detail map[string]any, skip func(prev []byte) bool) (bool, error) {
	key := "sessions/" + taskID + "/timeline.jsonl"
	prev, err := tl.Objects.Get(ctx, key)
	if err != nil {
		return false, err
	}
	if skip != nil && skip(prev) {
		return false, nil
	}
	now := time.Now().UTC()
	if tl.now != nil {
		now = tl.now()
	}
	entry := map[string]any{}
	maps.Copy(entry, detail)
	entry["time"] = now
	entry["step"] = step
	line, err := json.Marshal(entry)
	if err != nil {
		return false, err
	}
	if err := tl.Objects.Put(ctx, key, slices.Concat(prev, line, []byte("\n"))); err != nil {
		return false, err
	}
	tl.gate(ctx, step, detail, now)
	if step == metrics.StepStageSkipped {
		tl.RecordRow(ctx, taskID, metrics.EventStageSkipped, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
	}
	return true, nil
}

// gate emits the duration of the gate a step ends (StepGates) when the
// step carries started; commissioning ends at the server's live, not at
// the step's own time.
func (tl *Timeline) gate(ctx context.Context, step string, detail map[string]any, end time.Time) {
	gate, ok := StepGates[step]
	raw, carries := detail["started"].(string)
	if !ok || !carries || tl.Metrics == nil {
		return
	}
	started, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		log.Printf("timeline %s: started %q: %v", step, raw, err)
		return
	}
	if live, ok := detail["live"].(string); ok {
		if end, err = time.Parse(time.RFC3339, live); err != nil {
			log.Printf("timeline %s: live %q: %v", step, live, err)
			return
		}
	}
	outcome := ""
	for _, k := range []string{"outcome", "state", "verdict", "signal"} {
		// the named string types (ChecksState, SessionOutcome) too
		if v := reflect.ValueOf(detail[k]); v.Kind() == reflect.String && v.String() != "" {
			outcome = v.String()
			break
		}
	}
	model, _ := detail["model"].(string)
	tl.Metrics.GateDuration.Record(ctx, end.Sub(started).Seconds(), metric.WithAttributes(
		attribute.String("gate", gate), attribute.String("outcome", outcome), attribute.String("model_alias", model)))
}

// AppendFactOnce appends fact's step unless the task's timeline holds a
// line of that name carrying the fact's identity, the check and the
// write under one lock; it tells whether it wrote. One identity, one
// line, whichever retry writes it first.
func (tl *Timeline) AppendFactOnce(ctx context.Context, taskID, step string, fact metrics.StepFact) (bool, error) {
	defer tl.lock(taskID)()
	return tl.append(ctx, taskID, step, fact.Detail(), func(prev []byte) bool {
		return stepHoldsIdentity(prev, step, fact.Identity())
	})
}

// RecordFactRow writes e, a fact's events row its payload built with its
// identity. Unlike RecordEvent a failure is returned, not logged: the
// activity that owns the fact fails on it, and its retry writes the row
// the identity keeps single — a fact the store did not take must not be
// lost to a log line. A Timeline without a recorder records none.
func (tl *Timeline) RecordFactRow(ctx context.Context, e kernel.Event) error {
	if tl == nil || tl.Events == nil {
		return nil
	}
	_, err := tl.Events.Record(ctx, e)
	return err
}

// stepHoldsIdentity tells whether the timeline holds a line of step
// carrying every identity key with its value.
func stepHoldsIdentity(timeline []byte, step string, identity map[string]any) bool {
	for line := range bytes.SplitSeq(timeline, []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) != nil || m["step"] != step {
			continue
		}
		if holdsIdentity(m, identity) {
			return true
		}
	}
	return false
}

// holdsIdentity tells whether a detail line carries every identity key
// with its value.
func holdsIdentity(detail, identity map[string]any) bool {
	for k, want := range identity {
		got, ok := detail[k]
		if !ok || !sameJSONValue(got, want) {
			return false
		}
	}
	return true
}

// sameJSONValue tells whether two values encode the same JSON — a
// number equal across the kinds it unmarshals back as.
func sameJSONValue(a, b any) bool {
	ja, err := json.Marshal(a)
	if err != nil {
		return false
	}
	jb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ja, jb)
}

// LastStep is the timeline's last step named step, nil when none.
func LastStep(timeline []byte, step string) map[string]any {
	lines := bytes.Split(timeline, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var m map[string]any
		if json.Unmarshal(lines[i], &m) == nil && m["step"] == step {
			return m
		}
	}
	return nil
}
